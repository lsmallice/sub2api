//go:build unit

package middleware

import (
	"context"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/Wei-Shaw/sub2api/internal/config"
	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
)

func TestAdminRoleFullAccessAuthenticatedRoutes(t *testing.T) {
	t.Setenv("SUB2API_ADMIN_ROLE_FULL_ACCESS", "true")
	gin.SetMode(gin.TestMode)
	cfg := &config.Config{JWT: config.JWTConfig{Secret: "role-admin-test-signing-key", ExpireHour: 1}, Security: config.SecurityConfig{AccountPoolOwnerUserID: 1}}
	auth := service.NewAuthService(nil, nil, nil, nil, cfg, nil, nil, nil, nil, nil, nil, nil, nil)
	for _, id := range []int64{1, 7, 41} {
		user := &service.User{ID: id, Role: service.RoleAdmin, Status: service.StatusActive}
		users := service.NewUserService(&stubUserRepo{getByID: func(context.Context, int64) (*service.User, error) { return user, nil }}, nil, nil, nil)
		token, err := auth.GenerateToken(t.Context(), user)
		require.NoError(t, err)
		router := gin.New()
		router.Use(gin.HandlerFunc(NewAdminAuthMiddleware(auth, users, nil, nil, cfg)))
		for _, path := range []string{"/api/v1/admin/users", "/api/v1/admin/accounts", "/api/v1/admin/settings", "/api/v1/admin/ops/ws/realtime"} {
			router.GET(path, func(c *gin.Context) {
				require.True(t, IsPrimaryAdmin(c))
				require.False(t, IsAdminObserver(c))
				actor, full, ok := service.AccountOwnerScopeDetail(c.Request.Context())
				require.True(t, ok)
				require.True(t, full)
				require.Equal(t, id, actor)
				c.Status(http.StatusOK)
			})
			request := httptest.NewRequest(http.MethodGet, path, nil)
			if path == "/api/v1/admin/ops/ws/realtime" {
				request.Header.Set("Connection", "Upgrade")
				request.Header.Set("Upgrade", "websocket")
				request.Header.Set("Sec-WebSocket-Protocol", "sub2api-admin, jwt."+token)
			} else {
				request.Header.Set("Authorization", "Bearer "+token)
			}
			w := httptest.NewRecorder()
			router.ServeHTTP(w, request)
			require.Equal(t, http.StatusOK, w.Code, "id=%d path=%s body=%s", id, path, w.Body.String())
		}
		for _, tc := range []struct {
			change func()
			status int
		}{
			{func() { user.Role = service.RoleUser }, http.StatusForbidden},
			{func() { user.Role = service.RoleAdmin; user.Status = service.StatusDisabled }, http.StatusUnauthorized},
		} {
			tc.change()
			request := httptest.NewRequest(http.MethodGet, "/api/v1/admin/settings", nil)
			request.Header.Set("Authorization", "Bearer "+token)
			w := httptest.NewRecorder()
			router.ServeHTTP(w, request)
			require.Equal(t, tc.status, w.Code)
		}
	}
}

func TestAdminRoleFullAccessRejectsPersonalAPIKey(t *testing.T) {
	t.Setenv("SUB2API_ADMIN_ROLE_FULL_ACCESS", "true")
	w := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(w)
	c.Request = httptest.NewRequest(http.MethodGet, "/api/v1/admin/settings", nil)
	c.Set(string(ContextKeyUser), AuthSubject{UserID: 7})
	c.Set(string(ContextKeyUserRole), service.RoleAdmin)
	c.Set("auth_method", service.AuditAuthMethodUserAPIKey)
	require.False(t, IsPrimaryAdmin(c))
	require.False(t, enforceAdminObserverAccess(c))
	require.Equal(t, http.StatusForbidden, w.Code)
}
