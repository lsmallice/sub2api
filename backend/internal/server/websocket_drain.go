package server

import (
	"bufio"
	"context"
	"errors"
	"net"
	"net/http"
	"sync"

	"github.com/gorilla/websocket"
)

// WebSocketDrain owns hijacked client sockets, which net/http does not await.
// It does not change routing or replay requests. Existing sessions may finish
// naturally until the same process-wide shutdown deadline used by HTTP/SSE.
type WebSocketDrain struct {
	mu       sync.Mutex
	draining bool
	forced   bool
	done     chan struct{}
	closed   bool
	sessions map[*drainingWebSocket]struct{}
}

func NewWebSocketDrain() *WebSocketDrain {
	return &WebSocketDrain{done: make(chan struct{}), sessions: make(map[*drainingWebSocket]struct{})}
}

type drainingWebSocket struct {
	owner       *WebSocketDrain
	cancel      context.CancelFunc
	conn        net.Conn // state below is guarded by owner.mu
	hijacked    bool
	handlerDone bool
	connClosed  bool
	once        sync.Once
}

func (s *drainingWebSocket) release() {
	s.once.Do(func() {
		s.cancel()
		s.owner.mu.Lock()
		defer s.owner.mu.Unlock()
		delete(s.owner.sessions, s)
		s.owner.completeLocked()
	})
}

func (d *WebSocketDrain) completeLocked() {
	if d.draining && len(d.sessions) == 0 && !d.closed {
		close(d.done)
		d.closed = true
	}
}

func (d *WebSocketDrain) Wrap(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !websocket.IsWebSocketUpgrade(r) {
			next.ServeHTTP(w, r)
			return
		}
		ctx, cancel := context.WithCancel(r.Context())
		session := &drainingWebSocket{owner: d, cancel: cancel}
		d.mu.Lock()
		if d.draining {
			d.mu.Unlock()
			cancel()
			w.Header().Set("Retry-After", "1")
			http.Error(w, "Server is draining; reconnect to an active instance", http.StatusServiceUnavailable)
			return
		}
		d.sessions[session] = struct{}{}
		d.mu.Unlock()
		defer func() {
			d.mu.Lock()
			session.handlerDone = true
			complete := !session.hijacked || session.connClosed
			d.mu.Unlock()
			if complete {
				session.release()
			}
		}()
		next.ServeHTTP(&drainingWebSocketWriter{ResponseWriter: w, session: session}, r.WithContext(ctx))
	})
}

func (d *WebSocketDrain) Begin() {
	d.mu.Lock()
	defer d.mu.Unlock()
	d.draining = true
	d.completeLocked()
}

func (d *WebSocketDrain) Wait(ctx context.Context) error {
	d.Begin()
	select {
	case <-d.done:
		return nil
	case <-ctx.Done():
		d.mu.Lock()
		d.forced = true
		sessions := make([]*drainingWebSocket, 0, len(d.sessions))
		connections := make([]net.Conn, 0, len(d.sessions))
		for session := range d.sessions {
			sessions = append(sessions, session)
			if session.conn != nil {
				connections = append(connections, session.conn)
			}
		}
		d.mu.Unlock()
		for _, session := range sessions {
			session.cancel()
		}
		for _, conn := range connections {
			_ = conn.Close()
		}
		return ctx.Err()
	}
}

type drainingWebSocketWriter struct {
	http.ResponseWriter
	session *drainingWebSocket
}

func (w *drainingWebSocketWriter) Unwrap() http.ResponseWriter { return w.ResponseWriter }

func (w *drainingWebSocketWriter) Hijack() (net.Conn, *bufio.ReadWriter, error) {
	hijacker, ok := w.ResponseWriter.(http.Hijacker)
	if !ok {
		return nil, nil, errors.New("WebSocket transport does not support hijacking")
	}
	conn, rw, err := hijacker.Hijack()
	if err != nil {
		return nil, nil, err
	}
	tracked := &drainingWebSocketConn{Conn: conn, session: w.session}
	d := w.session.owner
	d.mu.Lock()
	w.session.hijacked, w.session.conn = true, tracked
	forced := d.forced
	d.mu.Unlock()
	if forced {
		_ = tracked.Close()
		return nil, nil, context.Canceled
	}
	return tracked, rw, nil
}

func (w *drainingWebSocketWriter) Flush() {
	if flusher, ok := w.ResponseWriter.(http.Flusher); ok {
		flusher.Flush()
	}
}

func (w *drainingWebSocketWriter) CloseNotify() <-chan bool {
	if notifier, ok := w.ResponseWriter.(http.CloseNotifier); ok {
		return notifier.CloseNotify()
	}
	return nil
}

type drainingWebSocketConn struct {
	net.Conn
	session *drainingWebSocket
}

func (c *drainingWebSocketConn) Close() error {
	err := c.Conn.Close()
	c.session.cancel()
	d := c.session.owner
	d.mu.Lock()
	c.session.connClosed = true
	complete := c.session.handlerDone
	d.mu.Unlock()
	if complete {
		c.session.release()
	}
	return err
}
