// Package smartws optionally adapts complete Responses HTTP requests to upstream
// WebSocket messages. It never owns account selection or retries a dispatched request.
package smartws

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/gorilla/websocket"

	"github.com/Wei-Shaw/sub2api/internal/pkg/nativeipv6"
)

// SentError means a generation may have reached upstream. Callers must not replay
// this request merely because no response bytes have reached the client yet.
type SentError struct {
	Err error
	// TransportFailure distinguishes a dropped connection from a protocol,
	// policy or frame-limit failure. It does not authorize replay by itself.
	TransportFailure bool
	// Diagnostic fields contain fixed categories and numeric close codes only.
	// Never retain upstream close text, payloads, or credential-bearing URLs.
	Reason    string
	CloseCode int
}

func (e *SentError) Error() string     { return "smart WS request possibly dispatched: " + e.Err.Error() }
func (e *SentError) Unwrap() error     { return e.Err }
func (e *SentError) RequestSent() bool { return true }

func isTransportFailure(err error) bool {
	var closeErr *websocket.CloseError
	if errors.As(err, &closeErr) {
		switch closeErr.Code {
		case 1000, 1001, 1006, 1011, 1012, 1013:
			return true
		default:
			return false
		}
	}
	var networkErr net.Error
	return errors.Is(err, io.EOF) || errors.Is(err, io.ErrUnexpectedEOF) || errors.As(err, &networkErr)
}

// Keep King's 16 MiB request ceiling. Check both original body and encoded
// wire message; this local bound is not an upstream capacity guarantee.
const maxRequestBytes = 16 << 20
const maxFrameBytes = 16 << 20
const maxNegativeEntries = 256

// Options is supplied by the trusted gateway after account policy and URL validation.
type Options struct {
	OnHandshake func(int, http.Header, []byte, error, time.Duration)
	// Called only for a safe HTTP fallback, after releasing the pool lock.
	OnFallback  func(FallbackInfo)
	AllowTarget bool
	OnDispatch  func()
	OnEvent     func(payload []byte, controlWithWork bool)
	// An uncertain tail may veto a retry, but is never passed as usage evidence.
	OnFailure     func(first, tail []byte, uncertainTail bool) []byte
	WireMessage   []byte
	ReadTimeout   time.Duration
	MaxFrameBytes int64
	// Hosted search must be declared by the first create on subscription sockets.
	RequireWebSearch bool
	DisableReuse     bool
	// The gateway's validated first-hop dialer preserves its outbound policy.
	NetDialContext func(context.Context, string, string) (net.Conn, error)
}

type poolConfig struct {
	capacity, perKey                            int
	adaptive                                    bool
	perAccount, hardCapacity                    int
	wait, coldWait                              time.Duration
	maxWaiters, accountWaiters, maxWaitingBytes int
	idle, lifetime, handshake, write            time.Duration
	allowed                                     func(*url.URL) bool
	dialer                                      *websocket.Dialer
	dial                                        DialFunc
	dialConcurrent, dialBurst                   int
	dialRate                                    float64
	dialBackoff, dialBackoffMax                 time.Duration
}

// Pool has bounded, exclusive leases; saturation falls back before dispatch.
type Pool struct {
	mu                    sync.Mutex
	config                poolConfig
	connections           map[*connection]struct{}
	accounts              map[string]*accountState
	changed               chan struct{}
	waiting, waitingBytes int
	opening, active       int
	openingKeys           map[string]int
	negative              map[string]time.Time
	dials                 map[string]*dialState
	handshakes            []handshakeDiagnostic
	counters              map[string]uint64
	closed                bool
	stop                  chan struct{}
	closeOnce             sync.Once
}
type connection struct {
	pool           *Pool
	ws             *websocket.Conn
	key            string
	capabilityKey  string
	accountKey     string
	reusable       bool
	webSearch      bool // immutable capability established by the first create
	created, used  time.Time
	active         *lease
	lastResponseID string
	closeOnce      sync.Once
}
type lease struct {
	admission        FallbackInfo
	requestBytes     int
	requireWebSearch bool
	onEvent          func(payload []byte, controlWithWork bool)
	onFailure        func(first, tail []byte, uncertainTail bool) []byte
	readTimeout      time.Duration
	events           chan frame
	done             chan struct{}
	once             sync.Once
}
type frame struct {
	data []byte
	err  error
}

// NewPool only permits the existing ChatGPT Codex HTTPS Responses endpoint.
// DialFunc allows a transport factory (and loopback tests) to supply the handshake.
type DialFunc func(context.Context, *websocket.Dialer, string, http.Header) (*websocket.Conn, *http.Response, error)

func NewPool(dial ...DialFunc) *Pool {
	return newPool(defaultPoolConfig(dial...))
}

func defaultPoolConfig(dial ...DialFunc) poolConfig {
	c := poolConfig{capacity: 128, perKey: 64, adaptive: true, perAccount: 256, hardCapacity: 4096,
		wait: 2500 * time.Millisecond, maxWaiters: 256, accountWaiters: 32, maxWaitingBytes: 64 << 20, idle: 300 * time.Second,
		lifetime: 20 * time.Minute, handshake: 5 * time.Second, write: 60 * time.Second, allowed: productionTarget,
		dialer: &websocket.Dialer{HandshakeTimeout: 5 * time.Second, EnableCompression: false,
			ReadBufferSize: 16 << 10, WriteBufferSize: 16 << 10,
			TLSClientConfig: newPoolTLSConfig(),
			NetDialContext:  newUpstreamDialer(5 * time.Second).DialContext}}
	if len(dial) > 0 {
		c.dial = dial[0]
	}
	return c
}
func newPool(c poolConfig) *Pool {
	configureDialAdmission(&c)
	p := &Pool{config: c, connections: make(map[*connection]struct{}), openingKeys: make(map[string]int),
		accounts: make(map[string]*accountState), changed: make(chan struct{}),
		negative: make(map[string]time.Time), dials: make(map[string]*dialState), counters: make(map[string]uint64), stop: make(chan struct{})}
	go p.sweep()
	return p
}
func productionTarget(u *url.URL) bool {
	return u != nil && u.Scheme == "https" && strings.EqualFold(u.Hostname(), "chatgpt.com") &&
		(u.Port() == "" || u.Port() == "443") && u.User == nil && u.Fragment == "" &&
		u.Path == "/backend-api/codex/responses"
}
func (p *Pool) count(name string) { p.mu.Lock(); p.counters[name]++; p.mu.Unlock() }
func (p *Pool) Stats() map[string]any {
	p.mu.Lock()
	defer p.mu.Unlock()
	capacity, accounts := p.capacityLocked(time.Now())
	idle := 0
	for c := range p.connections {
		if c.active == nil {
			idle++
		}
	}
	result := map[string]any{"connections": len(p.connections), "connecting": p.opening,
		"active": p.active, "capacity": capacity, "closed": p.closed,
		"account_count": accounts, "account_capacity": p.config.perAccount,
		"identity_capacity": p.config.perKey, "capacity_limit": p.config.hardCapacity,
		"idle": idle, "waiting": p.waiting, "waiting_bytes": p.waitingBytes,
		"wait_limit_ms": p.config.wait.Milliseconds(), "wait_limit": p.config.maxWaiters,
		"cold_wait_limit_ms": p.config.coldWait.Milliseconds(),
		"write_timeout_ms":   p.config.write.Milliseconds(),
		"wait_account_limit": p.config.accountWaiters, "wait_bytes_limit": p.config.maxWaitingBytes,
		"request_limit_bytes": maxRequestBytes, "frame_limit_bytes": maxFrameBytes,
		"idle_timeout_seconds":        p.config.idle.Seconds(),
		"connection_lifetime_seconds": p.config.lifetime.Seconds()}
	result["dial_concurrency_per_capability"] = p.config.dialConcurrent
	result["dial_rate_per_second"] = p.config.dialRate
	result["dial_burst"] = p.config.dialBurst
	result["dial_capabilities"] = len(p.dials)
	result["handshake_diagnostics"] = append([]handshakeDiagnostic(nil), p.handshakes...)
	for k, v := range p.counters {
		result[k] = v
	}
	return result
}
func (p *Pool) Close() {
	p.closeOnce.Do(func() {
		p.mu.Lock()
		p.closed = true
		close(p.stop)
		p.signalLocked()
		all := make([]*connection, 0, len(p.connections))
		for c := range p.connections {
			all = append(all, c)
		}
		p.mu.Unlock()
		for _, c := range all {
			c.discard()
		}
	})
}
func (p *Pool) sweep() {
	timer := time.NewTicker(5 * time.Second)
	defer timer.Stop()
	for {
		select {
		case <-p.stop:
			return
		case now := <-timer.C:
			p.expireIdle(now)
		}
	}
}

// Detach expired idle connections while holding the acquisition lock. Closing
// later must never invalidate a lease that became active after the sweep.
func (p *Pool) expireIdle(now time.Time) {
	p.mu.Lock()
	stale := p.expiredIdleLocked(now)
	p.pruneAccountsLocked(now)
	for k, expiry := range p.negative {
		if !expiry.After(now) {
			delete(p.negative, k)
		}
	}
	p.mu.Unlock()
	for _, c := range stale {
		c.discard()
	}
}

func (p *Pool) expired(c *connection, now time.Time) bool {
	return now.Sub(c.used) >= p.config.idle || now.Sub(c.created) >= p.config.lifetime
}
func (c *connection) discard() {
	c.closeOnce.Do(func() {
		c.pool.mu.Lock()
		c.pool.detachLocked(c)
		c.pool.signalLocked()
		c.pool.mu.Unlock()
		_ = c.ws.Close()
	})
}
func newLease() *lease   { return &lease{events: make(chan frame, 1), done: make(chan struct{})} }
func (l *lease) finish() { l.once.Do(func() { close(l.done) }) }

// The sole socket reader is retained while idle. Unsolicited idle frames poison
// the connection instead of becoming the next user's response.
func (c *connection) readLoop() {
	for {
		kind, data, err := c.ws.ReadMessage()
		if err == nil && kind != websocket.TextMessage {
			err = errors.New("non_text_frame")
		}
		if err != nil {
			var closeErr *websocket.CloseError
			if errors.As(err, &closeErr) && (closeErr.Code == 1008 || closeErr.Code == 1009) {
				c.pool.negativeCache(c.capabilityKey)
			}
		}
		c.pool.mu.Lock()
		current := c.active
		// Once an error or unsolicited idle frame is known, make the socket
		// unavailable under the same lock used by acquisition. Closing later
		// must never race a fresh lease onto a known-dead connection.
		if err != nil || current == nil {
			c.pool.detachLocked(c)
			c.pool.signalLocked()
		}
		c.pool.mu.Unlock()
		if current == nil {
			c.discard()
			return
		}
		if err != nil {
			select {
			case current.events <- frame{err: err}:
			case <-current.done:
			}
			c.discard()
			return
		}
		select {
		case current.events <- frame{data: data}:
		case <-current.done:
			// A frame received for a completed lease may not be rerouted to a new one.
			c.discard()
			return
		}
	}
}
func (p *Pool) release(c *connection, l *lease, reuse bool, responseID string) {
	p.mu.Lock()
	if c.active != l {
		p.mu.Unlock()
		return
	}
	c.active = nil
	p.active--
	if responseID != "" {
		c.lastResponseID = responseID
	}
	c.used = time.Now()
	_, present := p.connections[c]
	keep := reuse && c.reusable && present && !p.closed && !p.expired(c, c.used)
	if !keep {
		p.detachLocked(c)
	}
	p.signalLocked()
	p.mu.Unlock()
	l.finish()
	if !keep {
		c.discard()
	}
}
func (p *Pool) negativeCache(key string) {
	p.mu.Lock()
	defer p.mu.Unlock()
	now := time.Now()
	for k, t := range p.negative {
		if !t.After(now) {
			delete(p.negative, k)
		}
	}
	if len(p.negative) >= maxNegativeEntries {
		var oldestKey string
		var oldest time.Time
		for k, t := range p.negative {
			if oldestKey == "" || t.Before(oldest) {
				oldestKey = k
				oldest = t
			}
		}
		delete(p.negative, oldestKey)
	}
	p.negative[key] = now.Add(60 * time.Second)
}
func digest(parts ...string) string {
	h := sha256.New()
	for _, part := range parts {
		_, _ = fmt.Fprintf(h, "%d:", len(part))
		_, _ = io.WriteString(h, part)
	}
	return hex.EncodeToString(h.Sum(nil))
}
func handshakeHeaders(in http.Header) http.Header {
	out := make(http.Header)
	blocked := map[string]bool{"connection": true, "upgrade": true, "host": true, "content-length": true,
		"transfer-encoding": true, "content-type": true, "accept": true, "accept-encoding": true,
		"proxy-authorization": true, "proxy-connection": true, "keep-alive": true, "trailer": true, "te": true}
	for _, line := range in.Values("Connection") {
		for _, name := range strings.Split(line, ",") {
			blocked[strings.ToLower(strings.TrimSpace(name))] = true
		}
	}
	for name, values := range in {
		lower := strings.ToLower(name)
		if blocked[lower] || strings.HasPrefix(lower, "sec-websocket-") {
			continue
		}
		for _, v := range values {
			out.Add(name, v)
		}
	}
	beta := out.Get("OpenAI-Beta")
	if !strings.Contains(beta, "responses_websockets=") {
		if beta != "" {
			beta += ","
		}
		out.Set("OpenAI-Beta", beta+"responses_websockets=2026-02-06")
	}
	return out
}
func headersKey(h http.Header, capability bool) string {
	normalized := make(map[string][]string)
	for k, v := range h {
		lower := strings.ToLower(k)
		if capability && lower != "authorization" && lower != "chatgpt-account-id" && lower != "openai-beta" {
			continue
		}
		normalized[lower] = append(normalized[lower], v...)
	}
	keys := make([]string, 0, len(normalized))
	for k := range normalized {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	var b strings.Builder
	for _, k := range keys {
		fmt.Fprintf(&b, "%d:%s", len(k), k)
		for _, v := range normalized[k] {
			fmt.Fprintf(&b, "%d:%s", len(v), v)
		}
	}
	return b.String()
}
func reliableSession(h http.Header) bool {
	for _, k := range []string{"Session_id", "Session-Id", "Conversation_id", "Conversation-Id"} {
		if strings.TrimSpace(h.Get(k)) != "" {
			return true
		}
	}
	return false
}

// Try leaves req.Body untouched. handled=false guarantees no generation was sent,
// so the caller can invoke its original HTTP/plugin implementation unchanged.
func (p *Pool) Try(req *http.Request, proxyURL, scope string) (*http.Response, bool, error) {
	return p.TryWithOptions(req, proxyURL, scope, Options{})
}

func (p *Pool) TryWithOptions(req *http.Request, proxyURL, scope string, opts Options) (response *http.Response, handled bool, err error) {
	fallback := FallbackInfo{Reason: "ineligible"}
	defer func() {
		if !handled && opts.OnFallback != nil {
			opts.OnFallback(fallback)
		}
	}()
	if p == nil || req == nil || req.Method != http.MethodPost || req.URL == nil ||
		(!p.config.allowed(req.URL) && !opts.AllowTarget) || req.GetBody == nil {
		return nil, false, nil
	}
	if err := req.Context().Err(); err != nil {
		return nil, true, err
	}
	if !strings.HasPrefix(req.Header.Get("Authorization"), "Bearer ") {
		return nil, false, nil
	}
	if req.ContentLength > maxRequestBytes {
		fallback.Reason = "request_too_large"
		p.count("request_too_large")
		return nil, false, nil
	}
	var message []byte
	if len(opts.WireMessage) > 0 {
		// PrepareMessage already validated and encoded this frame. Reading the
		// body back here would copy and decode a 16 MiB request a second time,
		// so the pool trusts the gateway's prepared frame and only bounds it.
		message = opts.WireMessage
	} else {
		copyBody, err := req.GetBody()
		if err != nil {
			return nil, false, nil
		}
		data, readErr := io.ReadAll(io.LimitReader(copyBody, maxRequestBytes+1))
		_ = copyBody.Close()
		if len(data) > maxRequestBytes {
			fallback.Reason = "request_too_large"
			p.count("request_too_large")
			return nil, false, nil
		}
		if readErr != nil {
			p.count("ineligible")
			return nil, false, nil
		}
		var ok bool
		message, ok = PrepareMessage(data)
		if !ok {
			p.count("ineligible")
			return nil, false, nil
		}
	}
	if len(message) > maxRequestBytes {
		fallback.Reason = "request_too_large"
		p.count("request_too_large")
		return nil, false, nil
	}
	dialer := *p.config.dialer
	if opts.NetDialContext != nil {
		dialer.NetDialContext = opts.NetDialContext
	}
	proxyURL = strings.TrimSpace(proxyURL)
	if proxyURL != "" {
		proxy, parseErr := url.Parse(proxyURL)
		if parseErr == nil && proxy.Scheme == nativeipv6.Scheme {
			source, sourceErr := nativeipv6.ParseSource(proxy)
			if sourceErr != nil {
				return nil, true, sourceErr
			}
			// Check before leasing an existing socket as well as at dial time.
			if !nativeipv6.IsReady(source.String()) {
				return nil, true, errors.New("Ipv6 source is not ready on this instance")
			}
			dialer.NetDialContext, err = nativeipv6.Dialer(proxy)
			if err != nil {
				return nil, true, err
			}
			dialer.Proxy = nil
		} else {
			if parseErr != nil || proxy.Hostname() == "" || (proxy.Scheme != "http" && proxy.Scheme != "socks5" && proxy.Scheme != "socks5h") ||
				proxy.Fragment != "" || proxy.RawQuery != "" || (proxy.Path != "" && proxy.Path != "/") {
				fallback.Reason = "unsupported_proxy"
				p.count("unsupported_proxy")
				return nil, false, nil
			}
			if proxy.Scheme == "socks5h" {
				proxy.Scheme = "socks5"
			}
			dialer.Proxy = http.ProxyURL(proxy)
		}
	} else {
		dialer.Proxy = nil
	}
	headers := handshakeHeaders(req.Header)
	u := *req.URL
	if u.Scheme == "https" {
		u.Scheme = "wss"
	} else {
		u.Scheme = "ws"
	}
	frameLimit := opts.MaxFrameBytes
	if frameLimit <= 0 {
		frameLimit = maxFrameBytes
	}
	key := digest(u.String(), proxyURL, scope, headersKey(headers, false), fmt.Sprint(frameLimit))
	capabilityKey := digest(u.String(), proxyURL, headersKey(headers, true))
	accountKey := accountAdmissionKey(&u, headers)
	reusable := !opts.DisableReuse && strings.TrimSpace(scope) != "" && (opts.AllowTarget || reliableSession(headers))
	var c *connection
	var permit *dialPermit
	responseHeaders := make(http.Header)
	l := newLease()
	l.requestBytes = len(message)
	l.requireWebSearch = opts.RequireWebSearch
	l.onEvent = opts.OnEvent
	l.onFailure = opts.OnFailure
	l.readTimeout = opts.ReadTimeout
	c, permit, err = p.acquire(req.Context(), key, capabilityKey, accountKey, reusable, l)
	fallback = l.admission
	if err != nil {
		return nil, true, err
	}
	if c == nil && permit == nil {
		return nil, false, nil
	}
	if c == nil {
		dialStarted := time.Now()
		dialCtx, cancel := context.WithTimeout(req.Context(), p.config.handshake)
		var ws *websocket.Conn
		var resp *http.Response
		var dialErr error
		if p.config.dial != nil {
			ws, resp, dialErr = p.config.dial(dialCtx, &dialer, u.String(), headers)
		} else {
			ws, resp, dialErr = dialer.DialContext(dialCtx, u.String(), headers)
		}
		cancel()
		if dialErr != nil {
			sample, complete := sampleHandshakeBody(resp)
			if opts.OnHandshake != nil {
				status := 0
				var h http.Header
				if resp != nil {
					status = resp.StatusCode
					h = resp.Header
				}
				opts.OnHandshake(status, h, sample, dialErr, time.Since(dialStarted))
			}
			outcome := "connect_error"
			if resp != nil && resp.StatusCode != http.StatusSwitchingProtocols {
				outcome = "http_error"
				switch resp.StatusCode {
				case 404, 405, 426, 501:
					outcome = "unsupported"
				}
				if resp.StatusCode == 403 && complete && len(sample) == 0 {
					outcome = "blank_403"
				}
			}
			p.recordHandshake(key, capabilityKey, headers, resp, sample, complete, outcome)
			p.mu.Lock()
			p.finishDialLocked(permit, outcome, time.Now())
			p.finishOpeningLocked(key, accountKey)
			p.mu.Unlock()
			if ws != nil {
				_ = ws.Close()
			}
			if req.Context().Err() != nil {
				if resp != nil && resp.Body != nil {
					_ = resp.Body.Close()
				}
				return nil, true, req.Context().Err()
			}
			if outcome == "blank_403" {
				fallback.Reason = "blank_403_fallback"
				if resp.Body != nil {
					_ = resp.Body.Close()
				}
				p.count("blank_403_fallback")
				return nil, false, nil
			}
			if resp != nil && resp.StatusCode != http.StatusSwitchingProtocols {
				switch resp.StatusCode {
				case 404, 405, 426, 501:
					fallback.Reason = "unsupported_handshake"
					if resp.Body != nil {
						_ = resp.Body.Close()
					}
					p.negativeCache(capabilityKey)
					p.count("unsupported_handshake")
					return nil, false, nil
				default:
					p.count("handshake_http_error")
					resp.Request = req
					if resp.Body == nil {
						resp.Body = http.NoBody
					}
					return resp, true, nil
				}
			}
			if resp != nil && resp.Body != nil {
				_ = resp.Body.Close()
			}
			p.count("connect_fallback")
			fallback.Reason = "connect_fallback"
			return nil, false, nil
		}
		if opts.OnHandshake != nil {
			opts.OnHandshake(101, resp.Header, nil, nil, time.Since(dialStarted))
		}
		responseHeaders = handshakeResponseHeaders(resp)
		ws.SetReadLimit(frameLimit)
		c = &connection{pool: p, ws: ws, key: key, capabilityKey: capabilityKey, accountKey: accountKey, reusable: reusable, webSearch: opts.RequireWebSearch, created: time.Now(), used: time.Now(), active: l}
		resumed := tlsSessionResumed(ws)
		p.mu.Lock()
		p.finishDialLocked(permit, "success", time.Now())
		p.finishOpeningLocked(key, accountKey)
		if p.closed {
			fallback.Reason = "pool_closed"
			p.mu.Unlock()
			_ = ws.Close()
			return nil, false, nil
		}
		p.connections[c] = struct{}{}
		p.accounts[accountKey].sockets++
		p.active++
		p.counters["opened"]++
		if resumed {
			p.counters["tls_resumed"]++
		}
		p.mu.Unlock()
		go c.readLoop()
	}
	if err := req.Context().Err(); err != nil {
		p.release(c, l, false, "")
		return nil, true, err
	}
	// The handshake budget bounds connection setup, not a governed body that can
	// legitimately reach 16 MiB. A separate write budget keeps a healthy upload
	// from failing on any link slower than roughly 3 MB/s.
	deadline := time.Now().Add(p.config.write)
	if requested, exists := req.Context().Deadline(); exists && requested.Before(deadline) {
		deadline = requested
	}
	_ = c.ws.SetWriteDeadline(deadline)
	// Cancellation also interrupts an in-progress write, not just later reads.
	stopWriteCancel := context.AfterFunc(req.Context(), func() { _ = c.ws.Close() })
	defer stopWriteCancel()
	// Dispatch begins here. Even a partial/failed write is not safely replayable.
	if opts.OnDispatch != nil {
		opts.OnDispatch()
	}
	err = c.ws.WriteMessage(websocket.TextMessage, message)
	_ = c.ws.SetWriteDeadline(time.Time{})
	if err != nil {
		p.count("dispatch_uncertain")
		p.release(c, l, false, "")
		return nil, true, &SentError{Err: errors.New("upstream write interrupted"), TransportFailure: isTransportFailure(err)}
	}
	p.count("dispatched")
	body := newEventBody(req.Context(), p, c, l)
	responseHeaders.Set("Content-Type", "text/event-stream")
	responseHeaders.Set("X-Sub2-Upstream-Transport", "websocket")
	if permit == nil {
		responseHeaders.Set("X-Sub2-WS-Reused", "true")
	}
	return &http.Response{StatusCode: 200, Status: "200 OK", Proto: "HTTP/1.1", ProtoMajor: 1, ProtoMinor: 1,
		Header: responseHeaders,
		Body:   body, ContentLength: -1, Request: req}, true, nil
}

// validateJSON rejects duplicate keys at every nesting level and excessive
// nesting. The ordinary decoder alone silently accepts duplicate object keys.
func validateJSON(data []byte) error {
	decoder := json.NewDecoder(bytes.NewReader(data))
	decoder.UseNumber()
	// Duplicate-key tracking reuses one set per nesting level. At most one
	// object per depth is open at a time, so clearing on entry is enough; a
	// fresh map per object dominated the allocation profile of a large request.
	sets := make([]map[string]bool, 0, 8)
	var walk func(int) error
	walk = func(depth int) error {
		if depth > 128 {
			return errors.New("JSON nesting limit")
		}
		token, err := decoder.Token()
		if err != nil {
			return err
		}
		if delim, ok := token.(json.Delim); ok {
			switch delim {
			case '{':
				for len(sets) <= depth {
					sets = append(sets, make(map[string]bool, 8))
				}
				seen := sets[depth]
				clear(seen)
				for decoder.More() {
					key, err := decoder.Token()
					if err != nil {
						return err
					}
					s, ok := key.(string)
					if !ok || seen[s] {
						return errors.New("duplicate JSON field")
					}
					seen[s] = true
					if err := walk(depth + 1); err != nil {
						return err
					}
				}
				end, err := decoder.Token()
				if err != nil || end != json.Delim('}') {
					return errors.New("invalid object")
				}
			case '[':
				for decoder.More() {
					if err := walk(depth + 1); err != nil {
						return err
					}
				}
				end, err := decoder.Token()
				if err != nil || end != json.Delim(']') {
					return errors.New("invalid array")
				}
			default:
				return errors.New("unexpected delimiter")
			}
		}
		return nil
	}
	if err := walk(0); err != nil {
		return err
	}
	_, err := decoder.Token()
	if err != io.EOF {
		return errors.New("trailing JSON")
	}
	return nil
}

// PrepareMessage validates a client Responses request and returns the single
// `response.create` frame sent upstream. Callers that already hold the body
// should prepare it once and pass Options.WireMessage, so the pool never reads
// and decodes the same request a second time.
func PrepareMessage(data []byte) ([]byte, bool) {
	if validateJSON(data) != nil {
		return nil, false
	}
	members, ok := topLevelMembers(data)
	if !ok {
		return nil, false
	}
	kept := make([]topMemberSpan, 0, len(members))
	for _, member := range members {
		switch member.key {
		case "stream":
			if value := bytes.TrimSpace(member.value); !bytes.Equal(value, trueLiteral) && !bytes.Equal(value, falseLiteral) {
				return nil, false
			}
		case "background":
			if value := bytes.TrimSpace(member.value); !bytes.Equal(value, falseLiteral) && !bytes.Equal(value, nullLiteral) {
				return nil, false
			}
		case "previous_response_id", "conversation":
			if !bytes.Equal(bytes.TrimSpace(member.value), nullLiteral) {
				return nil, false
			}
			// Explicit null carries no server-side continuation; full input is intact.
		case "type", "stream_id":
			return nil, false
		case "metadata":
			var metadata map[string]json.RawMessage
			if json.Unmarshal(member.value, &metadata) == nil {
				if _, exists := metadata["previous_response_id"]; exists {
					return nil, false
				}
				if _, exists := metadata["conversation"]; exists {
					return nil, false
				}
			}
			kept = append(kept, member)
		default:
			kept = append(kept, member)
		}
	}
	// A WebSocket frame is JSON, never embedded HTML. Values are copied verbatim,
	// so <, > and & are never re-escaped and every kept value keeps its exact
	// bytes. This is the single copy of the request: the members above were
	// located by scanning, not decoded into a map and re-encoded.
	frame := make([]byte, 0, len(data)+32)
	frame = append(frame, '{')
	for i, member := range kept {
		if i > 0 {
			frame = append(frame, ',')
		}
		frame = append(frame, member.rawKey...)
		frame = append(frame, ':')
		frame = append(frame, member.value...)
	}
	if len(kept) > 0 {
		frame = append(frame, ',')
	}
	frame = append(frame, `"type":"response.create"`...)
	frame = append(frame, '}')
	return frame, true
}

var (
	trueLiteral  = []byte("true")
	falseLiteral = []byte("false")
	nullLiteral  = []byte("null")
)

// topMemberSpan is one top-level member of a JSON object, expressed as byte
// ranges into the original body. Nothing is decoded or copied.
type topMemberSpan struct {
	key    string // unescaped, for policy checks
	rawKey []byte // original key token, including quotes
	value  []byte // original value bytes
}

// topLevelMembers splits a validated JSON object into its top-level members.
// validateJSON already proved the document is one well-formed value with no
// duplicate keys, so this only has to track strings and nesting; every failure
// path below is defensive.
func topLevelMembers(data []byte) ([]topMemberSpan, bool) {
	i := skipJSONSpace(data, 0)
	if i >= len(data) || data[i] != '{' {
		return nil, false
	}
	i++
	members := make([]topMemberSpan, 0, 16)
	for {
		i = skipJSONSpace(data, i)
		if i >= len(data) {
			return nil, false
		}
		if data[i] == '}' {
			i++
			break
		}
		if data[i] != '"' {
			return nil, false
		}
		keyEnd, ok := scanJSONString(data, i)
		if !ok {
			return nil, false
		}
		rawKey := data[i:keyEnd]
		var key string
		if json.Unmarshal(rawKey, &key) != nil {
			return nil, false
		}
		i = skipJSONSpace(data, keyEnd)
		if i >= len(data) || data[i] != ':' {
			return nil, false
		}
		i = skipJSONSpace(data, i+1)
		valueEnd, ok := skipJSONValue(data, i, 0)
		if !ok {
			return nil, false
		}
		members = append(members, topMemberSpan{key: key, rawKey: rawKey, value: data[i:valueEnd]})
		i = skipJSONSpace(data, valueEnd)
		if i < len(data) && data[i] == ',' {
			i++
			continue
		}
		if i < len(data) && data[i] == '}' {
			i++
			break
		}
		return nil, false
	}
	if skipJSONSpace(data, i) != len(data) {
		return nil, false
	}
	return members, true
}

func isJSONSpace(b byte) bool {
	return b == ' ' || b == '\t' || b == '\n' || b == '\r'
}

func skipJSONSpace(data []byte, i int) int {
	for i < len(data) && isJSONSpace(data[i]) {
		i++
	}
	return i
}

// scanJSONString returns the offset just past the closing quote.
func scanJSONString(data []byte, i int) (int, bool) {
	for i++; i < len(data); i++ {
		switch data[i] {
		case '\\':
			i++
		case '"':
			return i + 1, true
		}
	}
	return 0, false
}

// skipJSONValue returns the offset just past one value.
func skipJSONValue(data []byte, i, depth int) (int, bool) {
	if depth > 128 {
		return 0, false
	}
	i = skipJSONSpace(data, i)
	if i >= len(data) {
		return 0, false
	}
	switch data[i] {
	case '"':
		return scanJSONString(data, i)
	case '{':
		i++
		for {
			i = skipJSONSpace(data, i)
			if i >= len(data) {
				return 0, false
			}
			if data[i] == '}' {
				return i + 1, true
			}
			keyEnd, ok := scanJSONString(data, i)
			if !ok {
				return 0, false
			}
			i = skipJSONSpace(data, keyEnd)
			if i >= len(data) || data[i] != ':' {
				return 0, false
			}
			valueEnd, ok := skipJSONValue(data, i+1, depth+1)
			if !ok {
				return 0, false
			}
			i = skipJSONSpace(data, valueEnd)
			if i < len(data) && data[i] == ',' {
				i++
				continue
			}
			if i < len(data) && data[i] == '}' {
				return i + 1, true
			}
			return 0, false
		}
	case '[':
		i++
		for {
			i = skipJSONSpace(data, i)
			if i >= len(data) {
				return 0, false
			}
			if data[i] == ']' {
				return i + 1, true
			}
			valueEnd, ok := skipJSONValue(data, i, depth+1)
			if !ok {
				return 0, false
			}
			i = skipJSONSpace(data, valueEnd)
			if i < len(data) && data[i] == ',' {
				i++
				continue
			}
			if i < len(data) && data[i] == ']' {
				return i + 1, true
			}
			return 0, false
		}
	default:
		start := i
		for i < len(data) && !isJSONSpace(data[i]) && data[i] != ',' && data[i] != '}' && data[i] != ']' {
			i++
		}
		if i == start {
			return 0, false
		}
		return i, true
	}
}
