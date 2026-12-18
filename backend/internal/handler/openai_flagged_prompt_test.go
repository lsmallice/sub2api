//go:build unit

package handler

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/config"
	"github.com/Wei-Shaw/sub2api/internal/repository"
	"github.com/Wei-Shaw/sub2api/internal/server/middleware"
	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/alicebob/miniredis/v2"
	coderws "github.com/coder/websocket"
	"github.com/gin-gonic/gin"
	"github.com/redis/go-redis/v9"
	"github.com/stretchr/testify/require"
)

const flaggedFixture = `{"error":{"type":"invalid_request_error","code":"invalid_prompt","message":"Invalid prompt: your prompt was flagged as potentially violating our usage policies. Please try again with a different prompt."}}`

func newFlaggedPromptRouter(t *testing.T, cache service.GatewayCache, upstream service.HTTPUpstream, logs *contentModerationHandlerTestRepo) http.Handler {
	return flaggedPromptRouterWithConfig(t, cache, upstream, logs, "")
}

func flaggedPromptRouterWithConfig(t *testing.T, cache service.GatewayCache, upstream service.HTTPUpstream, logs *contentModerationHandlerTestRepo, moderationConfig string) http.Handler {
	t.Helper()
	gid := int64(44)
	cfg := &config.Config{RunMode: config.RunModeSimple}
	cfg.Default.RateMultiplier = 1
	cfg.Gateway.MaxAccountSwitches = 2
	cfg.Gateway.FailoverOn400 = true
	account := service.Account{ID: 2, Name: "test", Platform: service.PlatformOpenAI, Type: service.AccountTypeAPIKey, Status: service.StatusActive, Schedulable: true, Concurrency: 10, GroupIDs: []int64{gid}, Credentials: map[string]any{"api_key": "fixture", "base_url": "https://api.example.test"}, Extra: map[string]any{"openai_passthrough": true}}
	settingsRepo := &contentModerationHandlerSettingRepo{values: map[string]string{
		service.SettingKeyContentModerationConfig:  moderationConfig,
		service.SettingKeyRiskControlEnabled:       "true",
		service.SettingKeyCyberSessionBlockEnabled: "true", service.SettingKeyCyberSessionBlockTTLSeconds: "60",
	}}
	settings := service.NewSettingService(settingsRepo, nil)
	billing := service.NewBillingCacheService(nil, nil, nil, nil, nil, nil, cfg, nil)
	t.Cleanup(billing.Stop)
	svc := service.NewOpenAIGatewayService(&openAIWSUsageHandlerAccountRepoStub{account: account}, nil, nil, nil, nil, nil, cache, cfg, nil, nil, service.NewBillingService(cfg, nil), nil, billing, upstream, &service.DeferredService{}, nil, nil, nil, nil, nil, settings, nil)
	h := NewOpenAIGatewayHandler(svc, service.NewConcurrencyService(nil), billing, service.NewAPIKeyService(nil, nil, nil, nil, nil, nil, cfg), nil, nil, nil, nil, cfg)
	if logs != nil {
		h.contentModerationService = service.NewContentModerationService(settingsRepo, logs, nil, nil, nil, nil, nil, nil)
		t.Cleanup(h.contentModerationService.Stop)
	}
	router := gin.New()
	router.Use(middleware.RequestLogger(), middleware.ClientRequestID())
	if logs != nil {
		setupOpsErrorLogTestQueue(t, 8)
		router.Use(OpsErrorLoggerMiddleware(service.NewOpsService(nil, nil, nil, nil, nil, nil, nil, nil, nil, nil, nil)))
	}
	router.Use(func(c *gin.Context) {
		key := &service.APIKey{ID: 55, UserID: 77, GroupID: &gid, User: &service.User{ID: 77, Status: service.StatusActive, Balance: 100}, Group: &service.Group{ID: gid, Platform: service.PlatformOpenAI, Status: service.StatusActive, Hydrated: true, AllowMessagesDispatch: true, CrossProtocolConversionEnabled: true}}
		c.Set(string(middleware.ContextKeyAPIKey), key)
		c.Set(string(middleware.ContextKeyUser), middleware.AuthSubject{UserID: 77})
		c.Next()
	})
	router.Use(InboundEndpointMiddleware())
	router.POST("/v1/responses", h.Responses)
	router.POST("/v1/chat/completions", h.ChatCompletions)
	router.POST("/v1/messages", h.Messages)
	return router
}

func TestFlaggedPromptRejectsReplayAndSessionBeforeUpstream(t *testing.T) {
	// A serving blue/green candidate owns its request logs, not scheduled jobs.
	t.Setenv("SUB2API_DISABLE_BACKGROUND_JOBS", "true")
	t.Setenv("SUB2API_ENABLE_REQUEST_AUDIT", "true")
	for _, path := range []string{"/v1/responses", "/v1/chat/completions", "/v1/messages"} {
		t.Run(path, func(t *testing.T) {
			mr := miniredis.RunT(t)
			client := redis.NewClient(&redis.Options{Addr: mr.Addr()})
			t.Cleanup(func() { _ = client.Close() })
			var calls atomic.Int32
			upstream := &handlerMidStreamUpstream{fn: func(req *http.Request) (*http.Response, error) {
				calls.Add(1)
				return &http.Response{StatusCode: 400, Header: http.Header{"Content-Type": {"application/json"}}, Body: io.NopCloser(strings.NewReader(flaggedFixture)), Request: req}, nil
			}}
			logs := &contentModerationHandlerTestRepo{}
			router := newFlaggedPromptRouter(t, repository.NewGatewayCache(client), upstream, logs)
			call := func(session, text, trace string) *httptest.ResponseRecorder {
				body := `{"model":"gpt-5.4","stream":true,"max_tokens":128,"messages":[{"role":"user","content":"` + text + `"}],"metadata":{"trace":"` + trace + `"}}`
				if path == "/v1/responses" {
					body = `{"model":"gpt-5.4","stream":true,"input":[{"role":"user","content":"` + text + `"}],"metadata":{"trace":"` + trace + `"}}`
				}
				rec := httptest.NewRecorder()
				req := httptest.NewRequest("POST", path, strings.NewReader(body))
				req.Header.Set("Content-Type", "application/json")
				req.Header.Set("Session_id", session)
				req.Header.Set("X-Request-Id", trace)
				req.Header.Set("X-Client-Request-Id", "caller-"+trace)
				router.ServeHTTP(rec, req)
				return rec
			}
			first := call("conversation-one", "test input", "first")
			require.Equal(t, int32(1), calls.Load(), first.Body.String())
			require.Equal(t, 400, first.Code, first.Body.String())
			same := call("conversation-one", "changed input", "second")
			require.Equal(t, 403, same.Code, same.Body.String())
			require.Contains(t, same.Body.String(), "invalid_prompt_session_blocked")
			repeat := call("conversation-two", "test input", "third")
			require.Equal(t, 403, repeat.Code, repeat.Body.String())
			require.Contains(t, repeat.Body.String(), "invalid_prompt_hash_blocked")
			require.Equal(t, "second", same.Header().Get("X-Request-ID"))
			require.Equal(t, "third", repeat.Header().Get("X-Request-ID"))
			require.NotEmpty(t, same.Header().Get("X-Client-Request-ID"))
			require.NotEqual(t, same.Header().Get("X-Client-Request-ID"), repeat.Header().Get("X-Client-Request-ID"))
			require.Eventually(t, func() bool { return len(logs.logSnapshot()) >= 3 }, 3*time.Second, time.Millisecond*10)
			rows := logs.logSnapshot()
			require.Len(t, rows, 3)
			responses := map[string]*httptest.ResponseRecorder{"first": first, "second": same, "third": repeat}
			require.Equal(t, int64(3), OpsErrorLogQueueLength())
			for _, trace := range []string{"first", "second", "third"} {
				entry := (<-opsErrorLogQueue).entry
				require.Equal(t, trace, entry.RequestID)
				require.Equal(t, responses[trace].Header().Get("X-Client-Request-ID"), entry.ClientRequestID)
				require.Equal(t, "caller-"+trace, entry.RequestHeaders["x-client-request-id"])
				if trace != "first" {
					require.Nil(t, entry.AccountID)
					require.Nil(t, entry.UpstreamStatusCode)
				}
			}
			actions := map[string]string{"first": "invalid_prompt", "second": "invalid_prompt_session_blocked", "third": "invalid_prompt_hash_blocked"}
			for _, row := range rows {
				require.Contains(t, responses, row.RequestID)
				require.Equal(t, responses[row.RequestID].Header().Get("X-Client-Request-ID"), row.ClientRequestID)
				require.Equal(t, "caller-"+row.RequestID, row.DownstreamRequestID)
				require.Equal(t, actions[row.RequestID], row.Action)
				require.Equal(t, "risk_control_log_only", row.Mode)
				want := "test input"
				if row.RequestID == "second" {
					want = "changed input"
				}
				require.Equal(t, want, row.InputExcerpt)
				require.Zero(t, row.ViolationCount)
				delete(responses, row.RequestID)
			}
			require.Equal(t, int32(1), calls.Load())
			for _, key := range mr.Keys() {
				require.NotContains(t, key, "test input")
				require.NotContains(t, key, "conversation-one")
			}
			require.Equal(t, 400, call("conversation-two", "changed input", "fourth").Code)
			require.Equal(t, int32(2), calls.Load())
			mr.FastForward(61 * time.Second)
			require.Equal(t, 400, call("conversation-one", "test input", "fifth").Code)
			require.Equal(t, int32(3), calls.Load())
		})
	}
}

func TestFlaggedPromptAcrossSlotsAndSSE(t *testing.T) {
	mr := miniredis.RunT(t)
	var calls atomic.Int32
	upstream := &handlerMidStreamUpstream{fn: func(req *http.Request) (*http.Response, error) {
		n := calls.Add(1)
		body := "event: response.failed\ndata: " + `{"type":"response.failed","response":` + flaggedFixture + "}\n\n"
		if n == 1 {
			body = "event: error\ndata: " + `{"type":"error","error":{"type":"invalid_request_error","code":"invalid_prompt","message":"Missing JSON instruction"}}` + "\n\n"
		}
		return &http.Response{StatusCode: 200, Header: http.Header{"Content-Type": {"text/event-stream"}}, Body: io.NopCloser(strings.NewReader(body)), Request: req}, nil
	}}
	makeSlot := func() http.Handler {
		client := redis.NewClient(&redis.Options{Addr: mr.Addr()})
		t.Cleanup(func() { _ = client.Close() })
		return newFlaggedPromptRouter(t, repository.NewGatewayCache(client), upstream, nil)
	}
	blue, green := makeSlot(), makeSlot()
	call := func(slot http.Handler, transcript string) *httptest.ResponseRecorder {
		r := httptest.NewRequest(http.MethodPost, "/v1/responses", strings.NewReader(`{"model":"gpt-5.4","stream":true,"input":[`+transcript+`]}`))
		r.Header.Set("Content-Type", "application/json")
		w := httptest.NewRecorder()
		slot.ServeHTTP(w, r)
		return w
	}
	const history = `{"role":"user","content":"hello"},{"role":"assistant","content":"ok"},`
	const input = history + `{"role":"user","content":"test rejected turn"}`
	// Warm blue's negative cache. A validation error must not create a block.
	call(blue, input)
	call(green, input)
	require.Equal(t, int32(2), calls.Load())
	for _, body := range []string{input, input + `,{"role":"user","content":"continuation"}`} {
		w := call(blue, body)
		require.Equal(t, 403, w.Code, w.Body.String())
		require.Contains(t, w.Body.String(), "invalid_prompt_hash_blocked")
	}
	require.Equal(t, int32(2), calls.Load())
	mr.FastForward(45 * time.Second)
	const retries = 16
	statuses := make(chan int, retries)
	for i := 0; i < retries; i++ {
		slot := []http.Handler{blue, green}[i%2]
		go func() { statuses <- call(slot, input).Code }()
	}
	for i := 0; i < retries; i++ {
		require.Equal(t, http.StatusForbidden, <-statuses)
	}
	require.Equal(t, int32(2), calls.Load())
	call(blue, history+`{"role":"user","content":"unrelated request"}`)
	require.Equal(t, int32(3), calls.Load())
	// Neither concurrent retries nor another rejection renew this transcript.
	mr.FastForward(16 * time.Second)
	call(green, input)
	require.Equal(t, int32(4), calls.Load())
}

func TestFlaggedPromptAfterPartialStream(t *testing.T) {
	mr := miniredis.RunT(t)
	client := redis.NewClient(&redis.Options{Addr: mr.Addr()})
	t.Cleanup(func() { _ = client.Close() })
	var calls atomic.Int32
	pr, pw := io.Pipe()
	t.Cleanup(func() { _ = pr.Close(); _ = pw.Close() })
	upstream := &handlerMidStreamUpstream{fn: func(req *http.Request) (*http.Response, error) {
		if calls.Add(1) > 1 {
			return &http.Response{StatusCode: 400, Header: http.Header{"Content-Type": {"application/json"}}, Body: io.NopCloser(strings.NewReader(flaggedFixture)), Request: req}, nil
		}
		return &http.Response{StatusCode: 200, Header: http.Header{"Content-Type": {"text/event-stream"}}, Body: pr, Request: req}, nil
	}}
	logs := &contentModerationHandlerTestRepo{}
	router := newFlaggedPromptRouter(t, repository.NewGatewayCache(client), upstream, logs)
	fresh := func() *http.Request {
		body := `{"model":"gpt-5.4","stream":true,"input":"partial fixture token=abcd123456789 ` + strings.Repeat("q", 64<<10) + `"}`
		r := httptest.NewRequest(http.MethodPost, "/v1/responses", strings.NewReader(body))
		r.Header.Set("Content-Type", "application/json")
		r.Header.Set("X-Client-Request-ID", "stream-caller")
		return r
	}
	out := newHandlerSSEFlushRecorder()
	done := make(chan struct{})
	go func() {
		defer close(done)
		router.ServeHTTP(out, fresh())
	}()
	go func() {
		_, _ = io.WriteString(pw, "event: response.output_text.delta\ndata: "+`{"type":"response.output_text.delta","delta":"partial"}`+"\n\n")
	}()
	require.Eventually(t, func() bool { return strings.Contains(out.Snapshot(), "partial") }, 5*time.Second, 5*time.Millisecond)
	_, err := io.WriteString(pw, "event: response.failed\ndata: "+`{"type":"response.failed","response":`+flaggedFixture+"}\n\n")
	require.NoError(t, err)
	require.NoError(t, pw.Close())
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("stream did not terminate")
	}
	require.Contains(t, out.Snapshot(), "invalid_prompt")
	retry := httptest.NewRecorder()
	router.ServeHTTP(retry, fresh())
	require.Equal(t, http.StatusForbidden, retry.Code, retry.Body.String())
	require.Contains(t, retry.Body.String(), "invalid_prompt_hash_blocked")
	require.Eventually(t, func() bool { return len(logs.logSnapshot()) == 2 }, 3*time.Second, 10*time.Millisecond)
	for _, row := range logs.logSnapshot() {
		require.Contains(t, row.InputExcerpt, "partial fixture")
		require.NotContains(t, row.InputExcerpt, "abcd123456789")
	}
	require.Equal(t, int32(1), calls.Load())
	require.Equal(t, int64(2), OpsErrorLogQueueLength())
	for _, response := range []http.Header{out.Header(), retry.Header()} {
		entry := (<-opsErrorLogQueue).entry
		require.NotEmpty(t, entry.ClientRequestID)
		require.Equal(t, response.Get("X-Client-Request-ID"), entry.ClientRequestID)
		require.Equal(t, "stream-caller", entry.RequestHeaders["x-client-request-id"])
	}
}

func TestFlaggedPromptWSStopsNextTurn(t *testing.T) {
	for _, compat := range []bool{false, true} {
		name := "legacy"
		if compat {
			name = "policy"
		}
		t.Run(name, func(t *testing.T) { testFlaggedPromptWSStopsNextTurn(t, compat) })
	}
}

func testFlaggedPromptWSStopsNextTurn(t *testing.T, compat bool) {
	var calls atomic.Int32
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		conn, err := coderws.Accept(w, r, nil)
		if err != nil {
			return
		}
		defer conn.CloseNow()
		ctx, cancel := context.WithTimeout(r.Context(), 5*time.Second)
		defer cancel()
		if _, _, err := conn.Read(ctx); err != nil {
			return
		}
		calls.Add(1)
		event := `{"type":"response.failed","response":` + flaggedFixture + `}`
		if err := conn.Write(ctx, coderws.MessageText, []byte(event)); err != nil {
			return
		}
		if _, _, err := conn.Read(ctx); err == nil {
			calls.Add(1)
		}
	}))
	defer upstream.Close()
	harness := newOpenAIWSPassthroughHandlerHarnessWithPolicy(t, upstream.URL, compat)
	ctx, cancel := context.WithTimeout(context.Background(), 6*time.Second)
	defer cancel()
	require.NoError(t, harness.clientConn.Write(ctx, coderws.MessageText, []byte(`{"type":"response.create","model":"gpt-5.1","input":"hello"}`)))
	_, reply, err := harness.clientConn.Read(ctx)
	require.NoError(t, err)
	require.Contains(t, string(reply), "invalid_prompt")
	require.NoError(t, harness.clientConn.Write(ctx, coderws.MessageText, []byte(`{"type":"response.create","model":"gpt-5.1","input":"another turn"}`)))
	if compat {
		_, frame, readErr := harness.clientConn.Read(ctx)
		require.NoError(t, readErr)
		requirePolicyEvent(t, frame)
	}
	_, _, err = harness.clientConn.Read(ctx)
	require.Equal(t, coderws.StatusPolicyViolation, coderws.CloseStatus(err))
	select {
	case <-harness.handlerDone:
	case <-ctx.Done():
		t.Fatal(ctx.Err())
	}
	require.Equal(t, int32(1), calls.Load())
	require.Eventually(t, func() bool { return len(harness.moderationRepo.logSnapshot()) >= 2 }, 3*time.Second, 10*time.Millisecond)
	rows := harness.moderationRepo.logSnapshot()
	require.Len(t, rows, 2)
	require.ElementsMatch(t, []string{"invalid_prompt", "invalid_prompt_session_blocked"}, []string{rows[0].Action, rows[1].Action})
	require.NotEmpty(t, rows[0].ClientRequestID)
	require.Equal(t, rows[0].ClientRequestID, rows[1].ClientRequestID)
	require.NotEqual(t, rows[0].RequestID, rows[1].RequestID)
	for _, row := range rows {
		require.Equal(t, "risk_control_log_only", row.Mode)
		require.Zero(t, row.ViolationCount)
	}
}
