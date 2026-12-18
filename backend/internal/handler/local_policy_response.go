package handler

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"strings"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/pkg/ctxkey"
	"github.com/Wei-Shaw/sub2api/internal/pkg/ip"
	"github.com/Wei-Shaw/sub2api/internal/securityaudit"
	"github.com/Wei-Shaw/sub2api/internal/service"
	coderws "github.com/coder/websocket"
	"github.com/gin-gonic/gin"
)

const localPolicyResponseKey = "gateway.local_policy_response"

// Use a positive list: permission failures, scanner outages and malformed
// upstream responses must keep their own status and retry semantics.
func localPolicyReason(d *securityaudit.Decision) string {
	if d == nil || d.Kind != securityaudit.DecisionBlock || d.AllowNextStage {
		return ""
	}
	if d.Legacy != nil && d.Legacy.Blocked {
		switch d.Legacy.Action {
		case service.ContentModerationActionKeywordBlock, service.ContentModerationActionHashBlock:
			return d.Legacy.Action
		}
		return "content_policy_violation"
	}
	switch d.ErrorCode {
	case securityaudit.ErrorCodeBlocked, service.FlaggedPromptHashBlocked, service.FlaggedPromptSessionBlocked, "content_policy_violation":
		return d.ErrorCode
	}
	return ""
}

type localPolicyResponse struct {
	Reason  string
	Message string
	Payload string
	Stream  bool
	Turn    int
}

// Never mark a synthetic refusal as an upstream cyber_policy hit: that
// marker owns provider usage, session writes and violation side effects.
func localPolicyPayload(c *gin.Context, svc *service.ContentModerationService, reason string, ws bool) (localPolicyResponse, bool) {
	if reason == "" || svc == nil || c == nil || c.Request == nil {
		return localPolicyResponse{}, false
	}
	endpoint := GetInboundEndpoint(c)
	switch endpoint {
	case EndpointResponses, EndpointResponsesCompact, EndpointChatCompletions, EndpointMessages:
	default:
		return localPolicyResponse{}, false
	}
	message, enabled := svc.LocalPolicyResponse(c.Request.Context())
	if !enabled {
		return localPolicyResponse{}, false
	}
	stream := ws || c.GetBool(opsStreamKey) || service.OpenAICompactClientWantsStream(c)
	if !ws && service.StopOpenAICompactSSEKeepaliveCommitted(c) {
		stream = true
	}
	failure := responsesFailedError{Code: "cyber_policy", Type: "invalid_request", Message: message, Source: "gateway"}
	var result any
	switch endpoint {
	case EndpointResponses, EndpointResponsesCompact:
		body := newResponsesFailure(c, failure)
		if stream {
			result = responsesFailedEvent{Type: "response.failed", Response: body}
		} else {
			result = body
		}
	case EndpointMessages:
		failure.Type = "permission_error"
		result = gin.H{"type": "error", "error": failure}
	case EndpointChatCompletions:
		failure.Type = "invalid_request_error"
		result = gin.H{"error": failure}
	}
	payload, err := json.Marshal(result)
	if err != nil {
		return localPolicyResponse{}, false
	}
	block := localPolicyResponse{Reason: reason, Message: message, Payload: string(payload), Stream: stream}
	if ws {
		block.Turn = c.GetInt(service.OpsStreamTurnKey)
	}
	c.Set(localPolicyResponseKey, block)
	service.MarkOpsClientBusinessLimited(c, service.OpsClientBusinessLimitedReasonLocalPolicyDenied)
	service.MarkOpsRequestScopedError(c, "permission_error")
	service.SetOpsLocalErrorType(c, "permission_error", reason)
	return block, true
}

func writeLocalPolicyHTTP(c *gin.Context, svc *service.ContentModerationService, reason string) bool {
	block, ok := localPolicyPayload(c, svc, reason, false)
	if !ok {
		return false
	}
	if !c.Writer.Written() {
		c.Header("X-Security-Policy", "cyber_policy")
		c.Header("Cache-Control", "no-store")
		c.Writer.Header().Del("Content-Length")
		if block.Stream {
			c.Header("Content-Type", "text/event-stream")
			c.Header("X-Accel-Buffering", "no")
		}
	}
	if !block.Stream {
		c.Data(http.StatusOK, "application/json; charset=utf-8", []byte(block.Payload))
		return true
	}
	c.Status(http.StatusOK)
	var frame string
	switch GetInboundEndpoint(c) {
	case EndpointChatCompletions:
		frame = "data: %s\n\n"
	case EndpointMessages:
		frame = "event: error\ndata: %s\n\n"
	default:
		frame = "event: response.failed\ndata: %s\n\n"
	}
	if _, err := fmt.Fprintf(c.Writer, frame, block.Payload); err != nil {
		_ = c.Error(err)
	} else {
		c.Writer.Flush()
	}
	return true
}

func (h *OpenAIGatewayHandler) writeLocalPolicyWS(c *gin.Context, conn service.GatewayClientWebSocket, reason string) bool {
	if conn == nil {
		return false
	}
	block, ok := localPolicyPayload(c, h.contentModerationService, reason, true)
	if !ok {
		return false
	}
	ctx, cancel := context.WithTimeout(c.Request.Context(), 2*time.Second)
	defer cancel()
	_ = service.WriteCapturedWSClient(ctx, conn, coderws.MessageText, []byte(block.Payload))
	return true
}

// Capture the actual envelope once, even when HTTP 200 bypasses ordinary
// error capture. The reason is local; there is no upstream account or usage.
func logLocalPolicyResponse(c *gin.Context, ops *service.OpsService, block localPolicyResponse) {
	// The final local denial replaces only its own turn's error. Earlier WS
	// failures were buffered until disconnect and still need to be recorded.
	if block.Turn > 0 {
		for _, prior := range service.GetOpsStreamErrors(c) {
			if prior.Turn < block.Turn {
				logOpsStreamErrorValue(c, ops, c.Writer.Status(), prior)
			}
		}
	}
	key := getOpsAPIKey(c)
	clientID, _ := c.Request.Context().Value(ctxkey.ClientRequestID).(string)
	meta := cyberPolicyOpsErrorMeta{
		RequestID:       contentModerationRequestID(c.Request.Context()),
		ClientRequestID: clientID,
		ClientIP:        strings.TrimSpace(ip.GetClientIP(c)),
		Model:           requestModel(c), Stream: block.Stream, InboundEndpoint: GetInboundEndpoint(c),
		RequestPath: c.Request.URL.Path, UserAgent: c.GetHeader("User-Agent"), CreatedAt: time.Now(),
		Platform: resolveOpsPlatform(c.Request.Context(), key, guessPlatformFromPath(c.Request.URL.Path)),
	}
	if key != nil {
		meta.UserID, meta.APIKeyID, meta.GroupID, meta.APIKeyPrefix = key.UserID, key.ID, key.GroupID, apiKeyDisplayPrefix(key)
		if key.User != nil {
			meta.UserID, meta.UserSubsiteID = key.User.ID, opsPositiveInt64Ptr(key.User.SubsiteID)
		}
	}
	entry := buildCyberSessionBlockedOpsEntry(meta)
	entry.StatusCode, entry.ErrorType = c.Writer.Status(), "cyber_policy"
	entry.ErrorBody, entry.ErrorMessage = block.Payload, block.Reason+": "+block.Message
	entry.RequestHeaders = service.GetOpsRequestHeaders(c)
	if block.Turn == 0 {
		applyOpsLatencyFieldsFromContext(c, entry)
	}
	applyOpsTelemetryFields(c, entry, block.Reason, []byte(block.Payload))
	enqueueOpsErrorLog(ops, entry)
}
