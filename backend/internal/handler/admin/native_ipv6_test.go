//go:build unit

package admin

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/Wei-Shaw/sub2api/internal/server/middleware"
	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
)

type nativeAdminTestService struct{ service.AdminService }

func (nativeAdminTestService) NativeIPv6() *service.NativeIPv6Controller { return nil }

func TestNativeIPv6AdminBoundary(t *testing.T) {
	t.Setenv("SUB2API_ADMIN_ROLE_FULL_ACCESS", "true")
	gin.SetMode(gin.TestMode)
	h := NewProxyHandler(nativeAdminTestService{})
	for _, actor := range []struct {
		name, role, method string
		id                 int64
		allowed            bool
	}{
		{"anonymous", "", "", 0, false},
		{"user", "user", "", 4, false},
		{"scoped-key", "admin", service.AuditAuthMethodUserAPIKey, 1, false},
		{"primary-admin", "admin", "", 1, true},
		{"other-admin", "admin", "", 4, true},
	} {
		t.Run(actor.name, func(t *testing.T) {
			r := gin.New()
			r.Use(func(c *gin.Context) {
				if actor.id > 0 {
					c.Set(string(middleware.ContextKeyUser), middleware.AuthSubject{UserID: actor.id})
				}
				c.Set(string(middleware.ContextKeyUserRole), actor.role)
				c.Set("auth_method", actor.method)
			})
			r.GET("/status", h.NativeIPv6Status)
			r.PUT("/settings", h.NativeIPv6Save)
			r.POST("/allocate", h.NativeIPv6Allocate)
			for method, path := range map[string]string{"GET": "/status", "PUT": "/settings", "POST": "/allocate"} {
				w := httptest.NewRecorder()
				req := httptest.NewRequest(method, path, strings.NewReader("{}"))
				req.Header.Set("Content-Type", "application/json")
				r.ServeHTTP(w, req)
				if !actor.allowed {
					require.Equal(t, http.StatusForbidden, w.Code, path)
				} else if method == "GET" {
					require.Equal(t, http.StatusOK, w.Code)
				} else {
					require.Equal(t, http.StatusBadRequest, w.Code, path)
				}
			}
		})
	}
}
