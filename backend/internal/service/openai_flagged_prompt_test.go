package service

import (
	"context"
	"net/http"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
)

func TestFlaggedPromptOnlyTrustsPolicyErrors(t *testing.T) {
	const message = "Invalid prompt: your prompt was flagged as potentially violating our usage policies."
	const rejection = `{"code":"invalid_prompt","type":"invalid_request_error","message":"` + message + `"}`
	for _, tc := range []struct {
		name    string
		status  int
		payload string
		want    bool
	}{
		{"direct", 400, `{"error":` + rejection + `}`, true},
		{"failed response", 200, `{"type":"response.failed","response":{"error":` + rejection + `}}`, true},
		{"flat WS error", 200, `{"type":"error","code":"invalid_prompt","message":"Your prompt was flagged by our safety system."}`, true},
		{"bad format", 400, `{"error":{"code":"invalid_prompt","message":"Response input messages must contain the word 'json'."}}`, false},
		{"ordinary validation", 400, `{"error":{"code":"invalid_type","message":"` + message + `"}}`, false},
		{"rate limit", 429, `{"error":` + rejection + `}`, false},
		{"auth", 200, `{"type":"error","status_code":401,"error":` + rejection + `}`, false},
		{"nested status", 200, `{"type":"response.failed","response":{"error":{"status_code":"503","code":"invalid_prompt","message":"` + message + `"}}}`, false},
		{"echoed input", 200, `{"type":"response.completed","response":{"error":` + rejection + `}}`, false},
		{"different field", 400, `{"error":{"code":"invalid_prompt"},"output":` + rejection + `}`, false},
		{"malformed", 400, `{"error":` + rejection, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			c, _ := newCyberBlockTestCtx(nil, "{}")
			markFlaggedPrompt(c, tc.status, []byte(tc.payload))
			require.Equal(t, tc.want, TakeFlaggedPrompt(c))
			require.False(t, TakeFlaggedPrompt(c))
			require.Nil(t, GetOpsCyberPolicy(c))
		})
	}
	payload := []byte(`{"error":` + rejection + `}`)
	account := &Account{Platform: PlatformOpenAI, Type: AccountTypeAPIKey, Credentials: map[string]any{"pool_mode": true, "pool_mode_retry_status_codes": []any{400}}}
	svc := &OpenAIGatewayService{}
	require.True(t, isOpenAIDeterministicRequestError(http.StatusBadRequest, payload))
	require.False(t, svc.shouldFailoverOpenAIUpstreamResponse(account, 400, message, payload))
	require.False(t, shouldFailoverOpenAIPassthroughResponse(account, 400, payload))
}

func TestFlaggedPromptScopeAndHistory(t *testing.T) {
	ctx := context.Background()
	cache := &comboCacheAndStore{}
	enabled := &OpenAIGatewayService{cache: cache, settingService: &SettingService{settingRepo: &fakeSettingRepo{vals: map[string]string{SettingKeyCyberSessionBlockEnabled: "true"}}}}
	disabled := &OpenAIGatewayService{cache: cache}
	const id = 79
	const raw = `{"model":"gpt-5.4","input":[{"role":"user","content":"test input"}],"prompt_cache_key":"shared-prefix","previous_response_id":"resp_a"}`
	c, body := newCyberBlockTestCtx(nil, raw)
	keys := FlaggedPromptBlockKeys(id, c, body, CyberSessionTranscriptBlockKeys(id, body))
	require.Len(t, keys, 1, "a shared cache bucket must not lock unrelated sessions")
	disabled.BlockFlaggedPrompt(ctx, id, keys)
	require.Empty(t, enabled.FindFlaggedPromptBlock(ctx, id, c, body))
	enabled.BlockFlaggedPrompt(ctx, id, keys)
	require.Empty(t, disabled.FindFlaggedPromptBlock(ctx, id, c, body))
	require.Empty(t, enabled.FindFlaggedPromptBlock(ctx, id+1, c, body))
	require.Empty(t, enabled.FindCyberSessionBlockedForRequest(ctx, id, c, body, "", ""))
	require.NotEmpty(t, enabled.FindFlaggedPromptBlock(ctx, id, c, []byte(`{"previous_response_id":"resp_a","input":[{"content":"test input", "role":"user"}],"stream":true}`)))
	require.Empty(t, enabled.FindFlaggedPromptBlock(ctx, id, c, []byte(strings.Replace(raw, "resp_a", "resp_b", 1))))
	require.Empty(t, enabled.FindFlaggedPromptBlock(ctx, id, c, []byte(strings.Replace(raw, "test input", "unrelated", 1))))
}
