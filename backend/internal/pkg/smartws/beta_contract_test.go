package smartws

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
	"time"

	"github.com/Wei-Shaw/sub2api/internal/pkg/nativeipv6"
	"github.com/gorilla/websocket"
	"github.com/stretchr/testify/require"
	"github.com/tidwall/gjson"
)

func TestBetaLargeBodiesRemainIntactForHTTP(t *testing.T) {
	for _, size := range []int{40 << 20, 45 << 20} {
		for _, known := range []bool{true, false} {
			t.Run(fmt.Sprintf("%dMiB_known_%t", size>>20, known), func(t *testing.T) {
				data := `{"input":"` + strings.Repeat("x", size) + `"}`
				req, err := http.NewRequest(http.MethodPost, "https://chatgpt.com/backend-api/codex/responses", strings.NewReader(data))
				require.NoError(t, err)
				req.Header.Set("Authorization", "Bearer local-test")
				if !known {
					req.ContentLength = -1
				}
				var dials atomic.Int32
				p := NewPool(func(context.Context, *websocket.Dialer, string, http.Header) (*websocket.Conn, *http.Response, error) {
					dials.Add(1)
					return nil, nil, errors.New("unexpected dial")
				})
				defer p.Close()
				resp, handled, err := p.Try(req, "", "tenant")
				require.NoError(t, err)
				require.False(t, handled)
				require.Nil(t, resp)
				require.Zero(t, dials.Load())
				remaining, err := io.ReadAll(req.Body)
				require.NoError(t, err)
				require.Equal(t, data, string(remaining))
			})
		}
	}
}

func TestBetaMessagePreservesPolicyAndEncryptedHistory(t *testing.T) {
	raw := []byte(`{"model":"gpt-5","stream":true,"service_tier":"priority","reasoning":{"effort":"high"},"tools":[{"type":"function","name":"run","parameters":{"type":"object"}}],"input":[{"type":"reasoning","encrypted_content":"opaque"},{"type":"function_call_output","call_id":"call_1","output":"<&>"}],"include":["reasoning.encrypted_content"]}`)
	message, ok := prepareMessage(raw)
	require.True(t, ok)
	for _, path := range []string{"model", "service_tier", "reasoning", "tools", "input", "include"} {
		require.JSONEq(t, gjson.GetBytes(raw, path).Raw, gjson.GetBytes(message, path).Raw, path)
	}
	require.Equal(t, "response.create", gjson.GetBytes(message, "type").String())
	require.False(t, gjson.GetBytes(message, "stream").Exists())
	for _, body := range []string{`{"model":"a","model":"b"}`, `{"previous_response_id":"resp_old"}`, `{"conversation":{"id":"old"}}`} {
		_, eligible := prepareMessage([]byte(body))
		require.False(t, eligible)
	}
}

func TestBetaDoneFailureRetainsUsageWithoutSocketReuse(t *testing.T) {
	for _, kind := range []string{"response.done", "response.completed"} {
		for _, status := range []string{"failed", "incomplete", "cancelled"} {
			t.Run(kind+"_"+status, func(t *testing.T) {
				var dials, turns atomic.Int32
				srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
					conn, err := (&websocket.Upgrader{}).Upgrade(w, r, nil)
					if err != nil {
						return
					}
					defer conn.Close()
					dials.Add(1)
					for {
						if _, _, err := conn.ReadMessage(); err != nil {
							return
						}
						turn := turns.Add(1)
						_ = conn.WriteMessage(websocket.TextMessage, []byte(fmt.Sprintf(`{"type":%q,"response":{"id":"resp_%d","status":%q,"usage":{"input_tokens":11,"output_tokens":2}}}`, kind, turn, status)))
					}
				}))
				defer srv.Close()
				p := testPool(t)
				for i := 0; i < 2; i++ {
					var observed int
					req, _ := http.NewRequest(http.MethodPost, srv.URL, strings.NewReader(`{"input":"hello"}`))
					req.Header.Set("Authorization", "Bearer mock-token")
					resp, handled, err := p.TryWithOptions(req, "", "same-scope", Options{AllowTarget: true, OnEvent: func(payload []byte, _ bool) {
						observed++
						require.EqualValues(t, 11, gjson.GetBytes(payload, "response.usage.input_tokens").Int())
						require.EqualValues(t, 2, gjson.GetBytes(payload, "response.usage.output_tokens").Int())
					}})
					require.NoError(t, err)
					require.True(t, handled)
					body, err := io.ReadAll(resp.Body)
					require.NoError(t, err)
					require.NoError(t, resp.Body.Close())
					require.Contains(t, string(body), `"status":"`+status+`"`)
					require.Equal(t, 1, observed)
					require.Zero(t, p.Stats()["idle"])
				}
				require.EqualValues(t, 2, dials.Load())
				require.EqualValues(t, 2, p.Stats()["terminal_error"])
			})
		}
	}
}

func TestBetaUnreadFailureTailIsUncertain(t *testing.T) {
	for _, mode := range []string{"frame_limit", "protocol_close"} {
		t.Run(mode, func(t *testing.T) {
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				conn, err := (&websocket.Upgrader{}).Upgrade(w, r, nil)
				if err != nil {
					return
				}
				defer conn.Close()
				if _, _, err := conn.ReadMessage(); err != nil {
					return
				}
				_ = conn.WriteMessage(websocket.TextMessage, []byte(`{"type":"error","error":{"code":"rate_limit_exceeded"}}`))
				if mode == "frame_limit" {
					_ = conn.WriteMessage(websocket.TextMessage, []byte(strings.Repeat("x", 2048)))
				} else {
					_ = conn.WriteMessage(websocket.CloseMessage, websocket.FormatCloseMessage(websocket.ClosePolicyViolation, "rejected"))
				}
			}))
			defer srv.Close()
			p := testPool(t)
			req, _ := http.NewRequest(http.MethodPost, srv.URL, strings.NewReader(`{"input":"hello"}`))
			req.Header.Set("Authorization", "Bearer mock-token")
			var observed bool
			resp, handled, err := p.TryWithOptions(req, "", "scope", Options{AllowTarget: true, MaxFrameBytes: 1024,
				OnFailure: func(first, tail []byte, uncertain bool) []byte {
					observed = true
					require.True(t, uncertain, "unread tail cannot authorize replay")
					return first
				},
			})
			require.NoError(t, err)
			require.True(t, handled)
			_, err = io.ReadAll(resp.Body)
			require.NoError(t, err)
			require.NoError(t, resp.Body.Close())
			require.True(t, observed)
			require.Zero(t, p.Stats()["idle"])
		})
	}
}

func TestBetaDispatchedDisconnectNeverFallsBack(t *testing.T) {
	var turns atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		ws, err := (&websocket.Upgrader{}).Upgrade(w, r, nil)
		if err != nil {
			return
		}
		defer ws.Close()
		_, _, err = ws.ReadMessage()
		if err == nil {
			turns.Add(1)
		}
	}))
	defer srv.Close()
	p := testPool(t)
	req, _ := http.NewRequest(http.MethodPost, srv.URL, strings.NewReader(`{"input":"run tool"}`))
	req.Header.Set("Authorization", "Bearer local-test")
	var fallbacks, dispatch atomic.Int32
	resp, handled, err := p.TryWithOptions(req, "", "tenant", Options{
		AllowTarget: true, OnDispatch: func() { dispatch.Add(1) }, OnFallback: func(FallbackInfo) { fallbacks.Add(1) },
	})
	require.NoError(t, err)
	require.True(t, handled)
	_, err = io.ReadAll(resp.Body)
	var sent *SentError
	require.ErrorAs(t, err, &sent)
	require.True(t, sent.RequestSent())
	require.EqualValues(t, 1, dispatch.Load())
	require.EqualValues(t, 1, turns.Load())
	require.Zero(t, fallbacks.Load())
}

func TestBetaIPv6UnreadyCannotDialOrFallback(t *testing.T) {
	const source = "2001:4860:4860::8888"
	nativeipv6.SetReady(source, false)
	var dials atomic.Int32
	p := NewPool(func(context.Context, *websocket.Dialer, string, http.Header) (*websocket.Conn, *http.Response, error) {
		dials.Add(1)
		return nil, nil, errors.New("must not dial")
	})
	defer p.Close()
	req, _ := http.NewRequest(http.MethodPost, "https://chatgpt.com/backend-api/codex/responses", strings.NewReader(`{"input":"hello"}`))
	req.Header.Set("Authorization", "Bearer local-test")
	_, handled, err := p.Try(req, "ipv6://["+source+"]", "tenant")
	require.True(t, handled)
	require.ErrorContains(t, err, "not ready")
	require.Zero(t, dials.Load())
}

func TestBetaFailedWriteIsUncertainWithoutReplay(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		conn, err := (&websocket.Upgrader{}).Upgrade(w, r, nil)
		if err != nil {
			return
		}
		defer conn.Close()
		_, _, _ = conn.ReadMessage()
	}))
	defer srv.Close()
	p := NewPool(func(ctx context.Context, d *websocket.Dialer, target string, headers http.Header) (*websocket.Conn, *http.Response, error) {
		conn, resp, err := d.DialContext(ctx, target, headers)
		if conn != nil {
			_ = conn.Close()
		}
		return conn, resp, err
	})
	defer p.Close()
	req, _ := http.NewRequest(http.MethodPost, srv.URL, strings.NewReader(`{"input":"hello"}`))
	req.Header.Set("Authorization", "Bearer local-test")
	var fallback bool
	_, handled, err := p.TryWithOptions(req, "", "scope", Options{AllowTarget: true, OnFallback: func(FallbackInfo) { fallback = true }})
	require.True(t, handled)
	var sent *SentError
	require.ErrorAs(t, err, &sent)
	require.False(t, fallback)
}

func TestBetaIPv6ReadinessCheckedAgainByDialer(t *testing.T) {
	const source = "2001:4860:4860::8888"
	nativeipv6.SetReady(source, true)
	defer nativeipv6.SetReady(source, false)
	var calls atomic.Int32
	p := NewPool(func(ctx context.Context, d *websocket.Dialer, _ string, _ http.Header) (*websocket.Conn, *http.Response, error) {
		calls.Add(1)
		nativeipv6.SetReady(source, false)
		require.Nil(t, d.Proxy, "native source is not an HTTP proxy")
		_, err := d.NetDialContext(ctx, "tcp", "example.invalid:443")
		require.ErrorContains(t, err, "not ready")
		return nil, nil, err
	})
	defer p.Close()
	req, _ := http.NewRequest(http.MethodPost, "https://chatgpt.com/backend-api/codex/responses", strings.NewReader(`{"input":"hello"}`))
	req.Header.Set("Authorization", "Bearer local-test")
	_, handled, err := p.Try(req, "ipv6://["+source+"]", "scope")
	require.NoError(t, err)
	require.False(t, handled, "pre-send HTTP fallback keeps the same resolved IPv6 route")
	require.EqualValues(t, 1, calls.Load())
}

func TestBetaCloseInterruptsActiveRead(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		conn, err := (&websocket.Upgrader{}).Upgrade(w, r, nil)
		if err != nil {
			return
		}
		defer conn.Close()
		_, _, _ = conn.ReadMessage()
		_, _, _ = conn.ReadMessage()
	}))
	defer srv.Close()
	p := testPool(t)
	req, _ := http.NewRequest(http.MethodPost, srv.URL, strings.NewReader(`{"input":"hello"}`))
	req.Header.Set("Authorization", "Bearer local-test")
	resp, handled, err := p.TryWithOptions(req, "", "scope", Options{AllowTarget: true})
	require.NoError(t, err)
	require.True(t, handled)
	done := make(chan error, 1)
	go func() { _, err := io.ReadAll(resp.Body); done <- err }()
	p.Close()
	select {
	case err := <-done:
		var sent *SentError
		require.ErrorAs(t, err, &sent)
	case <-time.After(time.Second):
		t.Fatal("active WS read did not exit after pool close")
	}
}

func TestBetaPoolBudgetAndCloseBeforeUse(t *testing.T) {
	p, err := NewBetaPoolFromEnv()
	require.NoError(t, err)
	stats := p.Stats()
	require.Equal(t, 4, stats["identity_capacity"])
	require.Equal(t, 16, stats["account_capacity"])
	require.Equal(t, 128, stats["capacity_limit"])
	require.EqualValues(t, 250, stats["wait_limit_ms"])
	require.Zero(t, stats["cold_wait_limit_ms"])
	p.Close()
	p.Close()
	require.True(t, p.Stats()["closed"].(bool))
	req, _ := http.NewRequestWithContext(t.Context(), http.MethodPost, "https://chatgpt.com/backend-api/codex/responses", strings.NewReader(`{"input":"hello"}`))
	req.Header.Set("Authorization", "Bearer local-test")
	start := time.Now()
	_, handled, err := p.Try(req, "", "tenant")
	require.NoError(t, err)
	require.False(t, handled)
	require.Less(t, time.Since(start), time.Second)
}
