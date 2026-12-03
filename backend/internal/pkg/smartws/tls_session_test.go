package smartws

import (
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/gorilla/websocket"
	"github.com/stretchr/testify/require"
)

func TestDefaultPoolDialerUsesSharedSessionCache(t *testing.T) {
	cfg := defaultPoolConfig()
	require.NotNil(t, cfg.dialer.TLSClientConfig)
	require.NotNil(t, cfg.dialer.TLSClientConfig.ClientSessionCache)

	first, second := newPoolTLSConfig(), newPoolTLSConfig()
	require.NotSame(t, first, second, "per-dial overrides must not mutate a shared config")
	require.True(t, first.ClientSessionCache == second.ClientSessionCache,
		"every dial must resume against the same process-wide cache")
}

// TestPoolDialerResumesTLSSessions drives the same dialer configuration the pool
// builds: a websocket handshake over TLS where the second connection resumes the
// session established by the first one instead of paying a full handshake.
func TestPoolDialerResumesTLSSessions(t *testing.T) {
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		conn, err := (&websocket.Upgrader{}).Upgrade(w, r, nil)
		if err != nil {
			return
		}
		_ = conn.Close()
	}))
	defer srv.Close()

	cfg := newPoolTLSConfig()
	// Only the local self-signed test certificate is exempt; resumption still
	// uses the cache under test.
	cfg.InsecureSkipVerify = true
	dialer := &websocket.Dialer{
		TLSClientConfig: cfg,
		NetDialContext:  newUpstreamDialer(5 * time.Second).DialContext,
	}
	target := "wss" + strings.TrimPrefix(srv.URL, "https")

	dial := func() bool {
		conn, _, err := dialer.Dial(target, nil)
		require.NoError(t, err)
		resumed := tlsSessionResumed(conn)
		_ = conn.Close()
		return resumed
	}
	require.False(t, dial(), "the first connection has no session to resume")
	require.True(t, dial(), "the second connection must resume the cached session")
}

// TestPoolReportsResumedTLSHandshakes exercises the counter above through the
// pool: two fresh connections to one endpoint, where the second resumes.
func TestPoolReportsResumedTLSHandshakes(t *testing.T) {
	server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		ws, err := (&websocket.Upgrader{}).Upgrade(w, r, nil)
		if err != nil {
			return
		}
		defer func() { _ = ws.Close() }()
		_, _, _ = ws.ReadMessage()
		_ = ws.WriteMessage(websocket.TextMessage, []byte(`{"type":"response.completed","response":{"id":"resp_tls","status":"completed"}}`))
	}))
	defer server.Close()

	c := defaultPoolConfig()
	c.dialer.TLSClientConfig = newPoolTLSConfig()
	// Only the local self-signed test certificate is exempt.
	c.dialer.TLSClientConfig.InsecureSkipVerify = true
	pool := newPool(c)
	defer pool.Close()

	wire := []byte(`{"type":"response.create","input":"hi","model":"test"}`)
	for i := 0; i < 2; i++ {
		req, err := http.NewRequest(http.MethodPost, server.URL, strings.NewReader("{}"))
		require.NoError(t, err)
		req.Header.Set("Authorization", "Bearer local-test")
		resp, handled, err := pool.TryWithOptions(req, "", fmt.Sprintf("tls-scope-%d", i), Options{
			AllowTarget: true, DisableReuse: true, WireMessage: wire, ReadTimeout: 2 * time.Second,
		})
		require.True(t, handled)
		require.NoError(t, err)
		_, _ = io.ReadAll(resp.Body)
		require.NoError(t, resp.Body.Close())
	}

	stats := pool.Stats()
	require.Equal(t, uint64(2), stats["opened"])
	require.Equal(t, uint64(1), stats["tls_resumed"], "the second connection must report a resumed session")
}
