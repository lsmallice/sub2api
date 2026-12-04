package service

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/config"
	"github.com/Wei-Shaw/sub2api/internal/pkg/ctxkey"
	"github.com/Wei-Shaw/sub2api/internal/pkg/smartws"
	"github.com/gin-gonic/gin"
	"github.com/gorilla/websocket"
	"github.com/stretchr/testify/require"
	"github.com/tidwall/gjson"
)

func nativeSmartWSTestConfig() *config.Config {
	cfg := &config.Config{}
	cfg.Security.URLAllowlist.AllowPrivateHosts = true
	cfg.Security.URLAllowlist.AllowInsecureHTTP = true
	cfg.Gateway.OpenAIWS.Enabled = true
	cfg.Gateway.OpenAIWS.OAuthEnabled = true
	cfg.Gateway.OpenAIWS.ResponsesWebsocketsV2 = true
	return cfg
}

func nativeSmartWSTestAccount() *Account {
	return &Account{ID: 9, Name: "mock-oauth", Type: AccountTypeOAuth, Platform: PlatformOpenAI, Concurrency: 4,
		Credentials: map[string]any{"access_token": "mock-token", "chatgpt_account_id": "mock-account"},
		Extra:       map[string]any{"responses_websockets_v2_enabled": true}}
}

func nativeSmartWSTestRequest(t testing.TB, target, raw string) (*gin.Context, *http.Request) {
	t.Helper()
	c, _ := gin.CreateTestContext(httptest.NewRecorder())
	c.Request = httptest.NewRequest(http.MethodPost, "/v1/responses", nil)
	c.Request.Header.Set("thread-id", "same-thread")
	c.Request.Header.Set("User-Agent", "codex_cli_rs/0.146.0")
	groupID := int64(3)
	c.Set("api_key", &APIKey{ID: 5, UserID: 7, GroupID: &groupID})
	SetOpenAIClientTransport(c, OpenAIClientTransportHTTP)
	c.Set(nativeSmartWSGuardKey, true)
	req, err := http.NewRequestWithContext(WithOpsGinContext(c.Request.Context(), c), http.MethodPost, target, strings.NewReader(raw))
	require.NoError(t, err)
	req.Header.Set("Authorization", "Bearer mock-token")
	req.Header.Set("ChatGPT-Account-Id", "mock-account")
	return c, req
}

func nativeSmartWSTestPool(t *testing.T, s *OpenAIGatewayService, target string) {
	t.Helper()
	p, err := smartws.NewBetaPoolFromEnv(func(ctx context.Context, dialer *websocket.Dialer, _ string, headers http.Header) (*websocket.Conn, *http.Response, error) {
		return dialer.DialContext(ctx, "ws"+strings.TrimPrefix(target, "http"), headers)
	})
	require.NoError(t, err)
	s.nativeSmartWS = nativeSmartWSRuntime{initialized: true, enabled: true, groups: map[int64]bool{3: true, 4: true}, pool: p}
	t.Cleanup(s.closeNativeSmartWSPool)
}

func TestNativeSmartWSDisabledAndPolicyCompatibility(t *testing.T) {
	for _, mode := range []string{"explicit_off", "group_missing", "group_excluded", "global_http", "account_http", "account_off", "oauth_off", "mode_off", "mode_http_bridge", "v1_only", "api_key", "downstream_ws", "untrusted", "continuation", "compact", "no_guard"} {
		t.Run(mode, func(t *testing.T) {
			t.Setenv("NATIVE_SMARTWS_ENABLED", "true")
			t.Setenv("NATIVE_SMARTWS_GROUP_IDS", "3")
			cfg, account := nativeSmartWSTestConfig(), nativeSmartWSTestAccount()
			c, req := nativeSmartWSTestRequest(t, chatgptCodexURL, `{"model":"gpt-5","input":"hello"}`)
			switch mode {
			case "explicit_off":
				t.Setenv("NATIVE_SMARTWS_ENABLED", "false")
			case "group_missing":
				t.Setenv("NATIVE_SMARTWS_GROUP_IDS", "")
			case "group_excluded":
				t.Setenv("NATIVE_SMARTWS_GROUP_IDS", "4")
			case "global_http":
				cfg.Gateway.OpenAIWS.ForceHTTP = true
			case "account_http":
				account.Extra["openai_ws_force_http"] = true
			case "account_off":
				account.Extra["responses_websockets_v2_enabled"] = false
			case "oauth_off":
				cfg.Gateway.OpenAIWS.OAuthEnabled = false
			case "mode_off", "mode_http_bridge":
				cfg.Gateway.OpenAIWS.ModeRouterV2Enabled = true
				account.Extra["openai_oauth_responses_websockets_v2_mode"] = strings.TrimPrefix(mode, "mode_")
			case "v1_only":
				cfg.Gateway.OpenAIWS.ResponsesWebsocketsV2 = false
				cfg.Gateway.OpenAIWS.ResponsesWebsockets = true
			case "api_key":
				account.Type = AccountTypeAPIKey
				cfg.Gateway.OpenAIWS.APIKeyEnabled = true
			case "downstream_ws":
				SetOpenAIClientTransport(c, OpenAIClientTransportWS)
			case "untrusted":
				c.Set("api_key", (*APIKey)(nil))
				req.Header.Set("X-User-ID", "7")
			case "continuation":
				c.Set(nativeSmartWSContinuationKey, true)
			case "compact":
				c.Request.URL.Path = "/v1/responses/compact"
			case "no_guard":
				c.Set(nativeSmartWSGuardKey, false)
			}
			s := &OpenAIGatewayService{cfg: cfg}
			defer s.closeNativeSmartWSPool()
			req.GetBody = func() (io.ReadCloser, error) {
				t.Fatal("ineligible request must not copy or scan the body")
				return nil, errors.New("unexpected GetBody")
			}
			resp, handled, err := s.tryNativeSmartWS(req, "", account)
			require.NoError(t, err)
			require.False(t, handled)
			require.Nil(t, resp)
			require.Nil(t, s.nativeSmartWS.pool, "ineligible request must not initialize a pool")
			body, err := io.ReadAll(req.Body)
			require.NoError(t, err)
			require.JSONEq(t, `{"model":"gpt-5","input":"hello"}`, string(body))
		})
	}
}

func TestNativeSmartWSLargeHTTPPayloadAndPluginPrecedence(t *testing.T) {
	t.Setenv("NATIVE_SMARTWS_ENABLED", "true")
	t.Setenv("NATIVE_SMARTWS_GROUP_IDS", "3")
	for _, size := range []int{40 << 20, 45 << 20} {
		t.Run(fmt.Sprint(size), func(t *testing.T) {
			raw := `{"input":"` + strings.Repeat("x", size) + `"}`
			_, req := nativeSmartWSTestRequest(t, chatgptCodexURL, raw)
			upstream := &httpUpstreamSequenceRecorder{responses: []*http.Response{{StatusCode: 200, Header: make(http.Header), Body: http.NoBody}}}
			s := &OpenAIGatewayService{cfg: nativeSmartWSTestConfig(), httpUpstream: upstream}
			c := OpsGinContextFrom(req.Context())
			_, eligible := s.prepareNativeSmartWSForward(req.Context(), c, nativeSmartWSTestAccount(), []byte(raw))
			require.False(t, eligible)
			_, indexed := c.Get(bodyTopMemoKey)
			require.False(t, indexed, "oversized body must bypass SmartWS before body indexing")
			req.GetBody = func() (io.ReadCloser, error) {
				t.Fatal("oversized HTTP body must not be copied by SmartWS")
				return nil, errors.New("unexpected GetBody")
			}
			resp, err := s.doOpenAIUpstreamOnce(req, "", nativeSmartWSTestAccount())
			require.NoError(t, err)
			_ = resp.Body.Close()
			require.Equal(t, 1, upstream.callCount)
			require.Equal(t, raw, string(upstream.bodies[0]))
			require.Nil(t, s.nativeSmartWS.pool)
		})
	}
	_, req := nativeSmartWSTestRequest(t, chatgptCodexURL, `{"input":"hello"}`)
	manager := &PluginManager{}
	manager.route.Store(&pluginRoute{rolloutPercent: 100, unavailable: "mock-offline"})
	s := &OpenAIGatewayService{cfg: nativeSmartWSTestConfig(), pluginManager: manager}
	_, err := s.doOpenAIUpstreamOnce(req, "", nativeSmartWSTestAccount())
	require.ErrorContains(t, err, "mock-offline")
	require.Nil(t, s.nativeSmartWS.pool, "bound plugin must not be bypassed")
}

func TestNativeSmartWSForwardCandidateClearsMarkersBeforeDisabledGate(t *testing.T) {
	for _, mode := range []string{"explicit_off", "api_key", "group_excluded", "invalid_group", "force_http"} {
		t.Run(mode, func(t *testing.T) {
			t.Setenv("NATIVE_SMARTWS_ENABLED", "true")
			t.Setenv("NATIVE_SMARTWS_GROUP_IDS", "3")
			account := nativeSmartWSTestAccount()
			c, req := nativeSmartWSTestRequest(t, chatgptCodexURL, "")
			switch mode {
			case "explicit_off":
				t.Setenv("NATIVE_SMARTWS_ENABLED", "false")
			case "api_key":
				account.Type = AccountTypeAPIKey
			case "group_excluded":
				req = req.WithContext(context.WithValue(req.Context(), ctxkey.Group, &Group{ID: 4}))
			case "invalid_group":
				req = req.WithContext(context.WithValue(req.Context(), ctxkey.Group, "3"))
			case "force_http":
				account.Extra["openai_ws_force_http"] = true
			}
			c.Set(nativeSmartWSAttemptKey, &nativeSmartWSAttempt{outcome: NativeSmartWSOutcome{Dispatched: true}})
			c.Set(nativeSmartWSObservedKey, NativeSmartWSOutcome{AttemptID: "old"})
			c.Set(nativeSmartWSHTTPFallbackKey, true)
			c.Set(nativeSmartWSContinuationKey, true)
			c.Set(nativeSmartWSClientStreamKey, true)
			c.Set(nativeSmartWSBillingModelKey, "old-model")
			s := &OpenAIGatewayService{cfg: nativeSmartWSTestConfig()}
			body := []byte(`{"input":"` + strings.Repeat("x", 32<<10) + `","model":"gpt-5","stream":true}`)
			model, eligible := s.prepareNativeSmartWSForward(req.Context(), c, account, body)
			require.False(t, eligible)
			require.Empty(t, model)
			_, indexed := c.Get(bodyTopMemoKey)
			require.False(t, indexed, "disabled transport must not initialize a body index")
			require.Nil(t, s.nativeSmartWS.pool)
			require.Nil(t, nativeSmartWSAttemptFrom(c))
			_, observed := ObservedNativeSmartWSOutcome(c)
			require.False(t, observed)
			for _, key := range []string{nativeSmartWSGuardKey, nativeSmartWSHTTPFallbackKey, nativeSmartWSContinuationKey, nativeSmartWSClientStreamKey} {
				require.False(t, c.GetBool(key), key)
			}
			require.Empty(t, c.GetString(nativeSmartWSBillingModelKey))
			require.NoError(t, nativeSmartWSReplayError(req), "prior attempt cannot block fresh HTTP forwarding")
		})
	}
}

func TestNativeSmartWSIdentityIncludesEffectiveGroupAndSelectedAccount(t *testing.T) {
	for _, changed := range []string{"group", "user", "key", "account", "execution"} {
		t.Run(changed, func(t *testing.T) {
			var dials, turns atomic.Int32
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				conn, err := (&websocket.Upgrader{}).Upgrade(w, r, nil)
				if err != nil {
					return
				}
				defer conn.Close()
				dials.Add(1)
				for {
					if _, _, err := conn.ReadMessage(); err != nil {
						return
					}
					n := turns.Add(1)
					_ = conn.WriteMessage(websocket.TextMessage, []byte(fmt.Sprintf(`{"type":"response.completed","response":{"id":"resp_%d","status":"completed","usage":{"output_tokens":1}}}`, n)))
				}
			}))
			defer srv.Close()
			s := &OpenAIGatewayService{cfg: nativeSmartWSTestConfig()}
			nativeSmartWSTestPool(t, s, srv.URL)
			var observed []NativeSmartWSOutcome
			s.SetNativeSmartWSObserver(func(_ context.Context, outcome NativeSmartWSOutcome) { observed = append(observed, outcome) })
			for i := 0; i < 3; i++ {
				c, req := nativeSmartWSTestRequest(t, srv.URL+"/responses", `{"input":"hello"}`)
				c.Request.Header.Set("X-User-ID", fmt.Sprint(100+i))
				c.Request.Header.Set("X-Group-ID", fmt.Sprint(100+i))
				account := nativeSmartWSTestAccount()
				if i == 2 {
					value, _ := c.Get("api_key")
					key := value.(*APIKey)
					switch changed {
					case "group":
						req = req.WithContext(context.WithValue(req.Context(), ctxkey.Group, &Group{ID: 4}))
					case "user":
						key.UserID++
					case "key":
						key.ID++
					case "account":
						account.ID++
					case "execution":
						c.Request.Header.Set("thread-id", "other-thread")
					}
				}
				resp, handled, err := s.tryNativeSmartWS(req, "", account)
				require.NoError(t, err)
				require.True(t, handled)
				_, err = io.ReadAll(resp.Body)
				require.NoError(t, err)
				_ = resp.Body.Close()
				_, err = finishNativeSmartWSForward(req.Context(), c, &OpenAIForwardResult{}, nil, "gpt-5")
				require.NoError(t, err)
				if i == 1 {
					require.EqualValues(t, 1, dials.Load(), "identical trusted identity reuses")
				}
			}
			require.EqualValues(t, 2, dials.Load(), "changed identity requires another socket")
			require.Len(t, observed, 3)
			if changed == "group" {
				require.EqualValues(t, 4, observed[2].GroupID)
			}
			if changed == "account" {
				require.EqualValues(t, 10, observed[2].AccountID)
			}
		})
	}
}

func TestNativeSmartWSEffectiveGroupControlsAllowlist(t *testing.T) {
	t.Setenv("NATIVE_SMARTWS_ENABLED", "true")
	t.Setenv("NATIVE_SMARTWS_GROUP_IDS", "3")
	_, req := nativeSmartWSTestRequest(t, chatgptCodexURL, `{"input":"hello"}`)
	req = req.WithContext(context.WithValue(req.Context(), ctxkey.Group, &Group{ID: 4}))
	s := &OpenAIGatewayService{cfg: nativeSmartWSTestConfig()}
	defer s.closeNativeSmartWSPool()
	_, handled, err := s.tryNativeSmartWS(req, "", nativeSmartWSTestAccount())
	require.NoError(t, err)
	require.False(t, handled, "key's original allowed group does not authorize final routing group")
}

func TestNativeSmartWSForwardUncertainAndPartialUsage(t *testing.T) {
	for _, mode := range []string{"before_output", "partial_usage", "terminal_failure", "completed", "fields_completed", "effective_group_completed", "buffered_partial", "passthrough_partial", "done_failed", "completed_failed", "done_incomplete", "completed_incomplete"} {
		t.Run(mode, func(t *testing.T) {
			success := strings.HasSuffix(mode, "completed")
			var received atomic.Int32
			var framesMu sync.Mutex
			var requestFrame []byte
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				conn, err := (&websocket.Upgrader{}).Upgrade(w, r, nil)
				if err != nil {
					return
				}
				defer conn.Close()
				_, data, err := conn.ReadMessage()
				if err != nil {
					return
				}
				received.Add(1)
				framesMu.Lock()
				requestFrame = bytes.Clone(data)
				framesMu.Unlock()
				if mode == "before_output" {
					return
				}
				_ = conn.WriteMessage(websocket.TextMessage, []byte(`{"type":"response.created","response":{"id":"resp_native"}}`))
				if mode == "terminal_failure" {
					_ = conn.WriteMessage(websocket.TextMessage, []byte(`{"type":"error","error":{"code":"server_error","message":"failed"}}`))
					_ = conn.WriteMessage(websocket.TextMessage, []byte(`{"type":"response.failed","response":{"id":"resp_native","status":"failed","usage":{"input_tokens":11,"output_tokens":2},"error":{"code":"server_error","message":"failed"}}}`))
					return
				}
				if mode == "done_failed" || mode == "completed_failed" || mode == "done_incomplete" || mode == "completed_incomplete" {
					typ, status, _ := strings.Cut(mode, "_")
					_ = conn.WriteMessage(websocket.TextMessage, []byte(fmt.Sprintf(`{"type":"response.%s","response":{"id":"resp_native","status":%q,"usage":{"input_tokens":11,"output_tokens":2},"incomplete_details":{"reason":"max_output_tokens"}}}`, typ, status)))
					return
				}
				_ = conn.WriteMessage(websocket.TextMessage, []byte(`{"type":"response.output_text.delta","response_id":"resp_native","delta":"hello","usage":{"input_tokens":11,"output_tokens":2}}`))
				if success {
					_ = conn.WriteMessage(websocket.TextMessage, []byte(`{"type":"response.completed","response":{"id":"resp_native","model":"gpt-5","status":"completed","output":[],"usage":{"input_tokens":11,"output_tokens":2}}}`))
					_, _, _ = conn.ReadMessage()
				}
			}))
			defer srv.Close()
			upstream := &httpUpstreamSequenceRecorder{}
			s := &OpenAIGatewayService{cfg: nativeSmartWSTestConfig(), httpUpstream: upstream}
			nativeSmartWSTestPool(t, s, srv.URL)
			var outcomes []NativeSmartWSOutcome
			s.SetNativeSmartWSObserver(func(_ context.Context, o NativeSmartWSOutcome) { outcomes = append(outcomes, o) })
			stream := mode != "buffered_partial"
			raw := fmt.Sprintf(`{"model":"gpt-5","stream":%t,"instructions":"Help with the task.","service_tier":"priority","reasoning":{"effort":"high"},"input":[{"role":"user","content":"hello"}]}`, stream)
			if mode == "fields_completed" {
				raw = `{"model":"gpt-5","stream":true,"instructions":"Help with the task.","service_tier":"priority","reasoning":{"effort":"high"},"tools":[{"type":"function","name":"run","parameters":{"type":"object","properties":{}}}],"input":[{"type":"reasoning","id":"rs_1","summary":[],"encrypted_content":"opaque"},{"type":"function_call","call_id":"call_1","name":"run","arguments":"{}"},{"type":"function_call_output","call_id":"call_1","output":"ok"},{"role":"user","content":"continue"}],"include":["reasoning.encrypted_content"]}`
			}
			c, _ := nativeSmartWSTestRequest(t, chatgptCodexURL, raw)
			ctx := WithOpsGinContext(c.Request.Context(), c)
			if mode == "effective_group_completed" {
				ctx = context.WithValue(ctx, ctxkey.Group, &Group{ID: 4})
				s.nativeSmartWS.groups = map[int64]bool{4: true}
			}
			account := nativeSmartWSTestAccount()
			if mode == "passthrough_partial" {
				account.Extra["openai_passthrough"] = true
			}
			result, err := s.Forward(ctx, c, account, []byte(raw))
			if success {
				require.NoError(t, err)
			} else {
				require.Error(t, err)
				var failover *UpstreamFailoverError
				require.False(t, errors.As(err, &failover), "dispatched attempts cannot trigger handler retry")
				var noReplay *nativeSmartWSNoReplayError
				require.ErrorAs(t, err, &noReplay)
			}
			require.EqualValues(t, 1, received.Load())
			require.Zero(t, upstream.callCount, "no HTTP replay after uncertain write/stream")
			require.Len(t, outcomes, 1, "paired errors produce one outcome")
			require.True(t, outcomes[0].Dispatched)
			require.Equal(t, success, outcomes[0].Success)
			if mode == "effective_group_completed" {
				require.EqualValues(t, 4, outcomes[0].GroupID, "Forward uses the effective routing group instead of the key's original group")
				require.Equal(t, account.ID, outcomes[0].AccountID)
			}
			if mode != "before_output" {
				require.NotNil(t, result)
				require.Equal(t, 11, result.Usage.InputTokens)
				require.Equal(t, 2, result.Usage.OutputTokens)
				require.Equal(t, 11, outcomes[0].Usage.InputTokens)
				require.Equal(t, stream, result.Stream, "billing retains the downstream stream mode")
				require.Equal(t, mode == "terminal_failure" || strings.HasSuffix(mode, "_failed"), result.NonBillableUpstreamError, "explicit errors retain existing billing policy")
				require.NotNil(t, result.ServiceTier)
				require.Equal(t, "priority", *result.ServiceTier, "billing retains normalized service tier")
				if strings.HasSuffix(mode, "_incomplete") {
					require.Equal(t, "response.incomplete", outcomes[0].TerminalEvent)
					require.Equal(t, "max_output_tokens", outcomes[0].ErrorCode)
					require.False(t, outcomes[0].Uncertain, "attributed terminal failure is known, but still not replayable")
				}
			}
			framesMu.Lock()
			sent := bytes.Clone(requestFrame)
			framesMu.Unlock()
			require.Equal(t, "priority", gjson.GetBytes(sent, "service_tier").String())
			require.Equal(t, "high", gjson.GetBytes(sent, "reasoning.effort").String())
			require.Equal(t, "response.create", gjson.GetBytes(sent, "type").String())
			if mode == "fields_completed" {
				require.Equal(t, "run", gjson.GetBytes(sent, "tools.0.name").String())
				require.Equal(t, "opaque", gjson.GetBytes(sent, `input.#(type=="reasoning").encrypted_content`).String())
				require.Equal(t, "ok", gjson.GetBytes(sent, `input.#(type=="function_call_output").output`).String())
				require.Contains(t, gjson.GetBytes(sent, "include").Raw, "reasoning.encrypted_content")
			}
		})
	}
}

func TestNativeSmartWSNoReplayEvenForInternalRetryAndClose(t *testing.T) {
	c, req := nativeSmartWSTestRequest(t, chatgptCodexURL, `{"input":"hello"}`)
	key, _ := c.Get("api_key")
	a := newNativeSmartWSAttempt(key.(*APIKey), 3, nativeSmartWSTestAccount(), nativeSmartWSRequestFields{}, nil)
	a.dispatched()
	c.Set(nativeSmartWSAttemptKey, a)
	s := &OpenAIGatewayService{}
	_, err := s.doOpenAIUpstreamOnce(req, "", nativeSmartWSTestAccount())
	require.Error(t, err, "retry must stop before plugin, WS or HTTP")
	s.CloseOpenAIWSPool()
	pool, _ := s.nativeSmartWSPoolForGroup(3, false)
	require.Nil(t, pool)
	require.True(t, s.NativeSmartWSStats()["closed"].(bool))
}

func TestNativeSmartWSObserverDoesNotMarkHeadersOrHeartbeatSuccessful(t *testing.T) {
	c, req := nativeSmartWSTestRequest(t, chatgptCodexURL, `{"input":"hello"}`)
	key, _ := c.Get("api_key")
	var outcomes []NativeSmartWSOutcome
	a := newNativeSmartWSAttempt(key.(*APIKey), 3, nativeSmartWSTestAccount(), nativeSmartWSRequestFields{}, func(_ context.Context, o NativeSmartWSOutcome) { outcomes = append(outcomes, o) })
	c.Set(nativeSmartWSAttemptKey, a)
	a.dispatched()
	a.event(&OpenAIGatewayService{}, []byte(`{"type":"keepalive"}`), false)
	_, err := finishNativeSmartWSForward(req.Context(), c, nil, context.Canceled, "gpt-5")
	require.ErrorIs(t, err, context.Canceled)
	_, _ = finishNativeSmartWSForward(req.Context(), c, nil, context.Canceled, "gpt-5")
	require.Len(t, outcomes, 1)
	require.False(t, outcomes[0].Success)
	require.True(t, outcomes[0].Cancelled)
	require.True(t, outcomes[0].Uncertain)
	require.NotEmpty(t, outcomes[0].AttemptID)
	require.Less(t, outcomes[0].Duration, time.Second)
	observed, ok := ObservedNativeSmartWSOutcome(c)
	require.True(t, ok)
	require.Equal(t, outcomes[0].AttemptID, observed.AttemptID)
}

func TestNativeSmartWSPreSendFallbackPreservesBodyAndDisablesRedirects(t *testing.T) {
	var handshakes atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		handshakes.Add(1)
		w.WriteHeader(http.StatusUpgradeRequired)
	}))
	defer srv.Close()
	upstream := &httpUpstreamSequenceRecorder{responses: []*http.Response{{StatusCode: 200, Header: make(http.Header), Body: http.NoBody}}}
	s := &OpenAIGatewayService{cfg: nativeSmartWSTestConfig(), httpUpstream: upstream}
	nativeSmartWSTestPool(t, s, srv.URL)
	var outcomes int
	s.SetNativeSmartWSObserver(func(context.Context, NativeSmartWSOutcome) { outcomes++ })
	raw := `{"model":"gpt-5","service_tier":"priority","input":"hello"}`
	c, req := nativeSmartWSTestRequest(t, srv.URL+"/responses", raw)
	resp, err := s.doOpenAIUpstreamOnce(req, "", nativeSmartWSTestAccount())
	require.NoError(t, err)
	_ = resp.Body.Close()
	require.EqualValues(t, 1, handshakes.Load())
	require.Equal(t, 1, upstream.callCount)
	require.Equal(t, raw, string(upstream.bodies[0]))
	require.True(t, HTTPUpstreamRedirectsDisabled(upstream.reqs[0].Context()))
	require.Zero(t, outcomes, "HTTP fallback is observed by general HTTP middleware")
	_, observed := ObservedNativeSmartWSOutcome(c)
	require.False(t, observed)
}

func TestNativeSmartWSHandshakeRefusalAndMissingObserver(t *testing.T) {
	for _, installed := range []bool{false, true} {
		t.Run(fmt.Sprint(installed), func(t *testing.T) {
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				w.Header().Set("Content-Type", "application/json")
				w.WriteHeader(http.StatusBadRequest)
				_, _ = io.WriteString(w, `{"error":{"code":"invalid_request_error","message":"bad tools"}}`)
			}))
			defer srv.Close()
			s := &OpenAIGatewayService{cfg: nativeSmartWSTestConfig()}
			nativeSmartWSTestPool(t, s, srv.URL)
			var outcomes []NativeSmartWSOutcome
			if installed {
				s.SetNativeSmartWSObserver(func(_ context.Context, o NativeSmartWSOutcome) { outcomes = append(outcomes, o) })
			}
			c, req := nativeSmartWSTestRequest(t, srv.URL+"/responses", `{"input":"hello"}`)
			resp, handled, err := s.tryNativeSmartWS(req, "", nativeSmartWSTestAccount())
			require.NoError(t, err)
			require.True(t, handled)
			require.Equal(t, 400, resp.StatusCode)
			body, err := io.ReadAll(resp.Body)
			require.NoError(t, err)
			_ = resp.Body.Close()
			require.Contains(t, string(body), "bad tools")
			_, _ = finishNativeSmartWSForward(req.Context(), c, nil, errors.New("bad request"), "gpt-5")
			_, observed := ObservedNativeSmartWSOutcome(c)
			require.Equal(t, installed, observed)
			if installed {
				require.Len(t, outcomes, 1)
				require.Equal(t, 400, outcomes[0].HandshakeStatus)
				require.Equal(t, 400, outcomes[0].Status)
				require.False(t, outcomes[0].Dispatched)
				require.False(t, outcomes[0].Success)
			}
		})
	}
}

// The gateway already read the body to inspect it. The frame it prepared must
// reach the pool unchanged, so a large request is never read and encoded twice.
func TestNativeSmartWSPreparesFrameOnceForThePool(t *testing.T) {
	var framesMu sync.Mutex
	var frame []byte
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		conn, err := (&websocket.Upgrader{}).Upgrade(w, r, nil)
		if err != nil {
			return
		}
		defer conn.Close()
		_, data, err := conn.ReadMessage()
		if err != nil {
			return
		}
		framesMu.Lock()
		frame = bytes.Clone(data)
		framesMu.Unlock()
		_ = conn.WriteMessage(websocket.TextMessage, []byte(`{"type":"response.created","response":{"id":"resp_once"}}`))
		_ = conn.WriteMessage(websocket.TextMessage, []byte(`{"type":"response.completed","response":{"id":"resp_once","status":"completed","usage":{"input_tokens":1,"output_tokens":1}}}`))
		_, _, _ = conn.ReadMessage()
	}))
	defer srv.Close()
	s := &OpenAIGatewayService{cfg: nativeSmartWSTestConfig()}
	nativeSmartWSTestPool(t, s, srv.URL)
	raw := `{"model":"gpt-5","stream":true,"input":[{"role":"user","content":"hello"}]}`
	_, req := nativeSmartWSTestRequest(t, srv.URL+"/responses", raw)
	var reads atomic.Int32
	inner := req.GetBody
	req.GetBody = func() (io.ReadCloser, error) {
		reads.Add(1)
		return inner()
	}
	resp, handled, err := s.tryNativeSmartWS(req, "", nativeSmartWSTestAccount())
	require.True(t, handled)
	require.NoError(t, err)
	_, _ = io.ReadAll(resp.Body)
	_ = resp.Body.Close()
	require.EqualValues(t, 1, reads.Load(), "the pool must send the frame the gateway already prepared")
	framesMu.Lock()
	defer framesMu.Unlock()
	require.Contains(t, string(frame), `"type":"response.create"`)
	require.Contains(t, string(frame), `"input":[{"role":"user","content":"hello"}]`)
}

func TestNativeSmartWSReadTimeoutConfiguration(t *testing.T) {
	lookup := func(values map[string]string) func(string) (string, bool) {
		return func(key string) (string, bool) {
			value, ok := values[key]
			return value, ok
		}
	}
	for _, tc := range []struct {
		name   string
		value  string
		expect time.Duration
		reject bool
	}{
		{name: "default", expect: 5 * time.Minute},
		{name: "blank", value: " ", expect: 5 * time.Minute},
		{name: "override", value: "120", expect: 120 * time.Second},
		{name: "bounds", value: "3600", expect: time.Hour},
		{name: "zero", value: "0", reject: true},
		{name: "negative", value: "-1", reject: true},
		{name: "above range", value: "3601", reject: true},
		{name: "not a number", value: "abc", reject: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			values := map[string]string{}
			if tc.value != "" {
				values["NATIVE_SMARTWS_READ_TIMEOUT_SECONDS"] = tc.value
			}
			timeout, err := nativeSmartWSReadTimeoutFromEnv(lookup(values))
			if tc.reject {
				require.ErrorContains(t, err, "NATIVE_SMARTWS_READ_TIMEOUT_SECONDS")
				return
			}
			require.NoError(t, err)
			require.Equal(t, tc.expect, timeout)
		})
	}
	require.Equal(t, 5*time.Minute, (&nativeSmartWSRuntime{}).upstreamReadTimeout())
}

// The attempt reads model, stream, service_tier and reasoning.effort from the
// request's top-level index. These values must stay identical to gjson's, for
// both the indexed and the small-body passthrough path.
func TestNativeSmartWSRequestFieldsMatchGJSON(t *testing.T) {
	previous := bodyTopMinBytes.Swap(1)
	t.Cleanup(func() { bodyTopMinBytes.Store(previous) })
	large := strings.Repeat("x", 64<<10)
	for _, body := range []string{
		`{"model":"gpt-5","stream":true,"service_tier":"priority","reasoning":{"effort":"high"}}`,
		`{"input":"` + large + `","model":"gpt-5.1","stream":false,"service_tier":"flex","reasoning":{"effort":"low"}}`,
		`{"reasoning":{},"model":"m"}`,
		`{"model":42,"stream":"yes","service_tier":null}`,
		`{"model":{"nested":true},"reasoning":"text"}`,
		`{}`,
		`not json at all`,
	} {
		c, _ := gin.CreateTestContext(httptest.NewRecorder())
		c.Request = httptest.NewRequest(http.MethodPost, "/v1/responses", nil)
		fields := nativeSmartWSRequestFieldsFrom(RequestBodyTop(c, []byte(body)))
		require.Equal(t, gjson.Get(body, "model").String(), fields.model, body)
		require.Equal(t, gjson.Get(body, "stream").Bool(), fields.stream, body)
		require.Equal(t, gjson.Get(body, "service_tier").String(), fields.serviceTier, body)
		require.Equal(t, gjson.Get(body, "reasoning.effort").String(), fields.reasoningEffort, body)
	}
}

func TestNativeSmartWSHasSearchMatchesGJSON(t *testing.T) {
	previous := bodyTopMinBytes.Swap(1)
	t.Cleanup(func() { bodyTopMinBytes.Store(previous) })
	large := strings.Repeat("x", 64<<10)
	for _, body := range []string{
		`{"tools":[{"type":"function"}],"input":"` + large + `","tools":[{"type":"web_search"}]}`,
		`{"input":"` + large + `","tools":[{"type":"web_search_preview"}]}`,
		`{"tools":[{"type":"web_search_preview_2025_03_11"}]}`,
		`{"tools":[{"type":"function"}]}`,
		`{"tools":"not-an-array"}`,
		`{"tools":[]}`,
		`{}`,
	} {
		c, _ := gin.CreateTestContext(httptest.NewRecorder())
		c.Request = httptest.NewRequest(http.MethodPost, "/v1/responses", nil)
		want := false
		for _, tool := range gjson.Get(body, "tools").Array() {
			switch tool.Get("type").String() {
			case "web_search", "web_search_preview", "web_search_preview_2025_03_11":
				want = true
			}
		}
		require.Equal(t, want, nativeSmartWSHasSearch(RequestBodyTop(c, []byte(body))), body)
	}
}
