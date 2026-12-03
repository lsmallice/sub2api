package service

import (
	"context"
	"fmt"
	"net/http"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
)

func TestNativeSmartWSOutcomeUsesTerminalStatusAndBoundedReason(t *testing.T) {
	for _, tc := range []struct {
		name, event, status, fields, terminal, code string
		success, cancelled, nonBillable             bool
	}{
		{"completed", "response.completed", "completed", "", "response.completed", "", true, false, false},
		{"done", "response.done", "completed", "", "response.done", "", true, false, false},
		{"completed_failed", "response.completed", "failed", `,"error":{"code":"server_error"}`, "response.failed", "server_error", false, false, true},
		{"done_failed", "response.done", "failed", `,"error":{"code":"server_error"}`, "response.failed", "server_error", false, false, true},
		{"completed_incomplete", "response.completed", "incomplete", `,"incomplete_details":{"reason":"max_output_tokens"}`, "response.incomplete", "max_output_tokens", false, false, false},
		{"done_incomplete", "response.done", "incomplete", `,"incomplete_details":{"reason":"content_filter"}`, "response.incomplete", "content_filter", false, false, false},
		{"incomplete", "response.incomplete", "incomplete", `,"incomplete_details":{"reason":"max_output_tokens"}`, "response.incomplete", "max_output_tokens", false, false, false},
		{"unsafe_reason", "response.incomplete", "incomplete", `,"incomplete_details":{"reason":"https://example.invalid/?token=secret"}`, "response.incomplete", "response.incomplete", false, false, false},
		{"unknown_reason", "response.incomplete", "incomplete", `,"incomplete_details":{"reason":"unrecognized_provider_detail"}`, "response.incomplete", "response.incomplete", false, false, false},
		{"explicit_code_wins", "response.incomplete", "incomplete", `,"error":{"code":"server_error"},"incomplete_details":{"reason":"max_output_tokens"}`, "response.incomplete", "server_error", false, false, true},
		{"completed_cancelled", "response.completed", "cancelled", "", "response.cancelled", "response.completed", false, true, false},
		{"done_canceled", "response.done", "canceled", "", "response.canceled", "response.done", false, true, false},
		{"completed_with_error", "response.completed", "completed", `,"error":{"code":"invalid_api_key","status_code":401}`, "response.failed", "invalid_api_key", false, false, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			c, req := nativeSmartWSTestRequest(t, chatgptCodexURL, "")
			key, _ := c.Get("api_key")
			var observed []NativeSmartWSOutcome
			a := newNativeSmartWSAttempt(key.(*APIKey), 3, nativeSmartWSTestAccount(), nativeSmartWSRequestFields{}, func(_ context.Context, o NativeSmartWSOutcome) { observed = append(observed, o) })
			a.outcome.Status, a.outcome.HandshakeStatus = http.StatusOK, http.StatusSwitchingProtocols
			c.Set(nativeSmartWSAttemptKey, a)
			a.dispatched()
			payload := fmt.Sprintf(`{"type":%q,"response":{"id":"resp_terminal","status":%q,"usage":{"input_tokens":11,"output_tokens":2}%s}}`, tc.event, tc.status, tc.fields)
			a.event(&OpenAIGatewayService{}, []byte(payload), false)
			result, err := finishNativeSmartWSForward(req.Context(), c, nil, nil, "gpt-5")
			require.Len(t, observed, 1)
			o := observed[0]
			require.Equal(t, tc.success, o.Success)
			require.Equal(t, tc.terminal, o.TerminalEvent)
			require.Equal(t, tc.code, o.ErrorCode)
			require.Equal(t, tc.cancelled, o.Cancelled)
			require.True(t, o.Completed)
			require.False(t, o.Uncertain)
			require.Equal(t, 11, o.Usage.InputTokens)
			require.Equal(t, 2, o.Usage.OutputTokens)
			if tc.success {
				require.NoError(t, err)
			} else {
				var noReplay *nativeSmartWSNoReplayError
				require.ErrorAs(t, err, &noReplay)
				require.NotNil(t, result)
				require.Equal(t, o.Usage, result.Usage)
				require.Equal(t, tc.nonBillable, result.NonBillableUpstreamError)
			}
			if tc.name == "completed_with_error" {
				require.Equal(t, http.StatusUnauthorized, o.Status, "terminal error must override the successful transport status")
			}
		})
	}
}

func TestNativeSmartWSOutcomeRequiresExplicitCompletedStatus(t *testing.T) {
	for _, status := range []string{"", "in_progress", "unknown"} {
		t.Run(status, func(t *testing.T) {
			c, _ := nativeSmartWSTestRequest(t, chatgptCodexURL, "")
			key, _ := c.Get("api_key")
			a := newNativeSmartWSAttempt(key.(*APIKey), 3, nativeSmartWSTestAccount(), nativeSmartWSRequestFields{}, nil)
			a.event(&OpenAIGatewayService{}, []byte(fmt.Sprintf(`{"type":"response.done","response":{"id":"resp_unknown","status":%q}}`, status)), false)
			require.False(t, a.outcome.Success)
			require.False(t, a.outcome.Completed)
		})
	}
}

func BenchmarkNativeSmartWSForwardDisabled(b *testing.B) {
	b.Setenv("NATIVE_SMARTWS_ENABLED", "false")
	for _, size := range []int{1 << 10, 45 << 20} {
		b.Run(fmt.Sprint(size), func(b *testing.B) {
			body := []byte(`{"input":"` + strings.Repeat("x", size) + `","model":"gpt-5"}`)
			s := &OpenAIGatewayService{cfg: nativeSmartWSTestConfig()}
			account := nativeSmartWSTestAccount()
			// Context construction is outside the timed gateway hook.
			c, _ := nativeSmartWSTestRequest(b, chatgptCodexURL, "")
			b.ReportAllocs()
			b.ResetTimer()
			for i := 0; i < b.N; i++ {
				_, _ = s.prepareNativeSmartWSForward(c.Request.Context(), c, account, body)
			}
		})
	}
}
