package service

import (
	"context"
	"errors"
	"net/http"
	"strings"
	"sync"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/google/uuid"
	"github.com/tidwall/gjson"
)

const (
	nativeSmartWSAttemptKey      = "native_smart_ws_attempt"
	nativeSmartWSGuardKey        = "native_smart_ws_guard"
	nativeSmartWSContinuationKey = "native_smart_ws_continuation"
	nativeSmartWSHTTPFallbackKey = "native_smart_ws_http_fallback"
	nativeSmartWSObservedKey     = "native_smart_ws_observed_outcome"
	nativeSmartWSBillingModelKey = "native_smart_ws_billing_model"
	nativeSmartWSClientStreamKey = "native_smart_ws_client_stream"
)

// NativeSmartWSOutcome is one terminal observation, never an event-level health
// update. AttemptID is stable for deduplication. It contains no credentials,
// request/response content, session identifiers, raw errors or proxy URLs.
type NativeSmartWSOutcome struct {
	AttemptID       string
	AccountID       int64
	UserID          int64
	APIKeyID        int64
	GroupID         int64
	Transport       string
	HandshakeStatus int
	Status          int
	Dispatched      bool
	Completed       bool
	Success         bool
	Uncertain       bool
	Cancelled       bool
	TerminalEvent   string
	// ErrorCode is a bounded provider identifier, or an accepted incomplete
	// reason (max_output_tokens/content_filter) when no error code is present.
	ErrorCode string
	Usage     OpenAIUsage
	Duration  time.Duration
}

type nativeSmartWSAttempt struct {
	mu            sync.Mutex
	once          sync.Once
	outcome       NativeSmartWSOutcome
	started       time.Time
	model         string
	billingModel  string
	responseID    string
	serviceTier   *string
	reasoning     *string
	stream        bool
	nonBillable   bool
	replayUnsafe  bool
	safeRejected  bool
	uncertainTail bool
	observer      func(context.Context, NativeSmartWSOutcome)
}

// nativeSmartWSRequestFields is everything the attempt needs from the request
// body. Reading it through the request's top-level index means a large body is
// scanned once for all of these fields instead of once per gjson lookup.
type nativeSmartWSRequestFields struct {
	model           string
	stream          bool
	serviceTier     string
	reasoningEffort string
}

func nativeSmartWSRequestFieldsFrom(top BodyTop) nativeSmartWSRequestFields {
	return nativeSmartWSRequestFields{
		model:           top.Get("model").String(),
		stream:          top.Get("stream").Bool(),
		serviceTier:     top.Get("service_tier").String(),
		reasoningEffort: top.Get("reasoning.effort").String(),
	}
}

func newNativeSmartWSAttempt(key *APIKey, groupID int64, account *Account, fields nativeSmartWSRequestFields, observer func(context.Context, NativeSmartWSOutcome)) *nativeSmartWSAttempt {
	a := &nativeSmartWSAttempt{
		outcome: NativeSmartWSOutcome{AttemptID: uuid.NewString(), AccountID: account.ID, UserID: key.UserID, APIKeyID: key.ID, GroupID: groupID, Transport: "native_smart_ws"},
		started: time.Now(), model: fields.model, billingModel: fields.model, stream: fields.stream, observer: observer,
	}
	if fields.serviceTier != "" {
		tier := fields.serviceTier
		a.serviceTier = &tier
	}
	if fields.reasoningEffort != "" {
		effort := fields.reasoningEffort
		a.reasoning = &effort
	}
	return a
}

func nativeSmartWSAttemptFrom(c *gin.Context) *nativeSmartWSAttempt {
	if c == nil {
		return nil
	}
	value, _ := c.Get(nativeSmartWSAttemptKey)
	attempt, _ := value.(*nativeSmartWSAttempt)
	return attempt
}

// ObservedNativeSmartWSOutcome lets the general request observer suppress its
// duplicate terminal report. It is populated only after an installed observer
// has received this attempt. HTTP fallback clears it and stays HTTP-owned.
func ObservedNativeSmartWSOutcome(c *gin.Context) (NativeSmartWSOutcome, bool) {
	if c == nil {
		return NativeSmartWSOutcome{}, false
	}
	value, _ := c.Get(nativeSmartWSObservedKey)
	outcome, ok := value.(NativeSmartWSOutcome)
	return outcome, ok
}

func (a *nativeSmartWSAttempt) dispatched() {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.outcome.Dispatched = true
}

func (a *nativeSmartWSAttempt) event(s *OpenAIGatewayService, payload []byte, controlWithWork bool) {
	a.mu.Lock()
	defer a.mu.Unlock()
	root := gjson.ParseBytes(payload)
	typ := root.Get("type").String()
	a.observeExecutionLocked(root, controlWithWork)
	// Only frames validated and attributed by the pool reach this observer.
	// Reuse the main site's token/cache parsing, preserving exact counts.
	s.parseSSEUsageBytesWithType(payload, typ, &a.outcome.Usage)
	if id := root.Get("response.id").String(); id != "" {
		a.responseID = id
	}
	if typ == "response.completed" || typ == "response.done" {
		// Compatible upstreams can put a failed/incomplete response in a done
		// envelope. Only explicit completed status proves successful execution.
		switch root.Get("response.status").String() {
		case "failed", "incomplete", "cancelled", "canceled":
			typ = "response." + root.Get("response.status").String()
		case "completed":
			if !openAIExplicitUpstreamError(root, typ) {
				a.outcome.Completed, a.outcome.Success = true, true
				a.outcome.TerminalEvent = typ
				return
			}
			typ = "response.failed"
		default:
			return
		}
	}
	switch typ {
	case "error", "response.failed", "response.incomplete", "response.cancelled", "response.canceled":
		a.nonBillable = a.nonBillable || openAIExplicitUpstreamError(root, typ)
		a.outcome.Completed, a.outcome.Success = true, false
		a.outcome.TerminalEvent = typ
		code, errorType, message := parseOpenAIWSErrorEventFields(payload)
		if code == "" && typ == "response.incomplete" {
			// These are request-level limits, not account health failures. Never
			// expose arbitrary provider prose from incomplete_details.
			switch reason := root.Get("response.incomplete_details.reason").String(); reason {
			case "max_output_tokens", "content_filter":
				code = reason
			}
		}
		if code == "" {
			code = errorType
		}
		if typ == "response.cancelled" || typ == "response.canceled" {
			a.outcome.Cancelled = true
		}
		if status := openAIWSErrorHTTPStatusFromFields(code, errorType, message); status >= 400 && status < 500 {
			a.outcome.Status = status
		}
		for _, path := range []string{"response.error.status_code", "response.error.status", "error.status_code", "error.status", "status"} {
			if status := root.Get(path); status.Type == gjson.Number && status.Int() >= 400 && status.Int() <= 599 {
				a.outcome.Status = int(status.Int())
				break
			}
		}
		// Error codes are bounded identifiers, never arbitrary provider text.
		if len(code) <= 80 && strings.IndexFunc(code, func(r rune) bool {
			return r != '_' && r != '-' && r != '.' && (r < 'a' || r > 'z') && (r < 'A' || r > 'Z') && (r < '0' || r > '9')
		}) < 0 {
			a.outcome.ErrorCode = code
		}
	}
}

// Do not unwrap an UpstreamFailoverError: the handler's errors.As is the replay
// boundary. Preserve errors.Is for cancellation and existing billing sentinels.
type nativeSmartWSNoReplayError struct{ cause error }

func (e *nativeSmartWSNoReplayError) Error() string {
	return "native SmartWS request ended after dispatch; automatic replay is disabled"
}
func (e *nativeSmartWSNoReplayError) RequestSent() bool    { return true }
func (e *nativeSmartWSNoReplayError) Is(target error) bool { return errors.Is(e.cause, target) }

func nativeSmartWSReplayError(req *http.Request) error {
	if req == nil {
		return nil
	}
	c := OpsGinContextFrom(req.Context())
	if a := nativeSmartWSAttemptFrom(c); a != nil {
		a.mu.Lock()
		defer a.mu.Unlock()
		if a.outcome.Dispatched {
			return &nativeSmartWSNoReplayError{}
		}
	}
	if c != nil {
		c.Set(nativeSmartWSAttemptKey, (*nativeSmartWSAttempt)(nil))
		c.Set(nativeSmartWSObservedKey, nil)
	}
	return nil
}

func finishNativeSmartWSForward(ctx context.Context, c *gin.Context, result *OpenAIForwardResult, err error, model string) (*OpenAIForwardResult, error) {
	a := nativeSmartWSAttemptFrom(c)
	if a == nil {
		return result, err
	}
	a.mu.Lock()
	outcome := a.outcome
	responseID := a.responseID
	nonBillable := a.nonBillable
	safeRejected := a.safeRejected && !a.replayUnsafe
	uncertainTail := a.uncertainTail
	a.mu.Unlock()
	outcome.Duration = time.Since(a.started)
	outcome.Cancelled = outcome.Cancelled || errors.Is(err, context.Canceled) || errors.Is(ctx.Err(), context.Canceled)
	outcome.Uncertain = uncertainTail || (outcome.Dispatched && !outcome.Completed)
	if err != nil {
		outcome.Success = false
	}
	if outcome.Dispatched && (err != nil || !outcome.Success) {
		if result == nil && openAIUsageHasTokens(&outcome.Usage) {
			result = &OpenAIForwardResult{Model: model, BillingModel: a.billingModel, UpstreamModel: a.model,
				ResponseID: responseID, Stream: a.stream, ServiceTier: a.serviceTier, ReasoningEffort: a.reasoning,
				Duration: outcome.Duration, UpstreamEndpoint: "/v1/responses"}
		}
		if result != nil {
			// Existing HTTP interruption estimates are not evidence that this
			// uncertain WS request executed. Keep only authoritative usage.
			result.Usage = outcome.Usage
			result.UpstreamTerminalEvent = outcome.TerminalEvent
			result.NonBillableUpstreamError = result.NonBillableUpstreamError || nonBillable
		}
		// A positive nonexecution proof can release only a failover already
		// authorized by the main gateway. The transport never creates retries.
		var failover *UpstreamFailoverError
		allowFailover := safeRejected && !outcome.Uncertain && !outcome.Cancelled && ctx.Err() == nil &&
			!openAIStreamClientOutputStarted(c, false) && !openAIUsageHasTokens(&outcome.Usage) &&
			(result == nil || (result.ImageCount == 0 && !result.ClientDisconnect)) && errors.As(err, &failover) && failover.ShouldRetryNextAccount()
		if !allowFailover {
			err = &nativeSmartWSNoReplayError{cause: err}
		}
	}
	a.emit(ctx, c, outcome)
	return result, err
}

func (a *nativeSmartWSAttempt) emit(ctx context.Context, c *gin.Context, outcome NativeSmartWSOutcome) {
	a.once.Do(func() {
		if a.observer != nil {
			a.observer(context.WithoutCancel(ctx), outcome)
			c.Set(nativeSmartWSObservedKey, outcome)
		}
	})
}
