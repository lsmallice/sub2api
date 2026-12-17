package service

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strings"

	"github.com/gin-gonic/gin"
	"github.com/tidwall/gjson"
	"github.com/tidwall/sjson"
)

const openAIRequestErrorKey = "openai_deterministic_request_error"
const openAIRequestErrorUsageKey = "openai_request_error_usage"
const openAIRequestErrorReason GatewayFailureReason = "openai_invalid_request"

// Only provider error fields are evidence. Output, tools and echoed input may
// contain the same words without describing the cause of a failed request.
func isOpenAIDeterministicRequestError(status int, payload []byte) bool {
	if status >= 400 && status != http.StatusBadRequest || !gjson.ValidBytes(payload) || IsUpstreamFinancialError(status, payload) {
		return false
	}
	root := gjson.ParseBytes(payload)
	errObj := root.Get("response.error")
	if !errObj.IsObject() {
		errObj = root.Get("error")
	}
	if !errObj.IsObject() && root.Get("type").String() == "error" {
		errObj = root
	}
	if !errObj.IsObject() {
		return false
	}
	if hit, _, _ := detectOpenAICyberPolicy(payload); hit {
		return false
	}
	// SSE envelopes may omit the HTTP status. Keep upstream capability and
	// route failures eligible for the same handling as their HTTP equivalents.
	if isOpenAICapabilityMismatchUpstreamError(http.StatusBadRequest, payload) ||
		isOpenAICodexUpstreamRelayRouteError(http.StatusBadRequest, payload) ||
		isOpenAISIWCSearchIncompleteError(http.StatusFailedDependency, payload) {
		return false
	}
	for _, path := range []string{"response.error.status_code", "response.error.status", "error.status_code", "error.status", "status_code", "status"} {
		value := root.Get(path)
		if value.Type == gjson.Number && value.Int() >= 400 && value.Int() != 400 {
			return false
		}
	}
	code := strings.ToLower(strings.TrimSpace(errObj.Get("code").String()))
	typ := strings.ToLower(strings.TrimSpace(errObj.Get("type").String()))
	message := strings.ToLower(strings.TrimSpace(errObj.Get("message").String()))
	// Some providers use invalid_request_error for account/capacity failures.
	if openAIStreamCredentialAuthFailure(payload) || isOpenAIUpstreamAccessStateError(message, payload) ||
		isOpenAICompatibleModelNotFound400(payload) || isOpenAITransientProcessingError(400, message, payload) ||
		isOpenAIUpstreamCapacityShedEvent(payload) || isOpenAIImageCapabilityLossError(400, payload) ||
		isUpstreamCorruptedGzipRequestBody400(http.StatusBadRequest, []byte(errObj.Raw)) {
		return false
	}
	// A safety refusal with this exact provider code and message is final
	// for the request, even in pools configured to retry generic HTTP 400s.
	if flaggedPromptError(code, message) {
		return true
	}
	combined := code + " " + typ + " " + message
	for _, marker := range []string{"rate_limit", "rate limit", "quota", "usage limit", "billing", "credit", "balance",
		"authentication", "unauthorized", "invalid_api_key", "token has expired", "token_expired", "permission",
		"access denied", "forbidden", "organization", "workspace", "account_deactivated", "account suspended", "kyc",
		"model_not_found", "model_not_supported", "unsupported_model", "not supported when using codex with a chatgpt account",
		"content_policy", "safety", "biological risk", "usage policy", "content exists risk"} {
		if strings.Contains(combined, marker) {
			return false
		}
	}
	if typ == "invalid_request_error" || typ == "invalid_request" || typ == "validation_error" {
		return true
	}
	switch code {
	case "invalid_request", "invalid_request_error", "invalid_value", "invalid_type", "missing_required_parameter",
		"unknown_parameter", "invalid_image", "invalid_image_format", "invalid_image_url", "image_too_large",
		"context_length_exceeded", "context_window_exceeded", "invalid_encrypted_content":
		return true
	}
	// Narrow compatibility for older relays that omitted error.type/status.
	return strings.HasPrefix(message, "input_image image_url unsupported image format:") ||
		strings.HasPrefix(message, "input_image image_url could not parse image:") ||
		strings.HasPrefix(message, "the image data you provided does not represent a valid image") ||
		(strings.HasPrefix(message, "the image you provided requires ") && strings.Contains(message, "patches after processing, exceeding the limit of ")) ||
		strings.HasPrefix(message, "error while downloading file.") ||
		strings.HasPrefix(message, "unable to download content from the provided url before the timeout.") ||
		strings.HasPrefix(message, "your input exceeds the context window of this model") ||
		strings.HasPrefix(message, "input exceeds the context window") ||
		message == "input must be a list"
}

func normalizeOpenAIRequestError(payload []byte) ([]byte, bool) {
	if !isOpenAIDeterministicRequestError(0, payload) {
		return payload, false
	}
	path := "error"
	if gjson.GetBytes(payload, "response.error").IsObject() {
		path = "response.error"
	}
	out := payload
	if !gjson.GetBytes(payload, path).IsObject() {
		for _, key := range []string{"message", "code", "param"} {
			if value := gjson.GetBytes(payload, key); value.Type == gjson.String {
				var err error
				out, err = sjson.SetBytes(out, path+"."+key, value.String())
				if err != nil {
					return payload, false
				}
			}
		}
	}
	fields := map[string]any{}
	if gjson.GetBytes(out, path+".type").String() != "invalid_request_error" {
		fields["type"] = "invalid_request_error"
	}
	hasStatus := false
	for _, key := range []string{"response.error.status_code", "response.error.status", "error.status_code", "error.status", "status_code", "status"} {
		value := gjson.GetBytes(out, key)
		if value.Type == gjson.Number && value.Int() == 400 {
			hasStatus = true
		}
	}
	if !hasStatus {
		fields["status_code"] = 400
	}
	for key, value := range fields {
		next, err := sjson.SetBytes(out, path+"."+key, value)
		if err != nil {
			return payload, false
		}
		out = next
	}
	code := gjson.GetBytes(out, path+".code").String()
	if code == "" || code == "upstream_error" {
		var err error
		out, err = sjson.SetBytes(out, path+".code", "invalid_request")
		if err != nil {
			return payload, false
		}
	}
	return out, true
}

// The marker is reset per forwarding attempt. It transports classification to
// existing generic-error returns without turning them into a failover request.
func markOpenAIRequestError(c *gin.Context, status int, payload []byte) {
	if c != nil && isOpenAIDeterministicRequestError(status, payload) {
		markFlaggedPrompt(c, status, payload)
		c.Set(openAIRequestErrorKey, true)
		var usage OpenAIUsage
		parseOpenAIWSResponseUsageFromCompletedEvent(payload, &usage)
		if openAIUsageHasTokens(&usage) {
			c.Set(openAIRequestErrorUsageKey, &OpenAIForwardResult{Usage: usage,
				ResponseID:                  gjson.GetBytes(payload, "response.id").String(),
				UpstreamResponseModel:       gjson.GetBytes(payload, "response.model").String(),
				UpstreamResponseServiceTier: normalizeObservedOpenAIServiceTier(gjson.GetBytes(payload, "response.service_tier").String()),
				UpstreamTerminalEvent:       "response.failed", NonBillableUpstreamError: true})
		}
	}
}

func retainOpenAIRequestErrorUsage(c *gin.Context, result *OpenAIForwardResult, model string, stream bool) *OpenAIForwardResult {
	if c == nil || !c.GetBool(openAIRequestErrorKey) {
		return result
	}
	value, _ := c.Get(openAIRequestErrorUsageKey)
	observed, _ := value.(*OpenAIForwardResult)
	if observed == nil {
		return result
	}
	if result == nil {
		copy := *observed
		copy.Model = model
		copy.Stream = stream
		copy.RequestID = copy.ResponseID
		copy.UpstreamModel = copy.UpstreamResponseModel
		return &copy
	}
	if !openAIUsageHasTokens(&result.Usage) {
		result.Usage = observed.Usage
	}
	return result
}

type openAIRequestFailure struct{ cause error }

func (e *openAIRequestFailure) Error() string { return e.cause.Error() }
func (e *openAIRequestFailure) Unwrap() error { return e.cause }

func wrapOpenAIRequestFailure(c *gin.Context, err error) error {
	if err == nil || c == nil || !c.GetBool(openAIRequestErrorKey) {
		return err
	}
	var failover *UpstreamFailoverError
	if errors.As(err, &failover) {
		copy := *failover
		copy.Scope, copy.Reason, copy.NextAccountAction = GatewayFailureScopeRequest, openAIRequestErrorReason, NextAccountStop
		copy.RetryableOnSameAccount = false
		copy.StatusCode, copy.ClientStatusCode = 400, 400
		err = &copy
	}
	return &openAIRequestFailure{cause: err}
}

func isOpenAIRequestFailure(err error) bool {
	var failure *openAIRequestFailure
	if errors.As(err, &failure) {
		return true
	}
	var failover *UpstreamFailoverError
	return errors.As(err, &failover) && failover.Reason == openAIRequestErrorReason
}

func openAIRequestErrorPublicBody(payload []byte, message string) []byte {
	obj := gjson.GetBytes(payload, "response.error")
	if !obj.IsObject() {
		obj = gjson.GetBytes(payload, "error")
	}
	fields := gin.H{"type": "invalid_request_error", "message": message}
	for _, key := range []string{"code", "param"} {
		value := obj.Get(key)
		if value.Type == gjson.String && len(value.Str) <= 512 && strings.TrimSpace(value.Str) != "" {
			fields[key] = sanitizeUpstreamErrorMessage(value.Str)
		}
	}
	encoded, _ := json.Marshal(gin.H{"error": fields})
	return encoded
}

func (s *OpenAIGatewayService) writeOpenAINonStreamingRequestError(resp *http.Response, c *gin.Context, account *Account, payload []byte, message string) error {
	s.recordOpenAIStreamUpstreamError(c, account, false, resp.Header.Get("X-Request-Id"), "request_error", payload, message)
	MarkResponseCommitted(c)
	normalized, _ := normalizeOpenAIRequestError(payload)
	normalized = s.redactAgentIdentitySensitiveBody(c.Request.Context(), account, normalized)
	message = sanitizeUpstreamErrorMessage(extractOpenAISSEErrorMessage(normalized))
	if openAICompactClientWantsStream(c) && StopOpenAICompactSSEKeepaliveCommitted(c) {
		writeOpenAICompactSSEFailureMessage(c, 400, "invalid_request_error", message)
	} else {
		writeOpenAIUpstreamClientError(c, 400, openAIRequestErrorPublicBody(normalized, message), message)
	}
	return &openAIRequestFailure{cause: fmt.Errorf("upstream request rejected: %s", message)}
}
