//go:build unit

package admin

import (
	"encoding/json"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/Wei-Shaw/sub2api/internal/pkg/adminroutepolicy"
	"github.com/Wei-Shaw/sub2api/internal/server/middleware"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
)

func TestDeploymentUnixBridgeActorAndZeroTraffic(t *testing.T) {
	gin.SetMode(gin.TestMode)
	directory, err := os.MkdirTemp("/tmp", "deploy-test-")
	require.NoError(t, err)
	t.Cleanup(func() { _ = os.RemoveAll(directory) })
	socket := filepath.Join(directory, "control.sock")
	listener, err := net.Listen("unix", socket)
	require.NoError(t, err)
	seen := make(chan deploymentAction, 1)
	server := &http.Server{Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		require.Equal(t, "/actions", r.URL.Path)
		var body deploymentAction
		require.NoError(t, json.NewDecoder(r.Body).Decode(&body))
		seen <- body
		w.WriteHeader(http.StatusAccepted)
		_, _ = w.Write([]byte(`{"id":"operation-1234567890","status":"queued"}`))
	})}
	go server.Serve(listener)
	t.Cleanup(func() { _ = server.Close() })
	t.Setenv("DEPLOYMENT_CONTROL_SOCKET", socket)
	h := &SystemHandler{deploy: newDeploymentClient()}
	w := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(w)
	c.Set(string(middleware.ContextKeyUser), middleware.AuthSubject{UserID: 42})
	c.Request = httptest.NewRequest("POST", "/", strings.NewReader(`{"action":"traffic","slot":"blue","percent":0,"request_id":"operation-1234567890","revision":3,"actor_id":1}`))
	h.DeploymentAction(c)
	require.Equal(t, 200, w.Code)
	body := <-seen
	require.EqualValues(t, 42, body.ActorID)
	require.Equal(t, 0, body.Percent)
}

func TestDeploymentRejectsUnauthenticatedMalformedAndArbitraryCommands(t *testing.T) {
	gin.SetMode(gin.TestMode)
	for _, body := range []string{
		`{"action":"shell","request_id":"operation-1234567890","revision":1}`,
		`{"action":"prepare","tag":"../../escape","request_id":"operation-1234567890","revision":1}`,
		`{"action":"pause","request_id":"operation-1234567890","revision":1,"shell":"id"}`,
		`{"action":"pause","request_id":"operation-1234567890","revision":1} {}`,
	} {
		w := httptest.NewRecorder()
		c, _ := gin.CreateTestContext(w)
		c.Request = httptest.NewRequest("POST", "/", strings.NewReader(body))
		c.Set(string(middleware.ContextKeyUser), middleware.AuthSubject{UserID: 42})
		(&SystemHandler{}).DeploymentAction(c)
		require.Equal(t, 400, w.Code, body)
	}
	w := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(w)
	c.Request = httptest.NewRequest("POST", "/", strings.NewReader(`{}`))
	(&SystemHandler{}).DeploymentAction(c)
	require.Equal(t, 401, w.Code)
}

func TestDeploymentRouteRequiresStepUpOnlyForWrites(t *testing.T) {
	for _, path := range []string{"/api/v1/admin/system/deployments", "/api/v1/admin/system/deployments/releases"} {
		policy, ok := adminroutepolicy.Resolve("GET", path)
		require.True(t, ok)
		require.Equal(t, adminroutepolicy.ClassSecretFree, policy.Class)
	}
	policy, ok := adminroutepolicy.Resolve("POST", "/api/v1/admin/system/deployments/actions")
	require.True(t, ok)
	require.Equal(t, adminroutepolicy.ClassStepUpRequired, policy.Class)
}
