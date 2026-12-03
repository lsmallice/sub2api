package service

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/gorilla/websocket"
	"github.com/stretchr/testify/require"
)

const nativeSmartWSRejectionFixture = `{"type":"error","error":{"code":"route_rate_limit_exceeded","type":"rate_limit_error","message":"Rate limit exceeded"}}`

func TestNativeSmartWSExplicitRejectionOnlyReleasesUnexecutedFailover(t *testing.T) {
	const created = `{"type":"response.created","response":{"id":"resp_accepted","status":"in_progress"}}`
	const used = `{"type":"response.failed","response":{"id":"resp_used","status":"failed","usage":{"input_tokens":9,"output_tokens":2},"error":{"code":"rate_limit_exceeded"}}}`
	const zero = `{"type":"response.failed","response":{"status":"failed","usage":{"input_tokens":0,"output_tokens":0},"error":{"code":"rate_limit_exceeded"}}}`
	for _, stream := range []bool{false, true} {
		for _, tc := range []struct {
			name      string
			frames    []string
			retry     bool
			usage     int
			uncertain bool
		}{
			{"route_rejection", []string{nativeSmartWSRejectionFixture}, true, 0, false},
			{"rate_rejection", []string{`{"type":"error","error":{"code":"rate_limit_exceeded","type":"usage_limit_reached"}}`}, true, 0, false},
			{"capacity_rejection", []string{`{"type":"error","error":{"code":"slow_down","message":"temporarily overloaded"}}`}, true, 0, false},
			{"typed_capacity_rejection", []string{`{"type":"error","error":{"code":"server_is_overloaded","type":"server_error","message":"temporarily overloaded"}}`}, true, 0, false},
			{"failed_rejection", []string{`{"type":"response.failed","response":{"status":"failed","error":{"code":"rate_limit_exceeded"}}}`}, true, 0, false},
			{"control_then_rejected", []string{`{"type":"codex.rate_limits","rate_limits":{}}`, nativeSmartWSRejectionFixture}, true, 0, false},
			{"accepted_then_rejected", []string{created, nativeSmartWSRejectionFixture}, false, 0, false},
			{"accepted_in_tail", []string{nativeSmartWSRejectionFixture, created}, false, 0, false},
			{"partial_usage", []string{nativeSmartWSRejectionFixture, used}, false, 9, false},
			{"zero_usage", []string{nativeSmartWSRejectionFixture, zero}, false, 0, false},
			{"null_usage", []string{`{"type":"error","usage":null,"error":{"code":"rate_limit_exceeded"}}`}, false, 0, false},
			{"unknown_usage_schema", []string{`{"type":"error","usage":{"units":0},"error":{"code":"rate_limit_exceeded"}}`}, false, 0, false},
			{"nested_error_usage", []string{`{"type":"error","error":{"code":"rate_limit_exceeded","usage":{"input_tokens":0}}}`}, false, 0, false},
			{"accepted_status", []string{`{"type":"error","status":"in_progress","error":{"code":"rate_limit_exceeded"}}`}, false, 0, false},
			{"control_usage", []string{`{"type":"keepalive","usage":{"input_tokens":0}}`, nativeSmartWSRejectionFixture}, false, 0, false},
			{"control_tool", []string{`{"type":"keepalive","item":{"type":"function_call","name":"run"}}`, nativeSmartWSRejectionFixture}, false, 0, false},
			{"control_id", []string{`{"type":"keepalive","response_id":"resp_accepted"}`, nativeSmartWSRejectionFixture}, false, 0, false},
			{"uncertain_malformed_tail", []string{nativeSmartWSRejectionFixture, `{bad json`}, false, 0, true},
			{"uncertain_conflicting_ids", []string{nativeSmartWSRejectionFixture, `{"type":"response.failed","response_id":"resp_a","response":{"id":"resp_b","status":"failed"}}`}, false, 0, true},
			{"uncertain_exhausted_tail", []string{nativeSmartWSRejectionFixture, `{"type":"keepalive"}`, `{"type":"keepalive"}`, `{"type":"keepalive"}`, `{"type":"keepalive"}`, `{"type":"keepalive"}`, `{"type":"keepalive"}`, `{"type":"keepalive"}`, `{"type":"keepalive"}`}, false, 0, true},
			{"generic_5xx", []string{`{"type":"error","error":{"code":"server_error","status_code":503,"message":"failed"}}`}, false, 0, false},
			{"message_only", []string{`{"type":"error","error":{"code":"server_error","message":"rate limit exceeded after execution"}}`}, false, 0, false},
			{"unknown_then_known", []string{`{"type":"error","error":{"code":"unknown_failure"}}`, nativeSmartWSRejectionFixture}, false, 0, false},
			{"policy_tail", []string{nativeSmartWSRejectionFixture, `{"type":"response.failed","response":{"status":"failed","error":{"code":"content_policy_violation","type":"rate_limit_error"}}}`}, false, 0, false},
		} {
			t.Run(fmt.Sprintf("%s/stream=%t", tc.name, stream), func(t *testing.T) {
				var requests atomic.Int32
				srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
					conn, err := (&websocket.Upgrader{}).Upgrade(w, r, nil)
					if err != nil {
						return
					}
					defer conn.Close()
					if _, _, err := conn.ReadMessage(); err != nil {
						return
					}
					frames := tc.frames
					if requests.Add(1) > 1 {
						frames = []string{`{"type":"response.completed","response":{"id":"resp_retry","status":"completed","model":"gpt-5","output":[],"usage":{"input_tokens":3,"output_tokens":1}}}`}
					}
					for _, payload := range frames {
						if conn.WriteMessage(websocket.TextMessage, []byte(payload)) != nil {
							return
						}
					}
				}))
				defer srv.Close()
				upstream := &httpUpstreamSequenceRecorder{}
				s := &OpenAIGatewayService{cfg: nativeSmartWSTestConfig(), httpUpstream: upstream}
				nativeSmartWSTestPool(t, s, srv.URL)
				var outcomes []NativeSmartWSOutcome
				s.SetNativeSmartWSObserver(func(_ context.Context, o NativeSmartWSOutcome) { outcomes = append(outcomes, o) })
				raw := []byte(fmt.Sprintf(`{"model":"gpt-5","stream":%t,"input":"hello","service_tier":"priority"}`, stream))
				c, _ := nativeSmartWSTestRequest(t, chatgptCodexURL, string(raw))
				ctx := WithOpsGinContext(c.Request.Context(), c)
				account := nativeSmartWSTestAccount()
				result, err := s.Forward(ctx, c, account, raw)
				require.Error(t, err)
				var failover *UpstreamFailoverError
				require.Equal(t, tc.retry, errors.As(err, &failover), "%v", err)
				require.EqualValues(t, 1, requests.Load(), "transport must not dispatch a retry itself")
				require.Zero(t, upstream.callCount, "no automatic HTTP replay")
				require.Len(t, outcomes, 1, "paired errors have one terminal observation")
				require.False(t, outcomes[0].Success)
				require.Equal(t, tc.uncertain, outcomes[0].Uncertain)
				if tc.usage > 0 {
					require.NotNil(t, result)
					require.Equal(t, tc.usage, result.Usage.InputTokens)
					require.Equal(t, tc.usage, outcomes[0].Usage.InputTokens)
				}
				if !tc.retry {
					var stopped *nativeSmartWSNoReplayError
					require.ErrorAs(t, err, &stopped)
					return
				}
				require.True(t, failover.ShouldRetryNextAccount())
				require.False(t, openAIStreamClientOutputStarted(c, false), "only the existing handler may decide to retry")
				// Mirror the handler's next-account attempt on the same Gin context.
				account.ID++
				result, err = s.Forward(ctx, c, account, raw)
				require.NoError(t, err)
				require.NotNil(t, result)
				require.Equal(t, 1, result.Usage.OutputTokens)
				require.EqualValues(t, 2, requests.Load())
				require.Len(t, outcomes, 2)
				require.True(t, outcomes[1].Success)
				require.NotEqual(t, outcomes[0].AttemptID, outcomes[1].AttemptID)
				require.Equal(t, account.ID, outcomes[1].AccountID)
			})
		}
	}
}

func TestNativeSmartWSRejectionNeedsTailProofAndExistingFailover(t *testing.T) {
	for _, mode := range []string{"before_tail", "uncertain_tail", "cancelled", "already_written", "ordinary_error", "allowed"} {
		t.Run(mode, func(t *testing.T) {
			c, req := nativeSmartWSTestRequest(t, chatgptCodexURL, "")
			key, _ := c.Get("api_key")
			a := newNativeSmartWSAttempt(key.(*APIKey), 3, nativeSmartWSTestAccount(), nativeSmartWSRequestFields{}, nil)
			c.Set(nativeSmartWSAttemptKey, a)
			a.dispatched()
			a.event(&OpenAIGatewayService{}, []byte(nativeSmartWSRejectionFixture), false)
			if mode != "before_tail" {
				a.failure([]byte(nativeSmartWSRejectionFixture), nil, mode == "uncertain_tail")
			}
			ctx := req.Context()
			if mode == "cancelled" {
				var cancel context.CancelFunc
				ctx, cancel = context.WithCancel(ctx)
				cancel()
			}
			if mode == "already_written" {
				_, _ = c.Writer.Write([]byte("data: already sent\n\n"))
			}
			var cause error = &UpstreamFailoverError{StatusCode: http.StatusTooManyRequests, NextAccountAction: NextAccountRetry}
			if mode == "ordinary_error" {
				cause = errors.New("formatter failed")
			}
			_, err := finishNativeSmartWSForward(ctx, c, nil, cause, "gpt-5")
			var failover *UpstreamFailoverError
			require.Equal(t, mode == "allowed", errors.As(err, &failover))
		})
	}
}

func TestNativeSmartWSReusedSocketUnattributedTailNeverReleasesFailover(t *testing.T) {
	var sockets, requests atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		conn, err := (&websocket.Upgrader{}).Upgrade(w, r, nil)
		if err != nil {
			return
		}
		defer conn.Close()
		sockets.Add(1)
		for {
			if _, _, err := conn.ReadMessage(); err != nil {
				return
			}
			if requests.Add(1) == 1 {
				_ = conn.WriteMessage(websocket.TextMessage, []byte(`{"type":"response.completed","response":{"id":"resp_previous","status":"completed","model":"gpt-5","output":[],"usage":{"input_tokens":11,"output_tokens":5}}}`))
				continue
			}
			_ = conn.WriteMessage(websocket.TextMessage, []byte(nativeSmartWSRejectionFixture))
			_ = conn.WriteMessage(websocket.TextMessage, []byte(`{"type":"keepalive","usage":{"input_tokens":99}}`))
			return
		}
	}))
	defer srv.Close()
	s := &OpenAIGatewayService{cfg: nativeSmartWSTestConfig(), httpUpstream: &httpUpstreamSequenceRecorder{}}
	nativeSmartWSTestPool(t, s, srv.URL)
	var outcomes []NativeSmartWSOutcome
	s.SetNativeSmartWSObserver(func(_ context.Context, o NativeSmartWSOutcome) { outcomes = append(outcomes, o) })
	raw := []byte(`{"model":"gpt-5","stream":true,"input":"hello"}`)
	for turn := 0; turn < 2; turn++ {
		c, _ := nativeSmartWSTestRequest(t, chatgptCodexURL, string(raw))
		result, err := s.Forward(WithOpsGinContext(c.Request.Context(), c), c, nativeSmartWSTestAccount(), raw)
		if turn == 0 {
			require.NoError(t, err)
			require.Equal(t, 11, result.Usage.InputTokens)
			continue
		}
		require.True(t, c.GetBool(OpsOpenAIWSConnReusedKey))
		var failover *UpstreamFailoverError
		require.False(t, errors.As(err, &failover))
		var noReplay *nativeSmartWSNoReplayError
		require.ErrorAs(t, err, &noReplay)
		if result != nil {
			require.Zero(t, result.Usage.InputTokens, "neither previous nor unattributed usage belongs to this attempt")
		}
	}
	require.EqualValues(t, 1, sockets.Load())
	require.EqualValues(t, 2, requests.Load())
	require.Len(t, outcomes, 2)
	require.True(t, outcomes[1].Uncertain)
	require.False(t, outcomes[1].Success)
	require.Zero(t, outcomes[1].Usage.InputTokens)
}

func TestNativeSmartWSControlStagingIsBoundedAndLossless(t *testing.T) {
	const control = "event: keepalive\ndata: {\"type\":\"keepalive\"}\n\n"
	for _, tc := range []struct{ name, wire string }{
		{"frame_limit", strings.Repeat(control, 9) + "event: response.created\ndata: {\"type\":\"response.created\"}\n\n"},
		{"byte_limit", "event: keepalive\ndata: {\"type\":\"keepalive\",\"metadata\":\"" + strings.Repeat("x", 70<<10) + "\"}\n\n" + control},
	} {
		t.Run(tc.name, func(t *testing.T) {
			resp := &http.Response{StatusCode: http.StatusOK, Header: make(http.Header), Body: io.NopCloser(strings.NewReader(tc.wire))}
			staged, err := stageNativeSmartWSRejection(resp, &nativeSmartWSAttempt{})
			require.NoError(t, err, "staging must stop at its bound before reading to EOF")
			body, err := io.ReadAll(staged.Body)
			require.NoError(t, err)
			require.NoError(t, staged.Body.Close())
			require.Equal(t, tc.wire, string(body), "release the complete original stream at either bound")
		})
	}
}
