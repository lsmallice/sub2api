package smartws

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/gorilla/websocket"
	"github.com/stretchr/testify/require"
)

// The read deadline bounds a single wait for the next frame, not the lifetime of
// one Read call. A single Read can legitimately wait for several frames when it
// drains stale control frames from a reused socket; as long as no individual gap
// exceeds ReadTimeout the response must survive, even when the total exceeds it.
func TestReadTimeoutAppliesPerFrameNotPerRead(t *testing.T) {
	const timeout = 300 * time.Millisecond
	const gap = 150 * time.Millisecond
	const stale = 5 // five gaps, i.e. 750ms of waiting, against a 300ms deadline
	const prior = `{"type":"response.completed","response":{"id":"resp_prior","status":"completed"}}`
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		ws, err := (&websocket.Upgrader{}).Upgrade(w, r, nil)
		if err != nil {
			return
		}
		defer func() { _ = ws.Close() }()
		if _, _, err := ws.ReadMessage(); err != nil {
			return
		}
		if ws.WriteMessage(websocket.TextMessage, []byte(prior)) != nil {
			return
		}
		if _, _, err := ws.ReadMessage(); err != nil {
			return
		}
		for i := 0; i < stale; i++ {
			time.Sleep(gap)
			if ws.WriteMessage(websocket.TextMessage, []byte(`{"type":"keepalive","response_id":"resp_prior"}`)) != nil {
				return
			}
		}
		if ws.WriteMessage(websocket.TextMessage, []byte(`{"type":"response.created","response":{"id":"resp_new"}}`)) != nil {
			return
		}
		if ws.WriteMessage(websocket.TextMessage, []byte(`{"type":"response.completed","response":{"id":"resp_new","status":"completed"}}`)) != nil {
			return
		}
		_, _, _ = ws.ReadMessage()
	}))
	defer srv.Close()
	p := testPool(t)
	for n := 0; n < 2; n++ {
		req, err := http.NewRequest(http.MethodPost, srv.URL, strings.NewReader(`{"model":"test","input":"hello"}`))
		require.NoError(t, err)
		req.Header.Set("Session-Id", "scope")
		req.Header.Set("Authorization", "Bearer local-test")
		r, handled, err := p.TryWithOptions(req, "", "scope", Options{AllowTarget: true, ReadTimeout: timeout})
		require.True(t, handled)
		require.NoError(t, err)
		require.NotNil(t, r)
		data, readErr := io.ReadAll(r.Body)
		require.NoError(t, r.Body.Close())
		require.NoError(t, readErr)
		require.Contains(t, string(data), "response.completed")
		if n == 1 {
			require.Equal(t, "true", r.Header.Get("X-Sub2-WS-Reused"))
			require.Contains(t, string(data), "resp_new")
			require.EqualValues(t, stale, p.Stats()["stale_frame_ignored"])
		}
	}
}

// A silent upstream is still bounded: the per-frame deadline must not turn into
// "wait forever".
func TestReadTimeoutStillFailsOnSilentUpstream(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		ws, err := (&websocket.Upgrader{}).Upgrade(w, r, nil)
		if err != nil {
			return
		}
		defer func() { _ = ws.Close() }()
		if _, _, err := ws.ReadMessage(); err != nil {
			return
		}
		if ws.WriteMessage(websocket.TextMessage, []byte(`{"type":"response.created","response":{"id":"resp_stall"}}`)) != nil {
			return
		}
		_, _, _ = ws.ReadMessage()
	}))
	defer server.Close()
	pool := testPool(t)
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, server.URL, strings.NewReader(`{"model":"test","stream":true,"input":"hello"}`))
	require.NoError(t, err)
	req.Header.Set("Authorization", "Bearer local-test")
	resp, handled, err := pool.TryWithOptions(req, "", "read-timeout-stall", Options{AllowTarget: true, ReadTimeout: 200 * time.Millisecond})
	require.NoError(t, err)
	require.True(t, handled)
	require.NotNil(t, resp)
	defer func() { _ = resp.Body.Close() }()
	_, err = io.ReadAll(resp.Body)
	var sent *SentError
	require.ErrorAs(t, err, &sent)
	require.Equal(t, "read_timeout", sent.Reason)
	require.True(t, sent.TransportFailure)
}
