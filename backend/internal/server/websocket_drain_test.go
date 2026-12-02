package server

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/gorilla/websocket"
	"github.com/stretchr/testify/require"
)

func drainTestServer(t *testing.T, drain *WebSocketDrain) (*httptest.Server, <-chan struct{}) {
	t.Helper()
	finished := make(chan struct{})
	upgrader := websocket.Upgrader{}
	server := httptest.NewServer(drain.Wrap(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		conn, err := upgrader.Upgrade(w, r, nil)
		if err != nil {
			return
		}
		defer close(finished)
		defer conn.Close()
		for {
			if _, _, err = conn.ReadMessage(); err != nil {
				return
			}
		}
	})))
	t.Cleanup(server.Close)
	return server, finished
}

func TestWebSocketDrainWaitsBeyondHTTPShutdown(t *testing.T) {
	drain := NewWebSocketDrain()
	server, finished := drainTestServer(t, drain)
	conn, _, err := websocket.DefaultDialer.Dial("ws"+strings.TrimPrefix(server.URL, "http"), nil)
	require.NoError(t, err)
	defer conn.Close()
	drain.Begin()
	ctx, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()
	// net/http considers the hijacked connection detached and returns already.
	require.NoError(t, server.Config.Shutdown(ctx))
	waited := make(chan error, 1)
	go func() { waited <- drain.Wait(ctx) }()
	select {
	case err := <-waited:
		t.Fatalf("drain returned before the WebSocket completed: %v", err)
	case <-time.After(20 * time.Millisecond):
	}
	require.NoError(t, conn.WriteMessage(websocket.TextMessage, []byte("still active")))
	require.NoError(t, conn.Close())
	select {
	case <-finished:
	case <-ctx.Done():
		t.Fatal("closed session did not finish")
	}
	require.NoError(t, <-waited)
}

func TestWebSocketDrainDeadlineClosesOnlyRemainingSockets(t *testing.T) {
	drain := NewWebSocketDrain()
	server, finished := drainTestServer(t, drain)
	conn, _, err := websocket.DefaultDialer.Dial("ws"+strings.TrimPrefix(server.URL, "http"), nil)
	require.NoError(t, err)
	defer conn.Close()
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Millisecond)
	defer cancel()
	require.ErrorIs(t, drain.Wait(ctx), context.DeadlineExceeded)
	select {
	case <-finished:
	case <-time.After(time.Second):
		t.Fatal("deadline did not close the tracked socket")
	}
	require.NoError(t, drain.Wait(context.Background()))
}

func TestWebSocketDrainAwaitsFinalBookkeepingAfterSocketClose(t *testing.T) {
	drain := NewWebSocketDrain()
	closed := make(chan struct{})
	finish := make(chan struct{})
	upgrader := websocket.Upgrader{}
	server := httptest.NewServer(drain.Wrap(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		conn, err := upgrader.Upgrade(w, r, nil)
		if err != nil {
			return
		}
		_ = conn.Close()
		close(closed)
		<-finish
	})))
	defer server.Close()
	conn, _, err := websocket.DefaultDialer.Dial("ws"+strings.TrimPrefix(server.URL, "http"), nil)
	require.NoError(t, err)
	defer conn.Close()
	<-closed
	ctx, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()
	waited := make(chan error, 1)
	go func() { waited <- drain.Wait(ctx) }()
	select {
	case err := <-waited:
		close(finish)
		t.Fatalf("drain returned before final bookkeeping: %v", err)
	case <-time.After(20 * time.Millisecond):
	}
	close(finish)
	require.NoError(t, <-waited)
}

func TestWebSocketDrainRejectsUpgradesWithoutWrappingOrdinaryHTTP(t *testing.T) {
	drain := NewWebSocketDrain()
	drain.Begin()
	called := false
	wrapped := drain.Wrap(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		called = true
		if _, ok := w.(*drainingWebSocketWriter); ok {
			t.Error("ordinary HTTP must retain its original writer")
		}
		w.WriteHeader(http.StatusNoContent)
	}))
	request := httptest.NewRequest(http.MethodGet, "/v1/responses", nil)
	request.Header.Set("Connection", "Upgrade")
	request.Header.Set("Upgrade", "websocket")
	recorder := httptest.NewRecorder()
	wrapped.ServeHTTP(recorder, request)
	require.Equal(t, http.StatusServiceUnavailable, recorder.Code)
	require.False(t, called)
	recorder = httptest.NewRecorder()
	wrapped.ServeHTTP(recorder, httptest.NewRequest(http.MethodGet, "/health", nil))
	require.True(t, called)
	require.Equal(t, http.StatusNoContent, recorder.Code)
	require.False(t, errors.Is(drain.Wait(context.Background()), context.DeadlineExceeded))
}
