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
