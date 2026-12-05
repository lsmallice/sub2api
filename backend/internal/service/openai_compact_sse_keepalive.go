package service

import (
	"bufio"
	"errors"
	"net"
	"net/http"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/tidwall/gjson"
)

// openAINonSemanticStreamEventNames 列出不构成模型输出的 SSE 事件名：上游
// 一连上就发的限流/元信息、连接级保活，以及网关自己的「快乐首字」前置通知。
// 这类事件的字节可以到达下游，但不是「真实首字」。
var openAINonSemanticStreamEventNames = map[string]struct{}{
	"codex.rate_limits":             {},
	"codex.response.metadata":       {},
	"responsesapi.websocket_timing": {},
	"keepalive":                     {},
	"gateway.status":                {},
	"gateway.status.delta":          {},
}

func isOpenAINonSemanticStreamEvent(name string) bool {
	_, ok := openAINonSemanticStreamEventNames[name]
	return ok
}

// IsOpenAINonSemanticStreamChunk 判断一次下游写入是否只包含元数据事件。
// 这些帧不是模型输出，不能算「真实首字」：上游常在一连上时就发
// codex.rate_limits，若把它当作真实输出，挂起的「快乐首字」前置通知永远
// 来不及写出，用量里的快乐首字就会一直是空的。
//
// 判定必须保守：只要出现白名单之外的事件名、白名单之外的 data 类型、无法
// 解析的行，或整块没有任何事件/数据（纯注释），就按真实输出处理。宁可少写
// 一次前置通知，也不能把后续正文误判成元数据而放进事件流中段。
func IsOpenAINonSemanticStreamChunk(data []byte) bool {
	if len(data) == 0 || len(data) > 16*1024 {
		return false
	}
	text := strings.ReplaceAll(string(data), "\r\n", "\n")
	sawMetadata := false
	for _, block := range strings.Split(text, "\n\n") {
		eventName := ""
		var payload strings.Builder
		hasPayload := false
		hasContent := false
		for _, line := range strings.Split(block, "\n") {
			line = strings.TrimSuffix(line, "\r")
			if line == "" || strings.HasPrefix(line, ":") {
				continue
			}
			hasContent = true
			switch {
			case strings.HasPrefix(line, "event:"):
				eventName = strings.TrimSpace(strings.TrimPrefix(line, "event:"))
			case strings.HasPrefix(line, "data:"):
				if hasPayload {
					payload.WriteByte('\n')
				}
				payload.WriteString(strings.TrimSpace(strings.TrimPrefix(line, "data:")))
				hasPayload = true
			case strings.HasPrefix(line, "id:"), strings.HasPrefix(line, "retry:"):
				// 传输层字段，不改变事件语义。
			default:
				return false
			}
		}
		if !hasContent {
			// 只有注释行的块（心跳）。
			continue
		}
		payloadType := ""
		if hasPayload {
			payloadType = gjson.Get(payload.String(), "type").String()
		}
		if !isOpenAINonSemanticStreamEvent(eventName) && !isOpenAINonSemanticStreamEvent(payloadType) {
			return false
		}
		if eventName == "" && payloadType == "" {
			return false
		}
		sawMetadata = true
	}
	return sawMetadata
}

// openAICompactSSEKeepaliveKey 存放 body-signal compact 请求的下游 SSE 心跳器。
const openAICompactSSEKeepaliveKey = "openai_compact_sse_keepalive"

// openAICompactSSEKeepaliveAccountingKey 存放同一请求内所有心跳器共享的累计
// 注释字节数。/v1/responses 透传路径每次尝试进入流式循环都会新建心跳器并覆盖
// openAICompactSSEKeepaliveKey，而旧实例写出的注释仍留在底层 writer 的 Size
// 里；若只扣除当前实例的字节，failover 后的下一次尝试会把上一次尝试的心跳
// 误判为语义输出，从而放弃换号。
const openAICompactSSEKeepaliveAccountingKey = "openai_compact_sse_keepalive_accounting"

// openAICompactSSEKeepaliveAccounting 是请求级心跳字节计数，跨心跳器实例共享。
type openAICompactSSEKeepaliveAccounting struct {
	bytes atomic.Int64
}

func (a *openAICompactSSEKeepaliveAccounting) add(n int) {
	if a != nil && n > 0 {
		a.bytes.Add(int64(n))
	}
}

func (a *openAICompactSSEKeepaliveAccounting) load() int {
	if a == nil {
		return 0
	}
	return int(a.bytes.Load())
}

// openAICompactSSEKeepalive 在 compact 上游 unary 等待期间向下游写 SSE 注释行
// 心跳。上游 /responses/compact 在模型处理期间不发送任何字节（大上下文可长达
// 数分钟），下游若经过反向代理（Nginx/Cloudflare Tunnel 等），零字节静默会触发
// 代理的空闲/读超时并掐断连接，Codex 只会盲目重连并重复消耗上游 compact
// 配额（#3887）。SSE 注释行在 eventsource 解析层被直接忽略，不会进入客户端
// 事件流。
//
// 首拍延迟一个 interval：绝大多数硬错误（鉴权/参数/限流）在此之前返回，仍走
// 原 JSON+状态码链路（Codex 按 HTTP 状态码重试）；首拍之后状态码固化为 200，
// 后续错误由写回方降级为 response.failed 流内终止事件。
type openAICompactSSEKeepalive struct {
	mu            sync.Mutex
	stoppedAtomic atomic.Bool
	writer        gin.ResponseWriter
	started       bool
	stopped       bool
	// upstreamReady 表示上游已经返回 200 + text/event-stream。只有此时才允许
	// 向下游写心跳：在拿到上游响应头之前就写 200，会把「上游 400」永久固化成
	// 200，下游只能看到「流正常结束」，这是与官方语义不符的。
	upstreamReady bool
	// gateUntilUpstream 为真时，心跳必须等上游返回 200 + SSE 之后才允许写下游。
	// 仅用于 Anthropic 直通路径；compact 路径仍需「先提交 200」的旧行为。
	gateUntilUpstream bool
	// accounting 是本请求所有心跳器已写出的注释字节累计（跨重试/嵌套实例
	// 共享）。心跳不构成语义响应，handler 的"Forward 期间是否已写响应"判定
	// （failover 放弃换号的依据）必须扣除这部分字节，见
	// OpenAICompactKeepaliveAdjustedWrittenSize。
	accounting *openAICompactSSEKeepaliveAccounting
	stop       chan struct{}

	// preludeAt/preludeFrame 是「快乐首字」前置通知。preludeAt 是绝对发送
	// 时刻（按请求首次计算，重试不重掷）；preludeFrame 为空表示本请求不发。
	preludeAt    time.Time
	preludeFrame []byte
	// preludeStart 是请求起始时刻，preludeOnWrite 在前置事件真正写出后收到
	// 「从请求开始到写出」的毫秒数，用量记录据此记录快乐首字。
	preludeStart   time.Time
	preludeOnWrite func(int)
	// preludeSent 标记前置通知已发出或已作废。每请求最多发一次。
	preludeSent bool
	// preludeCancel 在真实输出开始或请求终止时关闭，唤醒挂起的前置通知
	// goroutine；preludeCancelled 是同一事实的加锁版本，供写出侧判定。
	// 前置通知不能跟随心跳的 stop 通道：handler 一设置响应头心跳就会停，
	// 而前置通知要在那之后才写出（见 TestArmOpenAIStreamSSEPrelude_…）。
	preludeCancel    chan struct{}
	preludeCancelled bool
	// outputStarted 表示 handler 已经写出真实响应字节；前置通知必须在此之前
	// 写出，之后一律作废。仅写侧方法置位，Header 访问不置位。
	outputStarted bool
}

// StartOpenAICompactSSEKeepalive 为已标记 body-signal 客户端流式的 compact
// 请求启动下游心跳，返回幂等的停止函数。interval<=0 或请求未标记时为 no-op。
//
// 同时把 c.Writer 替换为 openAICompactKeepaliveWriter：请求 goroutine 的任何
// 响应构造都会先在心跳互斥锁下停拍，未被显式拦截的写回路径（如 Forward
// 内部的本地拒绝）也不会与心跳 goroutine 产生数据竞争或字节交错。
func StartOpenAICompactSSEKeepalive(c *gin.Context, interval time.Duration) func() {
	enabled := c != nil && openAICompactClientWantsStream(c)
	return startOpenAISSEKeepalive(c, interval, enabled)
}

// StartOpenAIStreamSSEKeepalive starts the same guarded SSE heartbeat for a
// normal streaming Responses request.  Compact requests already own the
// heartbeat, so this function is a no-op when another request heartbeat is
// installed.  Keeping the state in the existing manager makes the adjusted
// writer-size and failover accounting apply consistently to both paths.
func StartOpenAIStreamSSEKeepalive(c *gin.Context, interval time.Duration) func() {
	return startOpenAISSEKeepalive(c, interval, true)
}

// GateOpenAIStreamSSEKeepaliveUntilUpstream 让心跳在上游响应头到达前保持静默。
// Anthropic 直通路径用它保证上游的 400/500 能按真实状态码返回。
func GateOpenAIStreamSSEKeepaliveUntilUpstream(c *gin.Context) {
	if c == nil {
		return
	}
	v, ok := c.Get(openAICompactSSEKeepaliveKey)
	if !ok {
		return
	}
	k, ok := v.(*openAICompactSSEKeepalive)
	if !ok || k == nil {
		return
	}
	k.mu.Lock()
	k.gateUntilUpstream = true
	k.mu.Unlock()
}

// ArmOpenAIStreamSSEKeepalive 在上游已经返回 200 + text/event-stream 之后调用，
// 允许心跳真正开始写下游。在此之前心跳保持静默，保证上游的 4xx/5xx 能按真实
// 状态码返回给客户端（与官方上游一致）。
func ArmOpenAIStreamSSEKeepalive(c *gin.Context) {
	if c == nil {
		return
	}
	v, ok := c.Get(openAICompactSSEKeepaliveKey)
	if !ok {
		return
	}
	k, ok := v.(*openAICompactSSEKeepalive)
	if !ok || k == nil {
		return
	}
	k.mu.Lock()
	k.upstreamReady = true
	k.mu.Unlock()
}

// IsOpenAIStreamSSEKeepaliveArmed 报告下游 SSE 响应头是否已经提交（即上游
// 已返回 200 + SSE 且心跳已获准开始）。一旦提交，状态码就固定为 200，此时
// 不能再换号重试——换号也无法撤销已发出的 200。
func IsOpenAIStreamSSEKeepaliveArmed(c *gin.Context) bool {
	if c == nil {
		return false
	}
	v, ok := c.Get(openAICompactSSEKeepaliveKey)
	if !ok {
		return false
	}
	k, ok := v.(*openAICompactSSEKeepalive)
	if !ok || k == nil {
		return false
	}
	k.mu.Lock()
	defer k.mu.Unlock()
	// 只有被 gate 的入口（/v1/messages）在解锁后确实向客户端写下了 200，才代表
	// 状态码已固化、不能再换号。未 gate 的入口（chat-completions / responses /
	// compact）仍靠心跳字节扣除来判定能否重放，不在此一刀切禁掉。
	return k.gateUntilUpstream && k.started
}

// StartOpenAIStreamSSEKeepaliveWithPrelude starts the same guarded heartbeat and
// additionally writes one delayed gateway.status prelude ("快乐首字") once the
// upstream has answered 200 + text/event-stream. at is the absolute send time;
// a zero at with a non-empty frame means "send immediately". The prelude is
// dropped when real upstream output starts first.
func StartOpenAIStreamSSEKeepaliveWithPrelude(c *gin.Context, interval time.Duration, frame []byte, at time.Time) func() {
	return startOpenAISSEKeepaliveWithPrelude(c, interval, true, frame, at)
}

func startOpenAISSEKeepalive(c *gin.Context, interval time.Duration, enabled bool) func() {
	return startOpenAISSEKeepaliveWithPrelude(c, interval, enabled, nil, time.Time{})
}

func startOpenAISSEKeepaliveWithPrelude(c *gin.Context, interval time.Duration, enabled bool, preludeFrame []byte, preludeAt time.Time) func() {
	return startOpenAISSEKeepaliveWithPreludeClock(c, interval, enabled, preludeFrame, preludeAt, time.Time{}, nil)
}

// startOpenAISSEKeepaliveWithPreludeClock 与前一个函数相同，但额外记录请求
// 起始时刻与写出回调：「快乐首字」需要在真正写出前置事件时才能算数。
// 两个字段在 goroutine 启动前写入，避免刚启动就写出的竞态。
func startOpenAISSEKeepaliveWithPreludeClock(c *gin.Context, interval time.Duration, enabled bool, preludeFrame []byte, preludeAt, preludeStart time.Time, onWrite func(int)) func() {
	if c == nil || c.Writer == nil || !enabled || (interval <= 0 && len(preludeFrame) == 0) {
		return func() {}
	}
	if value, exists := c.Get(openAICompactSSEKeepaliveKey); exists {
		if existing, ok := value.(*openAICompactSSEKeepalive); ok && existing != nil && !existing.stoppedAtomic.Load() {
			return func() {}
		}
	}
	originalWriter := c.Writer
	k := &openAICompactSSEKeepalive{
		writer:         originalWriter,
		accounting:     openAICompactSSEKeepaliveAccountingFor(c),
		stop:           make(chan struct{}),
		preludeAt:      preludeAt,
		preludeFrame:   preludeFrame,
		preludeStart:   preludeStart,
		preludeOnWrite: onWrite,
	}
	c.Set(openAICompactSSEKeepaliveKey, k)
	wrappedWriter := &openAICompactKeepaliveWriter{ResponseWriter: originalWriter, k: k}
	c.Writer = wrappedWriter

	var reqDone <-chan struct{}
	if c.Request != nil {
		reqDone = c.Request.Context().Done()
	}
	go k.runKeepaliveLoop(interval, reqDone)
	if len(preludeFrame) > 0 {
		k.startPreludeClock(c)
	}
	return func() {
		k.Stop()
		// Do not leave a pooled middleware writer reachable through the compact
		// wrapper after the request finishes.
		if current, ok := c.Writer.(*openAICompactKeepaliveWriter); ok && current == wrappedWriter {
			c.Writer = originalWriter
		}
	}
}

// runKeepaliveLoop drives the periodic comment heartbeat.  The optional
// prelude has its own goroutine (startPreludeClock): the handler stops the
// heartbeat as soon as it starts setting response headers, while the prelude
// must survive that and still fire on schedule.
func (k *openAICompactSSEKeepalive) runKeepaliveLoop(interval time.Duration, reqDone <-chan struct{}) {
	var heartbeatCh <-chan time.Time
	var heartbeatTimer *time.Timer
	if interval > 0 {
		heartbeatTimer = time.NewTimer(interval)
		defer heartbeatTimer.Stop()
		heartbeatCh = heartbeatTimer.C
	}
	if heartbeatCh == nil {
		return
	}
	for {
		select {
		case <-k.stop:
			return
		case <-reqDone:
			return
		case <-heartbeatCh:
			if !k.beat() {
				return
			}
			heartbeatTimer.Reset(interval)
		}
	}
}

// ArmOpenAIStreamSSEPrelude attaches a delayed prelude to the request's existing
// keepalive manager. The handler installs that manager before upstream headers
// for every streaming request, so the passthrough cannot create a second one;
// arming the existing manager is what makes the prelude work on that path.
// Returns true when the request already has a manager (armed, already settled,
// or stopped), so the caller must not start another one.
func ArmOpenAIStreamSSEPrelude(c *gin.Context, frame []byte, at time.Time) bool {
	return armOpenAIStreamSSEPreludeClock(c, frame, at, time.Time{}, nil)
}

// armOpenAIStreamSSEPreludeClock 与 ArmOpenAIStreamSSEPrelude 相同，但额外
// 记录请求起始时刻与写出回调：写出回调在「快乐首字」真正写出时拿到从请求
// 开始到写出的毫秒数。字段与 preludeFrame 在同一把锁内写入，避免与写出
// goroutine 竞态。
func armOpenAIStreamSSEPreludeClock(c *gin.Context, frame []byte, at, start time.Time, onWrite func(int)) bool {
	if c == nil || len(frame) == 0 {
		return false
	}
	value, ok := c.Get(openAICompactSSEKeepaliveKey)
	if !ok {
		return false
	}
	k, ok := value.(*openAICompactSSEKeepalive)
	if !ok || k == nil {
		return false
	}

	k.mu.Lock()
	if k.preludeSent || k.preludeCancelled || k.outputStarted || len(k.preludeFrame) > 0 {
		k.mu.Unlock()
		return true
	}
	k.preludeFrame = frame
	k.preludeAt = at
	k.preludeStart = start
	k.preludeOnWrite = onWrite
	k.mu.Unlock()
	k.startPreludeClock(c)
	return true
}

// startPreludeClock 在独立的 goroutine 里等待前置通知的绝对时刻后写出。
// 前置通知不能挂在心跳循环上：handler 开始设置响应头时心跳必须停（否则会
// 抢在 handler 之前提交 200），但前置通知此时还没到点，必须继续等待。
// 取消只来自真实输出、请求结束和显式作废，与心跳的 stop 通道无关。
func (k *openAICompactSSEKeepalive) startPreludeClock(c *gin.Context) {
	k.mu.Lock()
	if k.preludeCancelled || k.preludeSent || len(k.preludeFrame) == 0 {
		k.mu.Unlock()
		return
	}
	if k.preludeCancel == nil {
		k.preludeCancel = make(chan struct{})
	}
	cancel := k.preludeCancel
	at := k.preludeAt
	k.mu.Unlock()

	var reqDone <-chan struct{}
	if c != nil && c.Request != nil {
		reqDone = c.Request.Context().Done()
	}
	go func() {
		if delay := time.Until(at); delay > 0 {
			timer := time.NewTimer(delay)
			defer timer.Stop()
			select {
			case <-cancel:
				return
			case <-reqDone:
				return
			case <-timer.C:
			}
		}
		k.writePrelude()
	}()
}

// writePrelude 发出「快乐首字」前置通知。真实输出先到、上游尚未就绪、已作废
// 或已经发过时都只作废本次通知，不阻塞。
func (k *openAICompactSSEKeepalive) writePrelude() {
	k.mu.Lock()
	defer k.mu.Unlock()
	if k.preludeCancelled || k.outputStarted {
		return
	}
	if k.preludeSent {
		return
	}
	k.preludeSent = true
	if len(k.preludeFrame) == 0 || (k.gateUntilUpstream && !k.upstreamReady) {
		return
	}
	k.ensureStartedLocked()
	n, err := k.writer.Write(k.preludeFrame)
	k.accounting.add(n)
	if err != nil {
		k.markStoppedLocked()
		return
	}
	k.writer.Flush()
	// 「快乐首字」以真正写出为准：回调在锁内、Flush 之后触发，用量落库读取
	// 的就是下游真切收到第一个事件的时间。
	if k.preludeOnWrite != nil && !k.preludeStart.IsZero() {
		k.preludeOnWrite(int(time.Since(k.preludeStart).Milliseconds()))
	}
}

// beat 在锁内提交（首次）响应头并写出一条 SSE 注释行；返回 false 表示心跳已
// 停止或下游写入失败，goroutine 应退出。
func (k *openAICompactSSEKeepalive) beat() bool {
	k.mu.Lock()
	defer k.mu.Unlock()
	if k.stopped {
		return false
	}
	// gateUntilUpstream 为真时（Anthropic 直通路径），上游还没给出 200 + SSE
	// 之前绝不向下游写响应头。否则上游随后返回 400（例如 prompt is too long）
	// 时状态码已被固化成 200，下游只能看到「流正常结束」，与官方语义不符。
	// compact 路径依赖「先发 200 再在流内报失败」，保持原有行为。
	if k.gateUntilUpstream && !k.upstreamReady {
		return true
	}
	k.ensureStartedLocked()
	n, err := k.writer.Write([]byte(": keepalive\n\n"))
	k.accounting.add(n)
	if err != nil {
		k.markStoppedLocked()
		return false
	}
	k.writer.Flush()
	return true
}

// ensureStartedLocked commits the downstream SSE headers exactly once. Header
// mutations must be followed by the first write for gin to emit them.
func (k *openAICompactSSEKeepalive) ensureStartedLocked() {
	if k.started {
		return
	}
	header := k.writer.Header()
	header.Set("Content-Type", "text/event-stream")
	header.Set("Cache-Control", "no-cache")
	header.Set("Connection", "keep-alive")
	header.Set("X-Accel-Buffering", "no")
	k.writer.WriteHeader(http.StatusOK)
	k.started = true
}

// WriteOpenAIStreamSSEHeartbeat writes a handler-owned SSE heartbeat through
// the active pre-header keepalive manager without stopping that manager. This
// is used while waiting for a concurrency slot: the slot ping is transport
// padding just like the manager's own comment, so routing it through the
// wrapper's normal Write/Header methods would incorrectly suspend the
// pre-header protection immediately before a provider stall.
//
// handled is false when no active manager is installed (or it has already
// been stopped); callers should then use their normal ResponseWriter path.
func WriteOpenAIStreamSSEHeartbeat(c *gin.Context, payload []byte) (written int, err error, handled bool) {
	if c == nil || len(payload) == 0 {
		return 0, nil, false
	}
	value, ok := c.Get(openAICompactSSEKeepaliveKey)
	if !ok {
		return 0, nil, false
	}
	k, ok := value.(*openAICompactSSEKeepalive)
	if !ok || k == nil {
		return 0, nil, false
	}

	k.mu.Lock()
	defer k.mu.Unlock()
	if k.stopped {
		return 0, nil, false
	}
	// 与定时心跳保持同一门控：上游响应头到达前不提交 200，
	// 否则上游随后返回 400/529 时状态码无法回传。这里必须返回
	// handled=true（写出 0 字节），否则调用方会退回直接写 ResponseWriter，
	// 绕过门控把状态码固化成 200。
	if k.gateUntilUpstream && !k.upstreamReady {
		return 0, nil, true
	}
	k.ensureStartedLocked()
	written, err = k.writer.Write(payload)
	if err != nil {
		k.markStoppedLocked()
		return written, err, true
	}
	k.writer.Flush()
	return written, nil, true
}

// CancelOpenAIStreamSSEPrelude 作废本请求尚未写出的「快乐首字」前置通知；
// 无挂载时安全返回。handler 在挂载前置通知之后还要再改响应头时必须先调用它：
// 前置通知的 goroutine 会在 k.mu 内提交响应头并写出 SSE 帧，若 handler 这时
// 在另一个 goroutine 里并发改 http.Header，net/http 会以
// "concurrent map writes" 直接终止进程。
//
// 取消与写出共用 k.mu，因此本函数返回后前置通知要么已经写完（响应头已提交，
// 再改也不会真正下发），要么绝不会再写；两者都与调用方的响应头修改形成
// happens-before。
func CancelOpenAIStreamSSEPrelude(c *gin.Context) {
	if c == nil {
		return
	}
	value, ok := c.Get(openAICompactSSEKeepaliveKey)
	if !ok {
		return
	}
	k, ok := value.(*openAICompactSSEKeepalive)
	if !ok || k == nil {
		return
	}
	k.mu.Lock()
	k.cancelPreludeLocked()
	k.mu.Unlock()
}

// Stop 终止本请求的心跳与未发出的前置通知；幂等，可与写回路径并发调用。
// 这里不能用 stoppedAtomic 提前返回：handler 设置响应头时心跳已经停过一次，
// 此时仍必须把挂起的前置通知一并取消。
func (k *openAICompactSSEKeepalive) Stop() {
	if k == nil {
		return
	}
	k.mu.Lock()
	k.cancelPreludeLocked()
	k.markStoppedLocked()
	k.mu.Unlock()
}

// stopHeartbeat 只停心跳，保留未发出的前置通知。handler 访问响应头时走这里：
// 心跳不能抢在 handler 之前提交 200，但前置通知还没到点，必须继续等待。
func (k *openAICompactSSEKeepalive) stopHeartbeat() {
	if k == nil {
		return
	}
	k.mu.Lock()
	k.markStoppedLocked()
	k.mu.Unlock()
}

// markOutputStarted 记录 handler 已经写出真实响应字节：心跳停拍，挂起的前置
// 通知作废（真实首字先到就不需要伪造前置事件）。
func (k *openAICompactSSEKeepalive) markOutputStarted() {
	if k == nil {
		return
	}
	k.mu.Lock()
	k.outputStarted = true
	k.cancelPreludeLocked()
	k.markStoppedLocked()
	k.mu.Unlock()
}

// cancelPreludeLocked 作废未发出的前置通知（幂等，必须在 k.mu 下调用）。
func (k *openAICompactSSEKeepalive) cancelPreludeLocked() {
	k.preludeCancelled = true
	if k.preludeCancel == nil {
		return
	}
	select {
	case <-k.preludeCancel:
	default:
		close(k.preludeCancel)
	}
}

func (k *openAICompactSSEKeepalive) markStoppedLocked() {
	if k.stopped {
		return
	}
	k.stopped = true
	if k.stop != nil {
		close(k.stop)
	}
	k.stoppedAtomic.Store(true)
}

// StopOpenAICompactSSEKeepaliveCommitted 停止当前请求的 compact 心跳（若有）
// 并报告响应头是否已被心跳提交为 200。写回方以此决定继续走原 JSON/状态码
// 链路，还是降级为流内终止事件。调用后不会再有心跳字节写出，且经由互斥锁
// 与心跳 goroutine 建立 happens-before，调用方可安全接管 ResponseWriter。
func StopOpenAICompactSSEKeepaliveCommitted(c *gin.Context) bool {
	if c == nil {
		return false
	}
	value, ok := c.Get(openAICompactSSEKeepaliveKey)
	if !ok {
		return false
	}
	k, ok := value.(*openAICompactSSEKeepalive)
	if !ok || k == nil {
		return false
	}
	k.mu.Lock()
	k.cancelPreludeLocked()
	k.markStoppedLocked()
	committed := k.started || k.accounting.load() > 0
	k.mu.Unlock()
	return committed
}

// OpenAICompactKeepaliveAdjustedWrittenSize 返回排除 compact 心跳注释字节后
// 的响应已写字节数；无心跳的请求等价于 c.Writer.Size()。心跳字节不构成语义
// 响应——handler 以"Forward 前后 Size 是否变化"判定是否已向客户端写出响应
// （变化则放弃 failover 换号），该判定不得被心跳污染，否则 compact 请求
// 一旦在上游等待期间发过心跳，上游 429/5xx 就不再换号（#3887 加固审计）。
// 仅心跳字节时归一化为 -1（gin 的"未写出"哨兵值），与提交前的快照可比。
func OpenAICompactKeepaliveAdjustedWrittenSize(c *gin.Context) int {
	if c == nil || c.Writer == nil {
		return -1
	}
	streamKeepaliveBytes := 0
	if value, ok := c.Get(openAIStreamKeepaliveBytesKey); ok {
		streamKeepaliveBytes, _ = value.(int)
	}
	size := c.Writer.Size()
	compactKeepaliveBytes := 0
	if value, ok := c.Get(openAICompactSSEKeepaliveKey); ok {
		if k, valid := value.(*openAICompactSSEKeepalive); valid && k != nil {
			k.mu.Lock()
			size = k.writer.Size()
			compactKeepaliveBytes = k.accounting.load()
			k.mu.Unlock()
		}
	}
	if size < 0 {
		return size
	}
	keepaliveBytes := compactKeepaliveBytes + streamKeepaliveBytes
	if keepaliveBytes <= 0 {
		return size
	}
	if real := size - keepaliveBytes; real > 0 {
		return real
	}
	return -1
}

// openAICompactSSEKeepaliveAccountingFor 返回本请求共享的心跳字节计数，
// 首次调用时创建并存入 gin.Context。
func openAICompactSSEKeepaliveAccountingFor(c *gin.Context) *openAICompactSSEKeepaliveAccounting {
	if value, ok := c.Get(openAICompactSSEKeepaliveAccountingKey); ok {
		if accounting, valid := value.(*openAICompactSSEKeepaliveAccounting); valid && accounting != nil {
			return accounting
		}
	}
	accounting := &openAICompactSSEKeepaliveAccounting{}
	c.Set(openAICompactSSEKeepaliveAccountingKey, accounting)
	return accounting
}

// openAICompactKeepaliveWriter 包装 gin.ResponseWriter：写侧方法先停拍心跳
// （互斥锁下建立 happens-before），读侧方法仅加锁不停拍——热路径的状态读取
// （如 Forward 前的 Size 快照）不能误杀心跳。心跳 goroutine 直接写内层
// writer（k.writer），不经过本包装器，不会递归。
type openAICompactKeepaliveWriter struct {
	gin.ResponseWriter
	k *openAICompactSSEKeepalive
}

// suspendHeader 停拍心跳但保留未发出的前置通知。handler 访问响应头意味着它
// 马上要构造响应，心跳不能再抢着提交 200；但前置通知还没到点，且它由自己的
// goroutine 写出，因此只停心跳。
func (w *openAICompactKeepaliveWriter) suspendHeader() {
	if w.k == nil {
		return
	}
	w.k.stopHeartbeat()
}

// suspendOutput 停拍心跳并作废未发出的前置通知：handler 已经写出真实字节。
func (w *openAICompactKeepaliveWriter) suspendOutput() {
	if w.k == nil {
		return
	}
	w.k.markOutputStarted()
}

// writeMetadata 在锁内写出只含元数据事件的字节，不作废挂起的前置通知。
// 上游一连上就发的 codex.rate_limits 等帧不是模型输出，若按真实输出处理，
// 「快乐首字」永远来不及写出。写出的字节计为已提交（响应头由这次写入固化），
// 但不计入心跳字节扣除——它们是每个请求都应到达下游的真实内容。
func (k *openAICompactSSEKeepalive) writeMetadata(data []byte) (int, error) {
	if k == nil {
		return 0, nil
	}
	k.mu.Lock()
	defer k.mu.Unlock()
	if k.writer == nil {
		return 0, nil
	}
	n, err := k.writer.Write(data)
	if n > 0 {
		k.started = true
	}
	if err != nil {
		k.markStoppedLocked()
		return n, err
	}
	k.writer.Flush()
	return n, nil
}

func (w *openAICompactKeepaliveWriter) Header() http.Header {
	w.suspendHeader()
	if w.ResponseWriter == nil {
		return http.Header{}
	}
	return w.ResponseWriter.Header()
}

func (w *openAICompactKeepaliveWriter) Write(data []byte) (int, error) {
	if w.k != nil && IsOpenAINonSemanticStreamChunk(data) {
		return w.k.writeMetadata(data)
	}
	w.suspendOutput()
	if w.ResponseWriter == nil {
		return 0, nil
	}
	return w.ResponseWriter.Write(data)
}

func (w *openAICompactKeepaliveWriter) WriteString(s string) (int, error) {
	if w.k != nil && IsOpenAINonSemanticStreamChunk([]byte(s)) {
		return w.k.writeMetadata([]byte(s))
	}
	w.suspendOutput()
	if w.ResponseWriter == nil {
		return 0, nil
	}
	return w.ResponseWriter.WriteString(s)
}

func (w *openAICompactKeepaliveWriter) WriteHeader(code int) {
	w.suspendOutput()
	if w.ResponseWriter == nil {
		return
	}
	w.ResponseWriter.WriteHeader(code)
}

func (w *openAICompactKeepaliveWriter) WriteHeaderNow() {
	w.suspendOutput()
	if w.ResponseWriter == nil {
		return
	}
	w.ResponseWriter.WriteHeaderNow()
}

func (w *openAICompactKeepaliveWriter) Flush() {
	if w.k == nil {
		if w.ResponseWriter != nil {
			w.ResponseWriter.Flush()
		}
		return
	}
	// Flush 本身不携带响应字节，不能据此判定「真实输出已开始」：否则只写过
	// 元数据事件的 handler 在例行 flush 时仍会作废尚未到点的前置通知（线上
	// 快乐首字全空就是这么来的）。与前置通知的写出共用 k.mu，避免两个
	// goroutine 同时操作底层 bufio writer。
	w.k.mu.Lock()
	defer w.k.mu.Unlock()
	if w.k.outputStarted {
		w.k.markStoppedLocked()
	}
	if w.k.writer != nil {
		w.k.writer.Flush()
	}
}

func (w *openAICompactKeepaliveWriter) Hijack() (net.Conn, *bufio.ReadWriter, error) {
	if w.ResponseWriter == nil {
		return nil, nil, errors.New("response writer released")
	}
	return w.ResponseWriter.Hijack()
}

func (w *openAICompactKeepaliveWriter) CloseNotify() <-chan bool {
	if w.ResponseWriter == nil {
		ch := make(chan bool)
		close(ch)
		return ch
	}
	return w.ResponseWriter.CloseNotify()
}

func (w *openAICompactKeepaliveWriter) Pusher() http.Pusher {
	if w.ResponseWriter == nil {
		return nil
	}
	return w.ResponseWriter.Pusher()
}

func (w *openAICompactKeepaliveWriter) Status() int {
	if w.k == nil || w.ResponseWriter == nil {
		return 0
	}
	w.k.mu.Lock()
	defer w.k.mu.Unlock()
	return w.ResponseWriter.Status()
}

func (w *openAICompactKeepaliveWriter) Size() int {
	if w.k == nil || w.ResponseWriter == nil {
		return 0
	}
	w.k.mu.Lock()
	defer w.k.mu.Unlock()
	return w.ResponseWriter.Size()
}

func (w *openAICompactKeepaliveWriter) Written() bool {
	if w.k == nil || w.ResponseWriter == nil {
		return false
	}
	w.k.mu.Lock()
	defer w.k.mu.Unlock()
	return w.ResponseWriter.Written()
}
