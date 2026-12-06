package service

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"

	"github.com/Wei-Shaw/sub2api/internal/config"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
)

func TestRequestErrorContractForward(t *testing.T) {
	for _, stream := range []bool{false, true} {
		for _, passthrough := range []bool{false, true} {
			t.Run(fmt.Sprintf("stream=%v/passthrough=%v", stream, passthrough), func(t *testing.T) {
				payload := requestErrorFixture(t, "response.failed", map[string]any{"message": "Error while downloading file. Upstream status code: 404."})
				runRequestContractForward(t, stream, passthrough, 200, "text/event-stream", "event: response.failed\ndata: "+string(payload)+"\n\n")
			})
		}
	}
}

func runRequestContractForward(t *testing.T, stream, passthrough bool, status int, contentType, wire string) {
	t.Helper()
	rec := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(rec)
	c.Request = httptest.NewRequest("POST", "/v1/responses", nil)
	cfg := &config.Config{}
	upstream := &httpUpstreamRecorder{resp: &http.Response{StatusCode: status, Header: http.Header{"Content-Type": []string{contentType}}, Body: io.NopCloser(strings.NewReader(wire))}}
	svc := &OpenAIGatewayService{cfg: cfg, httpUpstream: upstream, toolCorrector: NewCodexToolCorrector()}
	a := &Account{ID: 1, Platform: PlatformOpenAI, Type: AccountTypeAPIKey, Credentials: map[string]any{"api_key": "test-key", "base_url": "https://king.example.test", "pool_mode": true}, Extra: map[string]any{"openai_responses_mode": "force_responses", "openai_passthrough": passthrough}}
	result, err := svc.Forward(context.Background(), c, a, []byte(fmt.Sprintf(`{"model":"gpt-5.1","input":"hello","stream":%v}`, stream)))
	require.Error(t, err)
	require.True(t, isOpenAIRequestFailure(err), "err=%v", err)
	require.Len(t, upstream.requests, 1, "a deterministic request error must make only one attempt")
	var failover *UpstreamFailoverError
	if errors.As(err, &failover) {
		require.False(t, failover.ShouldRetryNextAccount())
		require.False(t, failover.RetryableOnSameAccount)
	}
	require.Contains(t, rec.Body.String(), "invalid_request_error")
	require.NotNil(t, result)
	require.Equal(t, 17, result.Usage.InputTokens)
	require.Equal(t, 3, result.Usage.OutputTokens)
	if !stream {
		require.Equal(t, 400, rec.Code)
	} else {
		require.Contains(t, []int{200, 400}, rec.Code)
	}
	if strings.HasPrefix(rec.Header().Get("Content-Type"), "text/event-stream") {
		require.Equal(t, 1, strings.Count(rec.Body.String(), `"type":"response.failed"`))
	}
	_, _, health := classifyOpenAIAPIKeyHealthFailure(err)
	require.False(t, health)
}

func TestRequestErrorContractRealKingWire(t *testing.T) {
	path := os.Getenv("KING_REQUEST_ERROR_WIRE_EXPORT")
	if path == "" {
		t.Skip("paired release acceptance: provide wire exported by King's local SmartWS test")
	}
	body, err := os.ReadFile(path)
	require.NoError(t, err)
	var cases []struct {
		Status      int    `json:"status"`
		ContentType string `json:"content_type"`
		Body        string `json:"body"`
	}
	require.NoError(t, json.Unmarshal(body, &cases))
	require.Len(t, cases, 16)
	for i, tc := range cases {
		for _, stream := range []bool{false, true} {
			for _, passthrough := range []bool{false, true} {
				t.Run(fmt.Sprintf("wire=%d/stream=%v/passthrough=%v", i, stream, passthrough), func(t *testing.T) {
					runRequestContractForward(t, stream, passthrough, tc.Status, tc.ContentType, tc.Body)
				})
			}
		}
	}
}
