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

	"github.com/Wei-Shaw/sub2api/internal/repository"
	"github.com/Wei-Shaw/sub2api/internal/securityaudit"
	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/alicebob/miniredis/v2"
	"github.com/gin-gonic/gin"
	"github.com/redis/go-redis/v9"
	"github.com/stretchr/testify/require"
	"github.com/tidwall/gjson"
)

const policyConfigFixture = `{"enabled":true,"mode":"pre_block","all_groups":true,"sample_rate":100,"keyword_blocking_mode":"keyword_only","blocked_keywords":["fixture-word"],"policy_response_200":true,"block_message":"policy fixture","block_status":451}`

func requirePolicyEvent(t *testing.T, frame []byte) {
	t.Helper()
	require.True(t, gjson.ValidBytes(frame), string(frame))
	e := gjson.ParseBytes(frame)
	require.Equal(t, "response.failed", e.Get("type").String())
	require.True(t, e.Get("sequence_number").Exists())
	require.Equal(t, "failed", e.Get("response.status").String())
	require.Equal(t, "cyber_policy", e.Get("response.error.code").String())
	require.Equal(t, "invalid_request", e.Get("response.error.type").String())
	require.Equal(t, "gateway", e.Get("response.error.source").String())
	require.Equal(t, "policy fixture", e.Get("response.error.message").String())
	require.True(t, strings.HasPrefix(e.Get("response.id").String(), "resp_"))
	require.Positive(t, e.Get("response.created_at").Int())
	require.Equal(t, "[]", e.Get("response.output").Raw)
}

func TestLocalPolicyResponseEndpoints(t *testing.T) {
	for _, path := range []string{EndpointResponses, EndpointChatCompletions, EndpointMessages} {
		t.Run(path, func(t *testing.T) {
			client := redis.NewClient(&redis.Options{Addr: miniredis.RunT(t).Addr()})
			t.Cleanup(func() { _ = client.Close() })
			var calls atomic.Int32
			upstream := &handlerMidStreamUpstream{fn: func(req *http.Request) (*http.Response, error) {
				calls.Add(1)
				return &http.Response{StatusCode: 400, Header: http.Header{"Content-Type": {"application/json"}}, Body: io.NopCloser(strings.NewReader(flaggedFixture)), Request: req}, nil
			}}
			router := flaggedPromptRouterWithConfig(t, repository.NewGatewayCache(client), upstream, &contentModerationHandlerTestRepo{}, policyConfigFixture)
			call := func(session, input, stream string) *httptest.ResponseRecorder {
				field := `"messages":[{"role":"user","content":"` + input + `"}]`
				if path == EndpointResponses {
					field = `"input":"` + input + `"`
				}
				req := httptest.NewRequest(http.MethodPost, path, strings.NewReader(`{"model":"gpt-5.4","max_tokens":128,"stream":`+stream+`,`+field+`}`))
				req.Header.Set("Content-Type", "application/json")
				req.Header.Set("Session_id", session)
				rec := httptest.NewRecorder()
				router.ServeHTTP(rec, req)
				return rec
			}
			first := call("one", "refused input", "false")
			require.Equal(t, 400, first.Code, first.Body.String())
			// The fixture reads directly from the channel with no queue workers.
			require.Len(t, opsErrorLogQueue, 1)
			<-opsErrorLogQueue
			for _, tt := range []struct{ session, input, reason string }{
				{"two", "refused input", service.FlaggedPromptHashBlocked},
				{"one", "different", service.FlaggedPromptSessionBlocked},
				{"three", "fixture-word", service.ContentModerationActionKeywordBlock},
			} {
				for _, stream := range []string{"true", "false"} {
					w := call(tt.session, tt.input, stream)
					require.Equal(t, 200, w.Code, w.Body.String())
					require.Equal(t, "cyber_policy", w.Header().Get("X-Security-Policy"))
					body := w.Body.String()
					require.NotContains(t, body, tt.input)
					if stream == "true" {
						require.Contains(t, w.Header().Get("Content-Type"), "text/event-stream")
						require.Equal(t, 1, strings.Count(body, "data: "))
						_, body, _ = strings.Cut(body, "data: ")
						body = strings.TrimSpace(body)
					} else {
						require.Contains(t, w.Header().Get("Content-Type"), "application/json")
					}
					if path == EndpointResponses && stream == "true" {
						requirePolicyEvent(t, []byte(body))
					} else {
						require.Equal(t, "cyber_policy", gjson.Get(body, "error.code").String())
						if path == EndpointResponses {
							require.Equal(t, "failed", gjson.Get(body, "status").String())
						}
					}
					require.Len(t, opsErrorLogQueue, 1)
					entry := (<-opsErrorLogQueue).entry
					require.Equal(t, "gateway_local", entry.ErrorSource)
					require.Equal(t, "cyber_policy", entry.ErrorType)
					require.Equal(t, 200, entry.StatusCode)
					require.Contains(t, entry.ErrorMessage, tt.reason)
					require.Equal(t, w.Header().Get("X-Client-Request-ID"), entry.ClientRequestID)
					require.JSONEq(t, body, entry.ErrorBody)
					require.Nil(t, entry.AccountID)
					require.Nil(t, entry.UpstreamStatusCode)
				}
			}
			require.Equal(t, int32(1), calls.Load())
		})
	}
}

func TestLocalPolicyPriorTurn(t *testing.T) {
	setupOpsErrorLogTestQueue(t, 4)
	ops := service.NewOpsService(nil, nil, nil, nil, nil, nil, nil, nil, nil, nil, nil)
	settings := &contentModerationHandlerSettingRepo{values: map[string]string{
		service.SettingKeyRiskControlEnabled: "true", service.SettingKeyContentModerationConfig: policyConfigFixture,
	}}
	svc := service.NewContentModerationService(settings, nil, nil, nil, nil, nil, nil, nil)
	t.Cleanup(svc.Stop)
	r := gin.New()
	r.Use(OpsErrorLoggerMiddleware(ops))
	r.GET(EndpointResponses, func(c *gin.Context) {
		service.SetOpenAIClientTransport(c, service.OpenAIClientTransportWS)
		service.BeginOpsStreamTurn(c, 1)
		service.MarkOpsStreamFailure(c, "rate_limit_error", "rate_limit_exceeded", "turn one failed", http.StatusTooManyRequests)
		service.BeginOpsStreamTurn(c, 2)
		service.MarkOpsStreamErrorValue(c, service.OpsStreamError{ErrType: "permission_error", Code: service.FlaggedPromptSessionBlocked, RequestScoped: true, IntendedStatus: 403})
		_, ok := localPolicyPayload(c, svc, service.FlaggedPromptSessionBlocked, true)
		require.True(t, ok)
		c.Status(http.StatusSwitchingProtocols)
	})
	r.ServeHTTP(httptest.NewRecorder(), httptest.NewRequest(http.MethodGet, EndpointResponses, nil))
	require.Len(t, opsErrorLogQueue, 2)
	require.Equal(t, http.StatusTooManyRequests, (<-opsErrorLogQueue).entry.StatusCode)
	last := (<-opsErrorLogQueue).entry
	require.Equal(t, "gateway_local", last.ErrorSource)
	require.Nil(t, last.AccountID)
	requirePolicyEvent(t, []byte(last.ErrorBody))
}

func TestLocalPolicyDecisionBoundary(t *testing.T) {
	settings := &contentModerationHandlerSettingRepo{values: map[string]string{service.SettingKeyRiskControlEnabled: "true", service.SettingKeyContentModerationConfig: policyConfigFixture}}
	svc := service.NewContentModerationService(settings, nil, nil, nil, nil, nil, nil, nil)
	t.Cleanup(svc.Stop)
	h := &GatewayHandler{contentModerationService: svc}
	for _, d := range []*securityaudit.Decision{promptGuardDecision(securityaudit.DecisionInvalid), promptGuardDecision(securityaudit.DecisionUnavailable), {Kind: securityaudit.DecisionBlock, ErrorCode: "security_penalty_group_restricted", HTTPStatus: 403}} {
		w := httptest.NewRecorder()
		c, _ := gin.CreateTestContext(w)
		c.Request = httptest.NewRequest(http.MethodPost, EndpointResponses, nil)
		h.responsesSecurityAuditError(c, d)
		require.Equal(t, d.HTTPStatus, w.Code)
		require.Equal(t, d.ErrorCode, gjson.Get(w.Body.String(), "error.code").String())
	}
	for _, path := range []string{EndpointResponsesInputTokens, EndpointEmbeddings, EndpointImagesGenerations, EndpointGeminiModels} {
		w := httptest.NewRecorder()
		c, _ := gin.CreateTestContext(w)
		c.Request = httptest.NewRequest(http.MethodPost, path, nil)
		h.openAISecurityAuditError(c, promptGuardDecision(securityaudit.DecisionBlock))
		require.Equal(t, 403, w.Code)
	}
	w := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(w)
	c.Request = httptest.NewRequest(http.MethodPost, EndpointResponsesCompact, nil)
	service.MarkOpenAICompactClientStream(c)
	h.responsesSecurityAuditError(c, promptGuardDecision(securityaudit.DecisionBlock))
	require.Equal(t, 200, w.Code)
	_, data, _ := strings.Cut(w.Body.String(), "data: ")
	requirePolicyEvent(t, []byte(data))
	require.Nil(t, service.GetOpsCyberPolicy(c))
	off := false
	_, err := svc.UpdateConfig(context.Background(), service.UpdateContentModerationConfigInput{PolicyResponse200: &off})
	require.NoError(t, err)
	w = httptest.NewRecorder()
	c, _ = gin.CreateTestContext(w)
	c.Request = httptest.NewRequest(http.MethodPost, EndpointResponses, nil)
	h.responsesSecurityAuditError(c, promptGuardDecision(securityaudit.DecisionBlock))
	require.Equal(t, 403, w.Code)
}
