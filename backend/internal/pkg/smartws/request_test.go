package smartws

import (
	"io"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/gorilla/websocket"
	"github.com/stretchr/testify/require"
)

// The gateway already read the request body to inspect it. Handing the prepared
// frame to the pool must make the pool skip its own full read of the same body;
// otherwise a 16 MiB request is copied and decoded twice before dispatch.
func TestWireMessageSkipsBodyRead(t *testing.T) {
	received := make(chan string, 1)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		ws, err := (&websocket.Upgrader{}).Upgrade(w, r, nil)
		if err != nil {
			return
		}
		defer func() { _ = ws.Close() }()
		_, data, err := ws.ReadMessage()
		if err != nil {
			return
		}
		received <- string(data)
		if ws.WriteMessage(websocket.TextMessage, []byte(`{"type":"response.created","response":{"id":"resp_wire"}}`)) != nil {
			return
		}
		_ = ws.WriteMessage(websocket.TextMessage, []byte(`{"type":"response.completed","response":{"id":"resp_wire","status":"completed"}}`))
		_, _, _ = ws.ReadMessage()
	}))
	defer server.Close()
	pool := testPool(t)
	var reads atomic.Int32
	body := `{"model":"ignored","input":"from-body"}`
	req, err := http.NewRequest(http.MethodPost, server.URL, strings.NewReader(body))
	require.NoError(t, err)
	req.GetBody = func() (io.ReadCloser, error) {
		reads.Add(1)
		return io.NopCloser(strings.NewReader(body)), nil
	}
	req.Header.Set("Authorization", "Bearer local-test")
	wire := []byte(`{"input":"from-wire","model":"test","type":"response.create"}`)
	resp, handled, err := pool.TryWithOptions(req, "", "scope", Options{AllowTarget: true, WireMessage: wire})
	require.True(t, handled)
	require.NoError(t, err)
	data, readErr := io.ReadAll(resp.Body)
	require.NoError(t, readErr)
	require.NoError(t, resp.Body.Close())
	require.Contains(t, string(data), "response.completed")
	require.Zero(t, reads.Load(), "a prepared frame must not be read again from the request body")
	require.Equal(t, string(wire), <-received)
}

// A write may legitimately take longer than a TCP handshake: a governed request
// body can be 16 MiB. Reusing the handshake budget aborts healthy uploads on any
// link slower than roughly 3 MB/s.
func TestWriteDeadlineUsesWriteTimeoutNotHandshake(t *testing.T) {
	done := make(chan struct{})
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		ws, err := (&websocket.Upgrader{}).Upgrade(w, r, nil)
		if err != nil {
			return
		}
		defer func() { _ = ws.Close() }()
		// Never read: the client's socket buffers fill and its write blocks.
		select {
		case <-done:
		case <-time.After(30 * time.Second):
		}
	}))
	defer func() {
		close(done)
		server.Close()
	}()
	c := defaultPoolConfig()
	c.write = 200 * time.Millisecond
	pool := newPool(c)
	defer pool.Close()
	pad := strings.Repeat("a", 15<<20)
	wire := []byte(`{"type":"response.create","input":"` + pad + `"}`)
	req, err := http.NewRequest(http.MethodPost, server.URL, strings.NewReader(`{}`))
	require.NoError(t, err)
	req.Header.Set("Authorization", "Bearer local-test")
	started := time.Now()
	resp, handled, err := pool.TryWithOptions(req, "", "scope", Options{AllowTarget: true, WireMessage: wire})
	require.True(t, handled)
	require.Nil(t, resp)
	var sent *SentError
	require.ErrorAs(t, err, &sent)
	require.True(t, sent.TransportFailure)
	require.Less(t, time.Since(started), 2*time.Second, "the write budget must not be the handshake budget")
}

// Every object used to allocate its own duplicate-key map. A large request has
// thousands of objects, so that allocation dominated validateJSON. The key count
// is held equal across the two inputs below; only the object count differs.
func TestValidateJSONKeySetIsAllocatedPerDepthNotPerObject(t *testing.T) {
	const keys = 400
	manyObjects := []byte("[" + strings.Repeat(`{"k":"v"},`, keys-1) + `{"k":"v"}]`)
	singleObject := make([]byte, 0, keys*12)
	singleObject = append(singleObject, '{')
	for i := 0; i < keys; i++ {
		if i > 0 {
			singleObject = append(singleObject, ',')
		}
		singleObject = append(singleObject, `"k`...)
		singleObject = append(singleObject, strconv.Itoa(i)...)
		singleObject = append(singleObject, []byte(`":1`)...)
	}
	singleObject = append(singleObject, '}')
	require.NoError(t, validateJSON(manyObjects))
	require.NoError(t, validateJSON(singleObject))
	many := testing.AllocsPerRun(20, func() { _ = validateJSON(manyObjects) })
	single := testing.AllocsPerRun(20, func() { _ = validateJSON(singleObject) })
	require.Less(t, many-single, float64(64),
		"per-object key tracking must be reused across objects (many=%v single=%v)", many, single)
}

func TestValidateJSONRejectsDuplicateKeysAtDepth(t *testing.T) {
	for _, tc := range []struct {
		name   string
		body   string
		reject bool
	}{
		{"top level", `{"model":"a","model":"b"}`, true},
		{"nested object", `{"input":[{"role":"user","role":"user"}]}`, true},
		{"duplicate across objects", `[{"a":1},{"a":2}]`, false},
		{"duplicate across depths", `{"a":{"a":1}}`, false},
		{"arrays", `{"a":[1,2,3],"b":[[1],[2]]}`, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			err := validateJSON([]byte(tc.body))
			if tc.reject {
				require.ErrorContains(t, err, "duplicate JSON field")
				return
			}
			require.NoError(t, err)
		})
	}
}

// The documented ceiling for a single upstream frame is 16 MiB. The package
// default is what an operator gets without an override, so it must match.
func TestDefaultFrameLimitMatchesDocumentedCeiling(t *testing.T) {
	pool := NewPool()
	defer pool.Close()
	require.EqualValues(t, 16<<20, pool.Stats()["frame_limit_bytes"])
}

func TestWriteTimeoutEnvironment(t *testing.T) {
	t.Setenv("SMARTWS_WRITE_TIMEOUT_MS", "1500")
	pool, err := NewPoolFromEnv()
	require.NoError(t, err)
	defer pool.Close()
	require.EqualValues(t, 1500, pool.Stats()["write_timeout_ms"])

	t.Setenv("SMARTWS_WRITE_TIMEOUT_MS", "250")
	_, err = NewPoolFromEnv()
	require.ErrorContains(t, err, "SMARTWS_WRITE_TIMEOUT_MS")

	t.Setenv("NATIVE_SMARTWS_WRITE_TIMEOUT_MS", "9000")
	beta, err := NewBetaPoolFromEnv()
	require.NoError(t, err)
	defer beta.Close()
	require.EqualValues(t, 9000, beta.Stats()["write_timeout_ms"])
}

// An account dialing a new connection while an idle socket already exists under
// a different identity key is the only direct evidence that the identity key is
// too specific. The counter must be visible before anyone rewrites that model.
func TestIdentityMissReportsIdleSocketUnderAnotherKey(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		ws, err := (&websocket.Upgrader{}).Upgrade(w, r, nil)
		if err != nil {
			return
		}
		defer func() { _ = ws.Close() }()
		for {
			if _, _, err := ws.ReadMessage(); err != nil {
				return
			}
			if ws.WriteMessage(websocket.TextMessage, []byte(`{"type":"response.created","response":{"id":"resp_idle"}}`)) != nil {
				return
			}
			if ws.WriteMessage(websocket.TextMessage, []byte(`{"type":"response.completed","response":{"id":"resp_idle","status":"completed"}}`)) != nil {
				return
			}
		}
	}))
	defer server.Close()
	pool := testPool(t)
	turn := func(scope string) {
		req, err := http.NewRequest(http.MethodPost, server.URL, strings.NewReader(`{"model":"test","input":"hello"}`))
		require.NoError(t, err)
		req.Header.Set("Authorization", "Bearer local-test")
		resp, handled, err := pool.TryWithOptions(req, "", scope, Options{AllowTarget: true})
		require.True(t, handled)
		require.NoError(t, err)
		_, err = io.ReadAll(resp.Body)
		require.NoError(t, err)
		require.NoError(t, resp.Body.Close())
	}
	turn("scope-a")
	require.Zero(t, pool.Stats()["identity_miss_idle_socket"], "a cold account has no idle socket to miss")
	turn("scope-b")
	require.EqualValues(t, 1, pool.Stats()["identity_miss_idle_socket"])
}
