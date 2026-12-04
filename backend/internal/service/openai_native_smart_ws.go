package service

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"os"
	"sort"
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

// defaultNativeSmartWSReadTimeout bounds one wait for the next upstream frame.
// A turn may emit frames for far longer than this as long as no single gap
// exceeds it.
const defaultNativeSmartWSReadTimeout = 5 * time.Minute

type nativeSmartWSRuntime struct {
	mu          sync.Mutex
	initialized bool
	requested   bool
	closed      bool
	enabled     bool
	groups      map[int64]bool
	groupsValid bool
	pool        *smartws.Pool
	observer    func(context.Context, NativeSmartWSOutcome)
	readTimeout time.Duration
}

// SetNativeSmartWSObserver is an optional terminal-outcome integration point for
// account operations. Set it at startup; it must enqueue bounded work, not run
// database scans. Successful headers/heartbeats never produce success here.
func (s *OpenAIGatewayService) SetNativeSmartWSObserver(observer func(context.Context, NativeSmartWSOutcome)) {
	s.nativeSmartWS.mu.Lock()
	defer s.nativeSmartWS.mu.Unlock()
	s.nativeSmartWS.observer = observer
}

// nativeSmartWSGroups parses the deployment-level allowlist. An empty value is
// valid: groups can now authorize themselves through their own switch, so a
// deployment that lists no IDs is not a configuration error.
func nativeSmartWSGroups(raw string) (map[int64]bool, error) {
	groups := make(map[int64]bool)
	if strings.TrimSpace(raw) == "" {
		return groups, nil
	}
	for _, value := range strings.Split(raw, ",") {
		id, err := strconv.ParseInt(strings.TrimSpace(value), 10, 64)
		if err != nil || id <= 0 {
			return nil, errors.New("NATIVE_SMARTWS_GROUP_IDS must contain positive group IDs")
		}
		groups[id] = true
	}
	return groups, nil
}

// nativeSmartWSRequestedFromEnv treats an unset flag as enabled. The trusted
// group allowlist is the gate that decides which traffic uses the transport,
// so a deployment that lists no groups stays inert either way. Set the flag to
// false to keep the transport off even when groups are listed.
func nativeSmartWSRequestedFromEnv(lookup func(string) (string, bool)) bool {
	raw, ok := lookup("NATIVE_SMARTWS_ENABLED")
	if !ok || strings.TrimSpace(raw) == "" {
		return true
	}
	enabled, err := strconv.ParseBool(strings.TrimSpace(raw))
	if err != nil {
		slog.Warn("native_smart_ws.invalid_enabled", "value", raw)
		return true
	}
	return enabled
}

// Called with r.mu held. Configuration checks never start pool goroutines.
// The group's own switch wins; NATIVE_SMARTWS_GROUP_IDS stays as the
// deployment-level fallback so installations that predate the switch keep
// working. NATIVE_SMARTWS_ENABLED=false still turns the transport off globally.
func (r *nativeSmartWSRuntime) groupAllowed(groupID int64, groupEnabled bool) bool {
	if r.closed {
		return false
	}
	if !r.initialized {
		r.initialized = true
		// The enable flag defaults on; the trusted group allowlist still decides
		// which traffic may use the transport.
		r.requested = nativeSmartWSRequestedFromEnv(os.LookupEnv)
		r.readTimeout = defaultNativeSmartWSReadTimeout
		if r.requested {
			if timeout, err := nativeSmartWSReadTimeoutFromEnv(os.LookupEnv); err != nil {
				// A bad timeout must not take the transport down: the documented
				// default stays in force and the warning names the variable.
				slog.Warn("native_smart_ws.invalid_read_timeout", "error", err)
			} else {
				r.readTimeout = timeout
			}
			groups, err := nativeSmartWSGroups(os.Getenv("NATIVE_SMARTWS_GROUP_IDS"))
			if err != nil {
				slog.Warn("native_smart_ws.disabled_invalid_config", "error", err)
			} else {
				r.enabled, r.groups, r.groupsValid = true, groups, true
			}
		}
	}
	return r.enabled && (groupEnabled || r.groups[groupID])
}

// nativeSmartWSReadTimeoutFromEnv keeps the upstream frame-gap bound tunable
// without widening the shared OpenAIWS settings surface that also governs the
// native WSv2 transport.
func nativeSmartWSReadTimeoutFromEnv(lookup func(string) (string, bool)) (time.Duration, error) {
	raw, exists := lookup("NATIVE_SMARTWS_READ_TIMEOUT_SECONDS")
	if !exists || strings.TrimSpace(raw) == "" {
		return defaultNativeSmartWSReadTimeout, nil
	}
	seconds, err := strconv.Atoi(strings.TrimSpace(raw))
	if err != nil || seconds < 1 || seconds > 3600 {
		return 0, errors.New("NATIVE_SMARTWS_READ_TIMEOUT_SECONDS must be an integer between 1 and 3600")
	}
	return time.Duration(seconds) * time.Second, nil
}

// upstreamReadTimeout tolerates a zero value so hand-built runtimes (tests) and
// a stats read before the first request still get the documented default.
func (r *nativeSmartWSRuntime) upstreamReadTimeout() time.Duration {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.readTimeout > 0 {
		return r.readTimeout
	}
	return defaultNativeSmartWSReadTimeout
}

func (s *OpenAIGatewayService) nativeSmartWSPoolForGroup(groupID int64, groupEnabled bool) (*smartws.Pool, func(context.Context, NativeSmartWSOutcome)) {
	r := &s.nativeSmartWS
	r.mu.Lock()
	defer r.mu.Unlock()
	if !r.groupAllowed(groupID, groupEnabled) {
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
	groupID, groupEnabled := nativeSmartWSEffectiveGroupAndSwitch(ctx, key)
	if groupID <= 0 {
		return nil, 0, false
	}
	r := &s.nativeSmartWS
	r.mu.Lock()
	allowed := r.groupAllowed(groupID, groupEnabled)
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
	requested, groups, groupsValid := r.requested, r.groups, r.groupsValid
	readTimeout := r.readTimeout
	if !r.initialized {
		requested = nativeSmartWSRequestedFromEnv(os.LookupEnv)
		groupsValid = true
		if requested {
			var err error
			groups, err = nativeSmartWSGroups(os.Getenv("NATIVE_SMARTWS_GROUP_IDS"))
			if err != nil {
				groupsValid = false
			}
			if timeout, err := nativeSmartWSReadTimeoutFromEnv(os.LookupEnv); err == nil {
				readTimeout = timeout
			}
		}
	}
	if readTimeout <= 0 {
		readTimeout = defaultNativeSmartWSReadTimeout
	}
	groupIDs := make([]int64, 0, len(groups))
	for id := range groups {
		groupIDs = append(groupIDs, id)
	}
	sort.Slice(groupIDs, func(i, j int) bool { return groupIDs[i] < groupIDs[j] })
	gatewayReady, forceHTTP := false, false
	if s.cfg != nil {
		cfg := s.cfg.Gateway.OpenAIWS
		forceHTTP = cfg.ForceHTTP
		gatewayReady = cfg.Enabled && cfg.OAuthEnabled && cfg.ResponsesWebsocketsV2 && !forceHTTP
	}
	state := "waiting_for_request"
	switch {
	case r.closed:
		state = "closed"
	case !requested:
		state = "disabled"
	case !groupsValid:
		state = "invalid_groups"
	case !gatewayReady:
		state = "blocked_by_gateway"
	case r.initialized && !r.enabled:
		state = "initialization_failed"
	case r.pool != nil:
		state = "running"
	}
	stats := make(map[string]any)
	if r.pool != nil {
		stats = r.pool.Stats()
	}
	stats["available"] = true
	stats["enabled"] = r.pool != nil && r.enabled && !r.closed
	stats["closed"] = r.closed
	stats["state"] = state
	stats["configured_enabled"] = requested
	stats["group_ids"] = groupIDs
	stats["gateway_ready"] = gatewayReady
	stats["force_http"] = forceHTTP
	stats["pool_initialized"] = r.pool != nil
	stats["request_limit_bytes"] = nativeSmartWSRequestLimit
	stats["read_timeout_seconds"] = readTimeout.Seconds()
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
	pool, observer := s.nativeSmartWSPoolForGroup(groupID, nativeSmartWSGroupSwitch(req.Context()))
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
	// The body is already in memory: validate and encode the upstream frame once
	// here instead of letting the pool read and decode the same request again.
	wire, prepared := smartws.PrepareMessage(raw)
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
	attempt := newNativeSmartWSAttempt(key, groupID, account, nativeSmartWSRequestFieldsFrom(top), observer)
	if model := c.GetString(nativeSmartWSBillingModelKey); model != "" {
		attempt.billingModel = model
	}
	if _, present := c.Get(nativeSmartWSClientStreamKey); present {
		attempt.stream = c.GetBool(nativeSmartWSClientStreamKey)
	}
	c.Set(nativeSmartWSAttemptKey, attempt)
	c.Set(nativeSmartWSObservedKey, nil)
	opts := smartws.Options{
		AllowTarget: true, DisableReuse: disableReuse, ReadTimeout: s.nativeSmartWS.upstreamReadTimeout(),
		MaxFrameBytes:    openAIWSMessageReadLimitBytes,
		RequireWebSearch: nativeSmartWSHasSearch(top),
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
	if prepared {
		opts.WireMessage = wire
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
	id, _ := nativeSmartWSEffectiveGroupAndSwitch(ctx, key)
	return id
}

// nativeSmartWSGroupSwitch reports the serving group's own switch, ignoring the
// key's original group: a request that has no group object in context is not
// authorized by the switch, only by the deployment allowlist.
func nativeSmartWSGroupSwitch(ctx context.Context) bool {
	if group, ok := ctx.Value(ctxkey.Group).(*Group); ok && group != nil {
		return group.SmartWSEnabled
	}
	return false
}

// nativeSmartWSEffectiveGroupAndSwitch returns the group that will serve this
// request together with its SmartWS switch. A key loaded without a group object
// reports switched-off, so only the deployment allowlist can enable it.
func nativeSmartWSEffectiveGroupAndSwitch(ctx context.Context, key *APIKey) (int64, bool) {
	if value := ctx.Value(ctxkey.Group); value != nil {
		if group, ok := value.(*Group); ok && group != nil {
			return group.ID, group.SmartWSEnabled
		}
		// A present but invalid final routing context cannot fall back to the
		// key's original group and accidentally authorize another group.
		return 0, false
	}
	if key.GroupID != nil {
		return *key.GroupID, false
	}
	return 0, false
}

// nativeSmartWSHasSearch answers from the request's top-level index so a large
// body is not rescanned just to find the tools array.
func nativeSmartWSHasSearch(top BodyTop) bool {
	for _, tool := range top.Get("tools").Array() {
		switch tool.Get("type").String() {
		case "web_search", "web_search_preview", "web_search_preview_2025_03_11":
			return true
		}
	}
	return false
}
