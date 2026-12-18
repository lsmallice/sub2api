package handler

import (
	"net/http"
	"strconv"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/securityaudit"
	"github.com/Wei-Shaw/sub2api/internal/server/middleware"
	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/gin-gonic/gin"
)

const flaggedSessionMessage = "This session is blocked by the content policy. Start a new session with a different prompt."

func (h *OpenAIGatewayHandler) auditFlaggedPrompt(c *gin.Context, key *service.APIKey, action string, body []byte, lastTurn string) {
	if h.contentModerationService == nil || key == nil {
		return
	}
	userID := key.UserID
	if key.User != nil {
		userID = key.User.ID
	}
	input := buildContentModerationInput(c, key, middleware.AuthSubject{UserID: userID}, "", c.GetString(opsModelKey), body)
	if turn, ok := securityAuditWSTurn(c); ok && turn > 0 {
		input.RequestID += ":turn:" + strconv.Itoa(turn)
	}
	h.contentModerationService.RecordFlaggedPrompt(c.Request.Context(), input, action, lastTurn)
}

// Keep this separate from cyber_policy: a cached rejection has no upstream
// usage and must not generate another moderation strike or penalty.
func (h *OpenAIGatewayHandler) flaggedPromptDecision(c *gin.Context, key *service.APIKey, body []byte) *securityaudit.Decision {
	if h == nil || h.gatewayService == nil || key == nil || c == nil || c.Request == nil {
		return nil
	}
	hit := h.gatewayService.FindFlaggedPromptBlock(c.Request.Context(), key.ID, c, body)
	if hit == "" {
		return nil
	}
	return h.denyFlaggedPrompt(c, key, service.IsFlaggedPromptSessionBlock(hit), body)
}

func (h *OpenAIGatewayHandler) denyFlaggedPrompt(c *gin.Context, key *service.APIKey, session bool, body []byte) *securityaudit.Decision {
	code := service.FlaggedPromptHashBlocked
	message := "This prompt was previously rejected by the content policy. Change the prompt before retrying."
	if session {
		code = service.FlaggedPromptSessionBlocked
		message = flaggedSessionMessage
	}
	h.auditFlaggedPrompt(c, key, code, body, "")
	service.MarkOpsClientBusinessLimited(c, service.OpsClientBusinessLimitedReasonLocalPolicyDenied)
	service.MarkOpsRequestScopedError(c, "permission_error")
	service.SetOpsLocalErrorType(c, "permission_error", code)
	if service.GetOpenAIClientTransport(c) == service.OpenAIClientTransportWS {
		service.MarkOpsStreamErrorValue(c, service.OpsStreamError{ErrType: "permission_error", Code: code, Message: message, RequestScoped: true, IntendedStatus: http.StatusForbidden})
	}
	return &securityaudit.Decision{Kind: securityaudit.DecisionBlock, HTTPStatus: http.StatusForbidden, ErrorCode: code, ClientMessage: message}
}

func (h *OpenAIGatewayHandler) rejectFlaggedPrompt(c *gin.Context, key *service.APIKey, body []byte, anthropic bool) bool {
	decision := h.flaggedPromptDecision(c, key, body)
	if decision == nil {
		return false
	}
	if writeLocalPolicyHTTP(c, h.contentModerationService, decision.ErrorCode) {
		return true
	}
	if anthropic {
		h.anthropicSecurityAuditError(c, decision)
	} else if service.StopOpenAICompactSSEKeepaliveCommitted(c) {
		service.MarkOpsStreamErrorValue(c, service.OpsStreamError{ErrType: "permission_error", Code: decision.ErrorCode, Message: decision.ClientMessage, RequestScoped: true, IntendedStatus: http.StatusForbidden})
		writeResponsesFailedSSE(c, "permission_error", decision.ErrorCode, decision.ClientMessage)
	} else {
		h.openAISecurityAuditError(c, decision)
	}
	return true
}

func (h *OpenAIGatewayHandler) recordFlaggedPrompt(c *gin.Context, key *service.APIKey, body []byte, keys []string, lastTurn string) {
	if service.TakeFlaggedPrompt(c) {
		h.handleFlaggedPrompt(c, key, body, keys, lastTurn)
	}
}

func (h *OpenAIGatewayHandler) handleFlaggedPrompt(c *gin.Context, key *service.APIKey, body []byte, keys []string, lastTurn string) time.Duration {
	if key == nil || key.ID <= 0 || h.gatewayService == nil {
		return 0
	}
	// Audit scope and session enforcement are configured independently.
	h.auditFlaggedPrompt(c, key, service.FlaggedPromptRejected, body, lastTurn)
	ctx := c.Request.Context()
	enabled, ttl := h.gatewayService.CyberSessionBlockRuntime(ctx)
	if !enabled || ttl <= 0 {
		return 0
	}
	if len(keys) == 0 && len(body) > 0 {
		keys = service.FlaggedPromptBlockKeys(key.ID, c, body, service.CyberSessionTranscriptBlockKeys(key.ID, body))
	}
	h.gatewayService.BlockFlaggedPrompt(ctx, key.ID, keys)
	return ttl
}
