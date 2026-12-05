package service

import (
	"testing"
	"time"

	"github.com/stretchr/testify/require"
)

const preludeFrameMarker = "event: gateway.status"

// waitPrelude 等一小段时间，让可能发出的前置通知有机会写出。
func waitPrelude() {
	time.Sleep(150 * time.Millisecond)
}

// TestArmOpenAIStreamSSEPrelude_AfterHeaderAccessStillWritesPrelude 是本功能的
// 回归测试：上游 200 之后 handler 一定会先设置 SSE 响应头（gin 的 c.Header
// 走 c.Writer.Header()），这会停掉心跳管理器；前置通知在设置响应头之后才挂载，
// 不能因此被一起作废，否则 gateay.status 永远写不出来（生产上 happy 首字全空）。
func TestArmOpenAIStreamSSEPrelude_AfterHeaderAccessStillWritesPrelude(t *testing.T) {
	c, rec := newCompactBridgeTestContext(t, false)
	stop := StartOpenAIStreamSSEKeepalive(c, time.Hour)
	defer stop()

	// handler 设置响应头，等价于线上 applyAttemptResponseHeaders/响应头赋值。
	c.Header("Content-Type", "text/event-stream")

	writes := make(chan int, 1)
	require.True(t, armOpenAIStreamSSEPreludeClock(
		c,
		openAIHappyFirstTokenFrame(false),
		time.Now().Add(-time.Second),
		time.Now(),
		func(ms int) { writes <- ms },
	))

	select {
	case <-writes:
	case <-time.After(2 * time.Second):
		t.Fatal("前置通知未写出：响应头访问停掉心跳后，前置通知不应被一起作废")
	}
	require.Contains(t, rec.Body.String(), preludeFrameMarker)
	require.Equal(t, 200, rec.Code)
}

// TestArmOpenAIStreamSSEPrelude_RealOutputCancelsPrelude 保证首个真实输出先到
// 时前置通知作废，不会插进事件流中段。
func TestArmOpenAIStreamSSEPrelude_RealOutputCancelsPrelude(t *testing.T) {
	c, rec := newCompactBridgeTestContext(t, false)
	stop := StartOpenAIStreamSSEKeepalive(c, time.Hour)
	defer stop()

	c.Header("Content-Type", "text/event-stream")

	called := make(chan int, 1)
	require.True(t, armOpenAIStreamSSEPreludeClock(
		c,
		openAIHappyFirstTokenFrame(false),
		time.Now().Add(30*time.Millisecond),
		time.Now(),
		func(ms int) { called <- ms },
	))
	_, err := c.Writer.Write([]byte("event: response.output_text.delta\ndata: {}\n\n"))
	require.NoError(t, err)

	waitPrelude()
	require.NotContains(t, rec.Body.String(), preludeFrameMarker)
	select {
	case <-called:
		t.Fatal("真实输出已开始时前置通知不应回调")
	default:
	}
}

// TestArmOpenAIStreamSSEPrelude_StopCancelsPendingPrelude 保证请求结束时挂起的
// 前置通知被取消。
func TestArmOpenAIStreamSSEPrelude_StopCancelsPendingPrelude(t *testing.T) {
	c, rec := newCompactBridgeTestContext(t, false)
	stop := StartOpenAIStreamSSEKeepalive(c, time.Hour)

	c.Header("Content-Type", "text/event-stream")

	called := make(chan int, 1)
	require.True(t, armOpenAIStreamSSEPreludeClock(
		c,
		openAIHappyFirstTokenFrame(false),
		time.Now().Add(30*time.Millisecond),
		time.Now(),
		func(ms int) { called <- ms },
	))
	stop()

	waitPrelude()
	require.NotContains(t, rec.Body.String(), preludeFrameMarker)
	select {
	case <-called:
		t.Fatal("请求结束后前置通知不应回调")
	default:
	}
}

// TestArmOpenAIStreamSSEPrelude_WritesBeforeHandlerOutput 保证前置通知先于
// handler 的第一条真实事件写出，下游解析顺序稳定。
func TestArmOpenAIStreamSSEPrelude_WritesBeforeHandlerOutput(t *testing.T) {
	c, rec := newCompactBridgeTestContext(t, false)
	stop := StartOpenAIStreamSSEKeepalive(c, time.Hour)
	defer stop()

	c.Header("Content-Type", "text/event-stream")

	done := make(chan struct{})
	require.True(t, armOpenAIStreamSSEPreludeClock(
		c,
		openAIHappyFirstTokenFrame(false),
		time.Now().Add(-time.Second),
		time.Now(),
		func(int) { close(done) },
	))
	select {
	case <-done:
	case <-time.After(2 * time.Second):
		t.Fatal("前置通知未写出")
	}

	_, err := c.Writer.Write([]byte("event: response.output_text.delta\ndata: {}\n\n"))
	require.NoError(t, err)

	body := rec.Body.String()
	prelude := indexOfString(body, preludeFrameMarker)
	output := indexOfString(body, "response.output_text.delta")
	require.NotEqual(t, -1, prelude)
	require.NotEqual(t, -1, output)
	require.Less(t, prelude, output)
}

func indexOfString(haystack, needle string) int {
	for i := 0; i+len(needle) <= len(haystack); i++ {
		if haystack[i:i+len(needle)] == needle {
			return i
		}
	}
	return -1
}

// TestCancelOpenAIStreamSSEPrelude_StopsPendingPrelude 保证挂载之后主动作废时，
// 到点也不再写出前置通知（handler 要先改响应头就必须走这条路）。
func TestCancelOpenAIStreamSSEPrelude_StopsPendingPrelude(t *testing.T) {
	c, rec := newCompactBridgeTestContext(t, false)
	stop := StartOpenAIStreamSSEKeepalive(c, time.Hour)
	defer stop()

	c.Header("Content-Type", "text/event-stream")

	called := make(chan int, 1)
	require.True(t, armOpenAIStreamSSEPreludeClock(
		c,
		openAIHappyFirstTokenFrame(false),
		time.Now().Add(60*time.Millisecond),
		time.Now(),
		func(ms int) { called <- ms },
	))
	CancelOpenAIStreamSSEPrelude(c)

	waitPrelude()
	require.NotContains(t, rec.Body.String(), preludeFrameMarker)
	select {
	case <-called:
		t.Fatal("已作废的前置通知不应写出")
	default:
	}
}

// TestCancelOpenAIStreamSSEPrelude_NoContextIsSafe 保证没有心跳管理器时是空操作，
// 写回路径可以无条件调用。
func TestCancelOpenAIStreamSSEPrelude_NoContextIsSafe(t *testing.T) {
	c, _ := newCompactBridgeTestContext(t, false)
	require.NotPanics(t, func() { CancelOpenAIStreamSSEPrelude(c) })
	require.NotPanics(t, func() { CancelOpenAIStreamSSEPrelude(nil) })
}

// TestCancelOpenAIStreamSSEPrelude_SerializesWithHeaderWrites 复现 v2.4.34 生产
// 崩溃：前置通知 goroutine 在 k.mu 内提交响应头，handler 同时改同一个
// http.Header，net/http 直接以 "concurrent map writes" 终止进程。作废与写出共用
// k.mu 之后，-race 下不得再报告重叠写。
func TestCancelOpenAIStreamSSEPrelude_SerializesWithHeaderWrites(t *testing.T) {
	for i := 0; i < 50; i++ {
		c, rec := newCompactBridgeTestContext(t, false)
		stop := StartOpenAIStreamSSEKeepalive(c, time.Hour)

		c.Header("Content-Type", "text/event-stream")
		// at 取当前时刻：前置通知随时可能开始写头，最大化与 handler 的重叠窗口。
		require.True(t, armOpenAIStreamSSEPreludeClock(
			c,
			openAIHappyFirstTokenFrame(false),
			time.Now(),
			time.Now(),
			nil,
		))

		done := make(chan struct{})
		go func() {
			defer close(done)
			for j := 0; j < 20; j++ {
				CancelOpenAIStreamSSEPrelude(c)
				c.Writer.Header().Set("X-Codex-Turn-State", "probe")
			}
		}()
		<-done
		stop()
		_ = rec
	}
}

// TestIsOpenAINonSemanticStreamChunk 覆盖元数据判定：白名单事件与白名单
// payload 类型算元数据，正文事件与未知形状一律按真实输出处理。
func TestIsOpenAINonSemanticStreamChunk(t *testing.T) {
	cases := []struct {
		name string
		in   string
		want bool
	}{
		{"rate_limits", "event: codex.rate_limits\ndata: {\"type\":\"codex.rate_limits\"}\n\n", true},
		{"metadata_eventless", "data: {\"type\":\"codex.response.metadata\"}\n\n", true},
		{"websocket_timing", "event: responsesapi.websocket_timing\ndata: {\"type\":\"responsesapi.websocket_timing\"}\n\n", true},
		{"gateway_prelude", openAIHappyFirstTokenEvent, true},
		{"gateway_prelude_delta", openAIHappyFirstTokenDeltaEvent, true},
		{"comment", ": keepalive\n\n", false},
		{"text_delta", "event: response.output_text.delta\ndata: {\"type\":\"response.output_text.delta\",\"delta\":\"hi\"}\n\n", false},
		{"created", "event: response.created\ndata: {\"type\":\"response.created\"}\n\n", false},
		{"mixed", "event: codex.rate_limits\ndata: {\"type\":\"codex.rate_limits\"}\n\nevent: response.output_text.delta\ndata: {\"type\":\"response.output_text.delta\"}\n\n", false},
		{"eventless_data", "data: {\"type\":\"response.output_text.delta\"}\n\n", false},
		{"garbage", "not an sse frame\n", false},
		{"empty", "", false},
		{"done", "data: [DONE]\n\n", false},
		{"crlf", "event: codex.rate_limits\r\ndata: {\"type\":\"codex.rate_limits\"}\r\n\r\n", true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			require.Equal(t, tc.want, IsOpenAINonSemanticStreamChunk([]byte(tc.in)))
		})
	}
}

// TestArmOpenAIStreamSSEPrelude_SurvivesMetadataFrames 复现线上「快乐首字永远
// 为空」：上游一连上就发 codex.rate_limits，handler 原样写给下游并 flush；这
// 类帧不是模型输出，不得作废尚未到点的前置通知。
func TestArmOpenAIStreamSSEPrelude_SurvivesMetadataFrames(t *testing.T) {
	c, rec := newCompactBridgeTestContext(t, false)
	stop := StartOpenAIStreamSSEKeepalive(c, time.Hour)
	defer stop()

	c.Header("Content-Type", "text/event-stream")

	called := make(chan int, 1)
	require.True(t, armOpenAIStreamSSEPreludeClock(
		c,
		openAIHappyFirstTokenFrame(false),
		time.Now().Add(80*time.Millisecond),
		time.Now(),
		func(ms int) { called <- ms },
	))

	_, err := c.Writer.Write([]byte("event: codex.rate_limits\ndata: {\"type\":\"codex.rate_limits\"}\n\n"))
	require.NoError(t, err)
	c.Writer.Flush()

	select {
	case ms := <-called:
		require.GreaterOrEqual(t, ms, 0)
	case <-time.After(2 * time.Second):
		t.Fatalf("元数据帧之后前置通知仍被作废；body=%q", rec.Body.String())
	}
	body := rec.Body.String()
	require.Contains(t, body, preludeFrameMarker)
	require.Less(t, indexOfString(body, "codex.rate_limits"), indexOfString(body, preludeFrameMarker))

	// 真实输出仍然作废后续前置通知（已经写过的不重复）。
	_, err = c.Writer.Write([]byte("event: response.output_text.delta\ndata: {\"type\":\"response.output_text.delta\",\"delta\":\"hi\"}\n\n"))
	require.NoError(t, err)
	require.Equal(t, 1, countOccurrences(rec.Body.String(), preludeFrameMarker))
}

func countOccurrences(haystack, needle string) int {
	count := 0
	for i := 0; i+len(needle) <= len(haystack); {
		if haystack[i:i+len(needle)] == needle {
			count++
			i += len(needle)
			continue
		}
		i++
	}
	return count
}
