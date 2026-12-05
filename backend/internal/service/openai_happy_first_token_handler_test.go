package service

import (
	"io"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/config"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
)

// TestHandleStreamingResponse_PreludeSurvivesUpstreamMetadata 是线上事故的
// 端到端回归：上游 200 之后先发 codex.rate_limits，再到真实正文。修复前该
// 元数据帧会被当成真实输出，挂起的前置通知被作废，usage_logs 的
// happy_first_token_ms 对全部历史记录都是空；修复后前置通知照常在截止时刻
// 写出，且排在真实正文之前。
func TestHandleStreamingResponse_PreludeSurvivesUpstreamMetadata(t *testing.T) {
	gin.SetMode(gin.TestMode)
	rec := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(rec)
	c.Request = httptest.NewRequest(http.MethodPost, "/v1/responses", nil)

	settings := &SettingService{settingRepo: &anthropicThinkingRewriteRepo{}}
	settings.happyFirstTokenCache.Store(&cachedHappyFirstTokenSettings{
		settings:  HappyFirstTokenSettings{Enabled: true, MinDelayMS: 200, MaxDelayMS: 200},
		expiresAt: time.Now().Add(time.Minute),
	})
	svc := &OpenAIGatewayService{
		cfg:            &config.Config{Gateway: config.GatewayConfig{OpenAIFirstOutputTimeoutSeconds: 5}},
		toolCorrector:  NewCodexToolCorrector(),
		settingService: settings,
	}
	stopKeepalive := StartOpenAIStreamSSEKeepalive(c, time.Hour)
	defer stopKeepalive()

	account := &Account{ID: 1, Platform: PlatformOpenAI, Type: AccountTypeAPIKey}
	reader, writer := io.Pipe()
	resp := &http.Response{StatusCode: http.StatusOK, Header: make(http.Header), Body: reader}
	go func() {
		defer writer.Close()
		// 上游一连上就发的连接元数据（线上约 236ms）。
		time.Sleep(20 * time.Millisecond)
		_, _ = writer.Write([]byte("event: codex.rate_limits\ndata: {\"type\":\"codex.rate_limits\"}\n\n"))
		// 真实正文晚于前置通知的截止时刻。
		time.Sleep(350 * time.Millisecond)
		_, _ = writer.Write([]byte("event: response.created\ndata: {\"type\":\"response.created\",\"response\":{\"id\":\"resp_1\"}}\n\n"))
		_, _ = writer.Write([]byte("event: response.output_text.delta\ndata: {\"type\":\"response.output_text.delta\",\"delta\":\"hi\"}\n\n"))
		_, _ = writer.Write([]byte("event: response.completed\ndata: {\"type\":\"response.completed\",\"response\":{\"id\":\"resp_1\",\"status\":\"completed\",\"usage\":{\"input_tokens\":1,\"output_tokens\":1}}}\n\n"))
	}()

	start := time.Now()
	_, err := svc.handleStreamingResponse(c.Request.Context(), resp, c, account, start, "gpt-x", "gpt-x")
	require.NoError(t, err)

	ms := openAIHappyFirstTokenMsFromContext(c)
	require.NotNil(t, ms, "前置通知未写出，快乐首字为空；body=%q", rec.Body.String())
	require.GreaterOrEqual(t, *ms, 0)

	body := rec.Body.String()
	prelude := indexOfString(body, preludeFrameMarker)
	require.NotEqual(t, -1, prelude)
	require.Less(t, prelude, indexOfString(body, "response.created"), "前置通知必须排在真实正文之前")
	require.Equal(t, 1, countOccurrences(body, preludeFrameMarker))
}

// TestHandleStreamingResponse_RealOutputStillSuppressesPrelude 保证真实正文
// 先于截止时刻到达时，前置通知不会插进事件流中段。
func TestHandleStreamingResponse_RealOutputStillSuppressesPrelude(t *testing.T) {
	gin.SetMode(gin.TestMode)
	rec := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(rec)
	c.Request = httptest.NewRequest(http.MethodPost, "/v1/responses", nil)

	settings := &SettingService{settingRepo: &anthropicThinkingRewriteRepo{}}
	settings.happyFirstTokenCache.Store(&cachedHappyFirstTokenSettings{
		settings:  HappyFirstTokenSettings{Enabled: true, MinDelayMS: 500, MaxDelayMS: 500},
		expiresAt: time.Now().Add(time.Minute),
	})
	svc := &OpenAIGatewayService{
		cfg:            &config.Config{Gateway: config.GatewayConfig{OpenAIFirstOutputTimeoutSeconds: 5}},
		toolCorrector:  NewCodexToolCorrector(),
		settingService: settings,
	}
	stopKeepalive := StartOpenAIStreamSSEKeepalive(c, time.Hour)
	defer stopKeepalive()

	account := &Account{ID: 1, Platform: PlatformOpenAI, Type: AccountTypeAPIKey}
	reader, writer := io.Pipe()
	resp := &http.Response{StatusCode: http.StatusOK, Header: make(http.Header), Body: reader}
	go func() {
		defer writer.Close()
		time.Sleep(20 * time.Millisecond)
		_, _ = writer.Write([]byte("event: response.created\ndata: {\"type\":\"response.created\",\"response\":{\"id\":\"resp_1\"}}\n\n"))
		_, _ = writer.Write([]byte("event: response.output_text.delta\ndata: {\"type\":\"response.output_text.delta\",\"delta\":\"hi\"}\n\n"))
		_, _ = writer.Write([]byte("event: response.completed\ndata: {\"type\":\"response.completed\",\"response\":{\"id\":\"resp_1\",\"status\":\"completed\",\"usage\":{\"input_tokens\":1,\"output_tokens\":1}}}\n\n"))
	}()

	_, err := svc.handleStreamingResponse(c.Request.Context(), resp, c, account, time.Now(), "gpt-x", "gpt-x")
	require.NoError(t, err)
	require.Nil(t, openAIHappyFirstTokenMsFromContext(c))
	require.NotContains(t, rec.Body.String(), preludeFrameMarker)
}
