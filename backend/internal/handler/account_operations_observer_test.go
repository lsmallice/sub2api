package handler

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/service"

	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
)

func TestAccountOperationsSSETerminalClassification(t *testing.T) {
	for _, tc := range []struct {
		frame, class string
		terminal     bool
	}{
		{`data: {"type":"response.failed","response":{"error":{"code":"invalid_api_key"}}}` + "\n\n", "account_auth", false},
		{`data: {"error":{"type":"rate_limit_error"}}` + "\n\n", "account_rate_limit", false},
		{`data: {"error":{"code":"context_length_exceeded"}}` + "\n\n", "request_content", false},
		{`data: {"type":"response.incomplete","response":{"incomplete_details":{"reason":"max_output_tokens"}}}` + "\n\n", "request_content", false},
		{`data: {"type":"response.completed","response":{"status":"incomplete","incomplete_details":{"reason":"max_output_tokens"}}}` + "\n\n", "request_content", false},
		{`data: {"type":"response.cancelled","response":{"status":"cancelled"}}` + "\n\n", "canceled", false},
		{`data: {"choices":[{"finish_reason":"length"}]}` + "\n\n", "request_content", true},
		{`data: {"candidates":[{"finishReason":"MAX_TOKENS"}]}` + "\n\n", "request_content", true},
		{"data: [DONE]\n\n", "", false},
		{`data: {"type":"response.completed","response":{"status":"completed"}}` + "\n\n", "", true},
	} {
		w := httptest.NewRecorder()
		c, _ := gin.CreateTestContext(w)
		observer := &automationObserverWriter{ResponseWriter: c.Writer}
		observer.observe([]byte(tc.frame))
		require.Equal(t, tc.class, observer.healthErrorClass)
		require.Equal(t, tc.terminal, observer.terminal)
	}
}

func TestAccountOperationsHTTPAndSSECustomMetadata(t *testing.T) {
	rule := service.AccountHealthRule{ErrorCodes: []string{"resource_unavailable"}, HTTPStatuses: []int{503}}
	for _, raw := range []string{
		`{"error":{"code":"RESOURCE_UNAVAILABLE","status":503,"message":"must not persist this token or message"}}`,
		`{"type":"response.failed","response":{"error":{"code":"resource_unavailable","status":503,"message":"private prompt"}}}`,
	} {
		class, code, status := automationBodyHealthMetadata([]byte(raw))
		require.Equal(t, "resource_unavailable", code)
		require.Equal(t, 503, status)
		require.True(t, service.AccountHealthRuleMatches(rule, service.AccountOperationsOutcome{Terminal: true, ErrorClass: class, ErrorCode: code, StatusCode: status}))
		c, _ := gin.CreateTestContext(httptest.NewRecorder())
		w := &automationObserverWriter{ResponseWriter: c.Writer}
		w.observe([]byte("data: " + raw + "\n\n"))
		require.Equal(t, class, w.healthErrorClass)
		require.Equal(t, code, w.healthErrorCode)
		require.Equal(t, status, w.healthStatus)
	}
	class, code, status := automationHealthErrorMetadata(json.RawMessage(`{"code":"context_length_exceeded","status":503}`))
	require.False(t, service.AccountHealthRuleMatches(rule, service.AccountOperationsOutcome{Terminal: true, ErrorClass: class, ErrorCode: code, StatusCode: status}))
	_, code, _ = automationHealthErrorMetadata(json.RawMessage(`{"code":"Bearer secret value","message":"private"}`))
	require.Empty(t, code)
	class, code, status = automationHealthErrorMetadata(json.RawMessage(`{"code":429,"status":"RESOURCE_EXHAUSTED","message":"private"}`))
	require.Equal(t, "account_rate_limit", class)
	require.Equal(t, "resource_exhausted", code)
	require.Equal(t, 429, status)
	for _, raw := range []string{
		`{"object":"response","status":"incomplete","incomplete_details":{"reason":"max_output_tokens"}}`,
		`{"choices":[{"finish_reason":"length"}]}`,
		`{"candidates":[{"finishReason":"MAX_TOKENS"}]}`,
	} {
		class, _, _ = automationBodyHealthMetadata([]byte(raw))
		require.Equal(t, "request_content", class)
	}
}

type operationsObserverRepository struct {
	service.AccountOperationsRepository
	seen chan service.AccountOperationsOutcome
}

func (*operationsObserverRepository) GetConfig(context.Context) (service.AccountOperationsConfig, error) {
	c := service.DefaultAccountOperationsConfig()
	c.ObservationEnabled = true
	return c, nil
}
func (*operationsObserverRepository) SaveConfig(_ context.Context, c service.AccountOperationsConfig) (service.AccountOperationsConfig, error) {
	return c, nil
}
func (r *operationsObserverRepository) RecordOutcome(_ context.Context, e service.AccountOperationsOutcome) error {
	r.seen <- e
	return nil
}
func (*operationsObserverRepository) MarkDegraded(context.Context) error { return nil }
func (*operationsObserverRepository) Reconcile(context.Context) error    { return nil }

func TestAccountOperationsObservesGeminiGenerationRoutes(t *testing.T) {
	r := &operationsObserverRepository{seen: make(chan service.AccountOperationsOutcome, 4)}
	s := service.NewAccountOperationsService(r, nil, nil, nil)
	cfg := service.DefaultAccountOperationsConfig()
	cfg.ObservationEnabled = true
	_, err := s.SaveConfig(context.Background(), cfg)
	require.NoError(t, err)
	s.Start()
	defer s.Stop()
	for _, stream := range []bool{false, true} {
		router := gin.New()
		router.Use(AccountOperationsObserver(s))
		path := "/v1beta/models/gemini-test:generateContent"
		if stream {
			path = "/v1beta/models/gemini-test:streamGenerateContent"
		}
		router.POST(path, func(c *gin.Context) {
			c.Set(opsAccountIDKey, int64(7))
			if stream {
				c.Header("Content-Type", "text/event-stream")
				c.String(200, "data: {\"candidates\":[{\"finishReason\":\"STOP\"}]}\n\n")
			} else {
				c.Data(200, "application/json", []byte(`{"candidates":[{"finishReason":"STOP"}]}`))
			}
		})
		router.ServeHTTP(httptest.NewRecorder(), httptest.NewRequest(http.MethodPost, path, nil))
		select {
		case e := <-r.seen:
			require.True(t, e.Success)
			require.True(t, e.Terminal)
			require.Equal(t, "gemini_generate_content", e.Protocol)
		case <-time.After(time.Second):
			t.Fatal("missing Gemini terminal observation")
		}
	}
}

func TestAccountOperationsNativeDiagnosticDoesNotHideLaterHTTPFailure(t *testing.T) {
	r := &operationsObserverRepository{seen: make(chan service.AccountOperationsOutcome, 4)}
	s := service.NewAccountOperationsService(r, nil, nil, nil)
	cfg := service.DefaultAccountOperationsConfig()
	cfg.ObservationEnabled = true
	_, err := s.SaveConfig(context.Background(), cfg)
	require.NoError(t, err)
	s.Start()
	defer s.Stop()
	router := gin.New()
	router.Use(AccountOperationsObserver(s))
	router.POST("/v1/responses", func(c *gin.Context) {
		c.Set(opsAccountIDKey, int64(7))
		c.Set(service.OpsUpstreamErrorsKey, []*service.OpsUpstreamErrorEvent{
			{AccountID: 7, AccountOperationsAttemptID: "native-already-observed", UpstreamStatusCode: 429, AtUnixMs: 1},
			{AccountID: 7, UpstreamStatusCode: 503, AtUnixMs: 2},
		})
		c.JSON(503, gin.H{"error": "unavailable"})
	})
	router.ServeHTTP(httptest.NewRecorder(), httptest.NewRequest(http.MethodPost, "/v1/responses", nil))
	select {
	case e := <-r.seen:
		require.Equal(t, 503, e.StatusCode)
		require.Equal(t, "account_upstream", e.ErrorClass)
	case <-time.After(time.Second):
		t.Fatal("missing later HTTP attempt")
	}
	s.Stop()
	require.Empty(t, r.seen, "native diagnostic and final HTTP writer must not duplicate attempts")
}

func TestAccountOperationsHTTPKeepsRequestStartEpoch(t *testing.T) {
	r := &operationsObserverRepository{seen: make(chan service.AccountOperationsOutcome, 4)}
	s := service.NewAccountOperationsService(r, nil, nil, nil)
	s.Start()
	defer s.Stop()
	cfg := service.DefaultAccountOperationsConfig()
	cfg.ObservationEnabled = true
	require.Eventually(t, s.ObservationEnabled, time.Second, time.Millisecond)
	_, err := s.SaveConfig(context.Background(), cfg)
	require.NoError(t, err)
	router := gin.New()
	router.Use(AccountOperationsObserver(s))
	router.POST("/v1/responses", func(c *gin.Context) {
		cfg.EvidenceEpoch = 1
		_, saveErr := s.SaveConfig(context.Background(), cfg)
		require.NoError(t, saveErr)
		_, activeEpoch := s.BeginObservation(context.Background())
		require.EqualValues(t, 1, activeEpoch)
		c.Set(opsAccountIDKey, int64(7))
		c.JSON(200, gin.H{"object": "response", "status": "completed", "output": []any{gin.H{"type": "message"}}})
	})
	router.ServeHTTP(httptest.NewRecorder(), httptest.NewRequest(http.MethodPost, "/v1/responses", nil))
	select {
	case e := <-r.seen:
		require.True(t, e.Success)
		require.NotNil(t, e.EvidenceEpoch)
		require.EqualValues(t, 0, *e.EvidenceEpoch)
	case <-time.After(time.Second):
		t.Fatal("missing terminal observation")
	}
}
