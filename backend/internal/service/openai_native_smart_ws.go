package service

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"os"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/pkg/ctxkey"
	"github.com/Wei-Shaw/sub2api/internal/pkg/smartws"
	"github.com/Wei-Shaw/sub2api/internal/util/urlvalidator"
	"github.com/gin-gonic/gin"
	"github.com/google/uuid"
	"github.com/tidwall/gjson"
)

const nativeSmartWSRequestLimit = 16 << 20

type nativeSmartWSRuntime struct {
	mu          sync.Mutex
	initialized bool
	closed      bool
	enabled     bool
	groups      map[int64]bool
	pool        *smartws.Pool
	observer    func(context.Context, NativeSmartWSOutcome)
}

// SetNativeSmartWSObserver is an optional terminal-outcome integration point for
// account operations. Set it at startup; it must enqueue bounded work, not run
// database scans. Successful headers/heartbeats never produce success here.
func (s *OpenAIGatewayService) SetNativeSmartWSObserver(observer func(context.Context, NativeSmartWSOutcome)) {
	s.nativeSmartWS.mu.Lock()
	defer s.nativeSmartWS.mu.Unlock()
	s.nativeSmartWS.observer = observer
}

func nativeSmartWSGroups(raw string) (map[int64]bool, error) {
	groups := make(map[int64]bool)
	for _, value := range strings.Split(raw, ",") {
		id, err := strconv.ParseInt(strings.TrimSpace(value), 10, 64)
		if err != nil || id <= 0 {
			return nil, errors.New("NATIVE_SMARTWS_GROUP_IDS must contain positive group IDs")
		}
		groups[id] = true
	}
	return groups, nil
}

// Called with r.mu held. Configuration checks never start pool goroutines.
func (r *nativeSmartWSRuntime) groupAllowed(groupID int64) bool {
	if r.closed {
		return false
	}
	if !r.initialized {
		r.initialized = true
		// Two explicit gates: beta enablement and a trusted group allowlist.
		if strings.EqualFold(strings.TrimSpace(os.Getenv("NATIVE_SMARTWS_ENABLED")), "true") {
			groups, err := nativeSmartWSGroups(os.Getenv("NATIVE_SMARTWS_GROUP_IDS"))
			if err != nil {
				slog.Warn("native_smart_ws.disabled_invalid_config", "error", err)
			} else {
				r.enabled, r.groups = true, groups
			}
		}
	}
	return r.enabled && r.groups[groupID]
}

func (s *OpenAIGatewayService) nativeSmartWSPoolForGroup(groupID int64) (*smartws.Pool, func(context.Context, NativeSmartWSOutcome)) {
	r := &s.nativeSmartWS
	r.mu.Lock()
	defer r.mu.Unlock()
	if !r.groupAllowed(groupID) {
		return nil, nil
	}
	if r.pool == nil {
		var err error
		r.pool, err = smartws.NewBetaPoolFromEnv()
		if err != nil {
			r.enabled = false
			slog.Warn("native_smart_ws.disabled_invalid_config", "error", err)
			return nil, nil
		}
	}
	return r.pool, r.observer
}

// Eligibility is checked before any body lookup or GetBody call. In particular,
// disabled/API-key/oversized requests retain the main gateway's body fast path.
func (s *OpenAIGatewayService) nativeSmartWSCandidate(ctx context.Context, c *gin.Context, account *Account, size int64) (*APIKey, int64, bool) {
	if s == nil || account == nil || account.ID <= 0 || account.Platform != PlatformOpenAI || account.Type != AccountTypeOAuth ||
		size > nativeSmartWSRequestLimit || c == nil || c.Request == nil || c.Request.URL == nil ||
		c.Request.Method != http.MethodPost || GetOpenAIClientTransport(c) != OpenAIClientTransportHTTP ||
		!strings.HasSuffix(strings.TrimRight(c.Request.URL.Path, "/"), "/responses") || isExplicitOpenAICompactContext(c) {
		return nil, 0, false
	}
	if s.cfg == nil || s.cfg.Gateway.OpenAIWS.ForceHTTP || account.IsOpenAIWSForceHTTPEnabled() ||
		s.getOpenAIWSProtocolResolver().Resolve(account).Transport != OpenAIUpstreamTransportResponsesWebsocketV2 {
		return nil, 0, false
	}
	value, _ := c.Get("api_key")
	key, ok := value.(*APIKey)
	if !ok || key == nil || key.ID <= 0 || key.UserID <= 0 {
		return nil, 0, false
	}
	groupID := nativeSmartWSEffectiveGroup(ctx, key)
	if groupID <= 0 {
		return nil, 0, false
	}
	r := &s.nativeSmartWS
	r.mu.Lock()
	allowed := r.groupAllowed(groupID)
	r.mu.Unlock()
	return key, groupID, allowed
}

func (s *OpenAIGatewayService) prepareNativeSmartWSForward(ctx context.Context, c *gin.Context, account *Account, body []byte) (string, bool) {
	// A subsequent account attempt may be HTTP-only. Clear all transport-owned
	// markers before the gate so it cannot inherit a prior observer or replay guard.
	c.Set(nativeSmartWSAttemptKey, (*nativeSmartWSAttempt)(nil))
	c.Set(nativeSmartWSObservedKey, nil)
	c.Set(nativeSmartWSGuardKey, false)
	c.Set(nativeSmartWSHTTPFallbackKey, false)
	c.Set(nativeSmartWSContinuationKey, false)
	c.Set(nativeSmartWSBillingModelKey, "")
	c.Set(nativeSmartWSClientStreamKey, false)
	if _, _, eligible := s.nativeSmartWSCandidate(ctx, c, account, int64(len(body))); !eligible {
		return "", false
	}
	top := RequestBodyTop(c, body)
	continuation := top.Get("previous_response_id").String() != "" || top.Get("conversation").Type != gjson.Null
	c.Set(nativeSmartWSContinuationKey, continuation)
	if continuation {
		return "", false
	}
	model := top.Get("model").String()
	billingModel, _ := resolveOpenAIForwardMappedModels(account, model, false)
	c.Set(nativeSmartWSBillingModelKey, billingModel)
	c.Set(nativeSmartWSClientStreamKey, top.Get("stream").Bool())
	c.Set(nativeSmartWSGuardKey, true)
	return model, true
}

// NativeSmartWSStats exposes bounded counters and redacted handshake diagnostics.
// Reading diagnostics does not initialize the pool or enable the beta.
func (s *OpenAIGatewayService) NativeSmartWSStats() map[string]any {
	r := &s.nativeSmartWS
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.pool == nil {
		return map[string]any{"enabled": false, "closed": r.closed}
	}
	stats := r.pool.Stats()
	stats["enabled"] = r.enabled && !r.closed
	return stats
}

func (s *OpenAIGatewayService) closeNativeSmartWSPool() {
	r := &s.nativeSmartWS
	r.mu.Lock()
	r.closed = true
	pool := r.pool
	r.mu.Unlock()
	if pool != nil {
		pool.Close()
	}
}

func (s *OpenAIGatewayService) tryNativeSmartWS(req *http.Request, proxyURL string, account *Account) (*http.Response, bool, error) {
	if req == nil || req.URL == nil || req.Method != http.MethodPost || req.GetBody == nil ||
		!strings.HasSuffix(strings.TrimRight(req.URL.Path, "/"), "/responses") {
		return nil, false, nil
	}
	c := OpsGinContextFrom(req.Context())
	if c == nil || !c.GetBool(nativeSmartWSGuardKey) || c.GetBool(nativeSmartWSContinuationKey) {
		return nil, false, nil
	}
	key, groupID, eligible := s.nativeSmartWSCandidate(req.Context(), c, account, req.ContentLength)
	if !eligible {
		return nil, false, nil
	}
	pool, observer := s.nativeSmartWSPoolForGroup(groupID)
	if pool == nil {
		return nil, false, nil
	}
	body, err := req.GetBody()
	if err != nil {
		return nil, false, nil
	}
	raw, readErr := io.ReadAll(io.LimitReader(body, nativeSmartWSRequestLimit+1))
	_ = body.Close()
	if readErr != nil || len(raw) > nativeSmartWSRequestLimit {
		return nil, false, nil
	}
	// The gateway may normalize previous_response_id away for legacy HTTP. An
	// original continuation must not accidentally become a fresh WS execution.
	top := RequestBodyTop(c, raw)
	if top.Get("previous_response_id").String() != "" || top.Get("conversation").Type != gjson.Null {
		return nil, false, nil
	}
	publicOnly := HTTPUpstreamPublicHostsOnly(req.Context()) || !s.cfg.Security.URLAllowlist.AllowPrivateHosts
	if req.URL.User != nil || req.URL.Fragment != "" || (req.URL.Scheme != "https" && req.URL.Scheme != "http") {
		return nil, true, urlvalidator.ErrOutboundTargetNotAllowed
	}
	if publicOnly {
		if err := urlvalidator.ValidateOutboundHost(req.Context(), req.URL.Hostname(), false); err != nil {
			return nil, true, err
		}
	}
	execution, _ := resolveOpenAIWSExecutionScope(c, raw, key.ID)
	disableReuse := execution == ""
	if disableReuse {
		execution = uuid.NewString()
	}
	scope := fmt.Sprintf("group:%d/user:%d/key:%d/account:%d/execution:%s/public:%t", groupID, key.UserID, key.ID, account.ID, execution, publicOnly)
	attempt := newNativeSmartWSAttempt(key, groupID, account, raw, observer)
	if model := c.GetString(nativeSmartWSBillingModelKey); model != "" {
		attempt.billingModel = model
	}
	if _, present := c.Get(nativeSmartWSClientStreamKey); present {
		attempt.stream = c.GetBool(nativeSmartWSClientStreamKey)
	}
	c.Set(nativeSmartWSAttemptKey, attempt)
	c.Set(nativeSmartWSObservedKey, nil)
	opts := smartws.Options{
		AllowTarget: true, DisableReuse: disableReuse, ReadTimeout: 5 * time.Minute,
		MaxFrameBytes:    openAIWSMessageReadLimitBytes,
		RequireWebSearch: nativeSmartWSHasSearch(raw),
		OnDispatch:       attempt.dispatched,
		OnEvent:          func(payload []byte, controlWithWork bool) { attempt.event(s, payload, controlWithWork) },
		OnFailure:        attempt.failure,
		OnHandshake: func(status int, _ http.Header, _ []byte, _ error, _ time.Duration) {
			attempt.mu.Lock()
			attempt.outcome.HandshakeStatus = status
			attempt.mu.Unlock()
		},
		OnFallback: func(info smartws.FallbackInfo) {
			c.Set(nativeSmartWSHTTPFallbackKey, true)
			c.Set("openai_ws_transport_reason", "native_smart_ws_"+info.Reason)
			c.Set("openai_ws_admission_wait_ms", info.Wait.Milliseconds())
		},
	}
	if publicOnly && strings.TrimSpace(proxyURL) == "" {
		opts.NetDialContext = urlvalidator.NewSafeDialContext(urlvalidator.OutboundPolicy{})
	}
	resp, handled, err := pool.TryWithOptions(req, proxyURL, scope, opts)
	if !handled {
		c.Set(nativeSmartWSAttemptKey, (*nativeSmartWSAttempt)(nil))
		return nil, false, nil
	}
	if err == nil && resp != nil && resp.Header.Get("X-Sub2-Upstream-Transport") == "websocket" {
		resp, err = stageNativeSmartWSRejection(resp, attempt)
	}
	if resp != nil {
		attempt.mu.Lock()
		if attempt.outcome.Status == 0 {
			attempt.outcome.Status = resp.StatusCode
		}
		attempt.mu.Unlock()
		if resp.Header.Get("X-Sub2-Upstream-Transport") == "websocket" {
			c.Set("openai_ws_transport_decision", string(OpenAIUpstreamTransportResponsesWebsocketV2))
			c.Set("openai_ws_transport_reason", "native_smart_ws")
			c.Set(OpsOpenAIWSConnReusedKey, resp.Header.Get("X-Sub2-WS-Reused") == "true")
			resp.Header.Del("X-Sub2-WS-Reused")
			resp.Header.Del("X-Sub2-Upstream-Transport")
		}
	}
	attempt.mu.Lock()
	outcome := attempt.outcome
	attempt.mu.Unlock()
	if !outcome.Dispatched {
		// Authentication recovery may retry after an explicit handshake error.
		// Report this completed attempt before the next one replaces the state.
		outcome.Duration = time.Since(attempt.started)
		outcome.Cancelled = errors.Is(err, context.Canceled)
		attempt.emit(req.Context(), c, outcome)
	}
	return resp, true, err
}

func nativeSmartWSEffectiveGroup(ctx context.Context, key *APIKey) int64 {
	if value := ctx.Value(ctxkey.Group); value != nil {
		if group, ok := value.(*Group); ok && group != nil {
			return group.ID
		}
		// A present but invalid final routing context cannot fall back to the
		// key's original group and accidentally authorize another group.
		return 0
	}
	if key.GroupID != nil {
		return *key.GroupID
	}
	return 0
}

func nativeSmartWSHasSearch(raw []byte) bool {
	for _, tool := range gjson.GetBytes(raw, "tools").Array() {
		switch tool.Get("type").String() {
		case "web_search", "web_search_preview", "web_search_preview_2025_03_11":
			return true
		}
	}
	return false
}
