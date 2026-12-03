package service

import (
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
)

func TestOpenAIHappyFirstTokenFrames(t *testing.T) {
	require.Equal(t,
		"event: gateway.status\ndata: {\"type\":\"gateway.status\",\"metadata\":{\"gateway_status\":\"upstream_connected\"}}\n\n",
		string(openAIHappyFirstTokenFrame(false)))
	require.Equal(t,
		"event: gateway.status.delta\ndata: {\"type\":\"gateway.status.delta\",\"delta\":\"upstream_connected\",\"metadata\":{\"gateway_status\":\"upstream_connected\"}}\n\n",
		string(openAIHappyFirstTokenFrame(true)))
}

func TestOpenAIHappyFirstTokenFramesAreShared(t *testing.T) {
	// The frame is constant per mode and written verbatim, so returning a
	// shared backing array removes one allocation from every streaming request.
	first := openAIHappyFirstTokenFrame(false)
	second := openAIHappyFirstTokenFrame(false)
	require.Same(t, &first[0], &second[0], "the same mode must not allocate a new frame")

	deltaFirst := openAIHappyFirstTokenFrame(true)
	deltaSecond := openAIHappyFirstTokenFrame(true)
	require.Same(t, &deltaFirst[0], &deltaSecond[0])
	require.NotSame(t, &first[0], &deltaFirst[0], "the two modes keep distinct frames")
}

func BenchmarkOpenAIHappyFirstTokenFrame(b *testing.B) {
	b.ReportAllocs()
	for i := 0; i < b.N; i++ {
		if len(openAIHappyFirstTokenFrame(i%2 == 0)) == 0 {
			b.Fatal("empty frame")
		}
	}
}

func TestOpenAIHappyFirstTokenDeadlineIsPerRequest(t *testing.T) {
	gin.SetMode(gin.TestMode)
	c, _ := gin.CreateTestContext(httptest.NewRecorder())

	now := time.Now()
	first := openAIHappyFirstTokenDeadline(c, now, 10, 20)
	second := openAIHappyFirstTokenDeadline(c, now.Add(time.Minute), 5000, 6000)

	require.Equal(t, first, second, "an account retry must not re-roll the delay")
	require.False(t, first.Before(now.Add(10*time.Millisecond)))
	require.False(t, first.After(now.Add(20*time.Millisecond)))
}

func TestOpenAIHappyFirstTokenDeadlineStaysInRange(t *testing.T) {
	gin.SetMode(gin.TestMode)
	for i := 0; i < 200; i++ {
		c, _ := gin.CreateTestContext(httptest.NewRecorder())
		now := time.Now()
		at := openAIHappyFirstTokenDeadline(c, now, 100, 1000)
		require.False(t, at.Before(now.Add(100*time.Millisecond)), "iteration %d", i)
		require.False(t, at.After(now.Add(1000*time.Millisecond)), "iteration %d", i)
	}
}

func TestOpenAIHappyFirstTokenDeadlineEqualBounds(t *testing.T) {
	gin.SetMode(gin.TestMode)
	c, _ := gin.CreateTestContext(httptest.NewRecorder())
	now := time.Now()
	require.Equal(t, now.Add(250*time.Millisecond), openAIHappyFirstTokenDeadline(c, now, 250, 250))
}

func TestStreamKeepalivePreludeWritesDelayedStatusEvent(t *testing.T) {
	c, rec := newCompactBridgeTestContext(t, false)
	stop := StartOpenAIStreamSSEKeepaliveWithPrelude(c, 0,
		openAIHappyFirstTokenFrame(false), time.Now().Add(20*time.Millisecond))
	time.Sleep(80 * time.Millisecond)
	stop()

	body := rec.Body.String()
	require.Contains(t, body, openAIHappyFirstTokenEvent)
	require.NotContains(t, body, "gateway.status.delta")
	require.Equal(t, http.StatusOK, rec.Code)
	require.Equal(t, "text/event-stream", rec.Header().Get("Content-Type"))
	require.Equal(t, "no", rec.Header().Get("X-Accel-Buffering"))
	require.Equal(t, -1, OpenAICompactKeepaliveAdjustedWrittenSize(c),
		"the prelude is downstream compatibility, not semantic output")
}

func TestStreamKeepalivePreludeDeltaMode(t *testing.T) {
	c, rec := newCompactBridgeTestContext(t, false)
	stop := StartOpenAIStreamSSEKeepaliveWithPrelude(c, 0,
		openAIHappyFirstTokenFrame(true), time.Now().Add(10*time.Millisecond))
	time.Sleep(60 * time.Millisecond)
	stop()

	body := rec.Body.String()
	require.Contains(t, body, openAIHappyFirstTokenDeltaEvent)
	require.NotContains(t, body, "event: gateway.status\n")
}

func TestStreamKeepalivePreludeCancelledBeforeDeadline(t *testing.T) {
	c, rec := newCompactBridgeTestContext(t, false)
	stop := StartOpenAIStreamSSEKeepaliveWithPrelude(c, 0,
		openAIHappyFirstTokenFrame(false), time.Now().Add(120*time.Millisecond))
	stop()
	time.Sleep(180 * time.Millisecond)

	require.Zero(t, rec.Body.Len(), "a stopped manager must not emit the prelude later")
}

func TestStreamKeepalivePreludeKeepsHeartbeat(t *testing.T) {
	c, rec := newCompactBridgeTestContext(t, false)
	stop := StartOpenAIStreamSSEKeepaliveWithPrelude(c, keepaliveTestInterval,
		openAIHappyFirstTokenFrame(false), time.Now().Add(40*time.Millisecond))
	time.Sleep(100 * time.Millisecond)
	stop()

	body := rec.Body.String()
	require.Contains(t, body, ": keepalive\n\n")
	require.Contains(t, body, "gateway.status")
}

func TestStreamKeepalivePreludeImmediateWhenDeadlinePassed(t *testing.T) {
	c, rec := newCompactBridgeTestContext(t, false)
	stop := StartOpenAIStreamSSEKeepaliveWithPrelude(c, 0,
		openAIHappyFirstTokenFrame(false), time.Now().Add(-time.Second))
	time.Sleep(30 * time.Millisecond)
	stop()

	require.Contains(t, rec.Body.String(), openAIHappyFirstTokenEvent)
}

func TestArmPreludeOnExistingManager(t *testing.T) {
	// The handler installs the keepalive manager before upstream headers for
	// every streaming request, so the passthrough must attach the prelude to
	// that manager instead of trying to start its own.
	c, rec := newCompactBridgeTestContext(t, false)
	stop := StartOpenAIStreamSSEKeepalive(c, keepaliveTestInterval)

	require.True(t, ArmOpenAIStreamSSEPrelude(c, openAIHappyFirstTokenFrame(false), time.Now().Add(20*time.Millisecond)))
	time.Sleep(80 * time.Millisecond)
	stop()

	body := rec.Body.String()
	require.Contains(t, body, openAIHappyFirstTokenEvent)
	require.Contains(t, body, ": keepalive\n\n")
	require.Equal(t, -1, OpenAICompactKeepaliveAdjustedWrittenSize(c))
}

func TestArmPreludeWithoutManager(t *testing.T) {
	c, rec := newCompactBridgeTestContext(t, false)
	require.False(t, ArmOpenAIStreamSSEPrelude(c, openAIHappyFirstTokenFrame(false), time.Now()))
	require.Zero(t, rec.Body.Len())
}

func TestArmPreludeIsIdempotent(t *testing.T) {
	c, rec := newCompactBridgeTestContext(t, false)
	stop := StartOpenAIStreamSSEKeepaliveWithPrelude(c, 0,
		openAIHappyFirstTokenFrame(false), time.Now().Add(20*time.Millisecond))
	defer stop()
	require.True(t, ArmOpenAIStreamSSEPrelude(c, openAIHappyFirstTokenFrame(true), time.Now().Add(20*time.Millisecond)))
	time.Sleep(60 * time.Millisecond)
	stop()

	body := rec.Body.String()
	require.Contains(t, body, openAIHappyFirstTokenEvent)
	require.NotContains(t, body, openAIHappyFirstTokenDeltaEvent, "the second arm must not replace or duplicate the prelude")
}
