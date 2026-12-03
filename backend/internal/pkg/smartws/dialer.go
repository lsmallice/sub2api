package smartws

import (
	"crypto/tls"
	"net"
	"time"

	"github.com/gorilla/websocket"
)

// poolTLSSessionCache is shared by every pool in the process. Each fresh
// upstream WebSocket otherwise pays a full TLS handshake on top of the proxy
// hop; session resumption removes that round trip on reconnects. The cache is
// keyed by server name, so direct and proxied traffic can share it.
var poolTLSSessionCache = tls.NewLRUClientSessionCache(256)

// newPoolTLSConfig returns a fresh config that shares the process-wide session
// cache. A fresh value per caller keeps per-dial overrides (tests, TLS
// fingerprint profiles) from mutating the shared cache.
func newPoolTLSConfig() *tls.Config {
	return &tls.Config{ClientSessionCache: poolTLSSessionCache}
}

// tlsSessionResumed reports whether this upstream socket continued a cached TLS
// session instead of completing a full handshake. Sockets supplied by a custom
// dial function or without TLS report false.
func tlsSessionResumed(ws *websocket.Conn) bool {
	if ws == nil {
		return false
	}
	conn, ok := ws.UnderlyingConn().(*tls.Conn)
	return ok && conn.ConnectionState().DidResume
}

// Ported with the pool from King 1303d031. Only the first hop is probed on
// proxied routes; native IPv6 retains the main site's readiness-aware dialer.
func newUpstreamDialer(timeout time.Duration) *net.Dialer {
	return &net.Dialer{
		Timeout:         timeout,
		KeepAliveConfig: net.KeepAliveConfig{Enable: true, Idle: 15 * time.Second, Interval: 5 * time.Second, Count: 3},
		Control:         upstreamDialControl,
	}
}
