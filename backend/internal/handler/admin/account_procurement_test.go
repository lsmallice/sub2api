package admin

import (
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/Wei-Shaw/sub2api/internal/server/middleware"
	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
)

func TestAccountProcurementHandlersDenyNonInteractiveAdmin(t *testing.T) {
	gin.SetMode(gin.TestMode)
	supplier := &AccountSupplierHandler{}
	procurement := &AccountProcurementHandler{}
	for _, auth := range []struct {
		id           int64
		role, method string
	}{
		{9, "user", "jwt"}, {9, "admin", "jwt"}, {1, "admin", service.AuditAuthMethodAdminAPIKey}, {1, "admin", service.AuditAuthMethodScopedAdminAPIKey}, {1, "admin", service.AuditAuthMethodUserAPIKey}, {0, "", ""},
	} {
		for _, fn := range []gin.HandlerFunc{supplier.List, supplier.Save, supplier.Catalog, supplier.Identity, supplier.Presets, procurement.GetConfig, procurement.SaveConfig, procurement.Rules, procurement.SaveRule, procurement.Forecasts, procurement.Orders, procurement.Purchase, procurement.Unblock, procurement.Budgets} {
			router := gin.New()
			router.POST("/test", func(c *gin.Context) {
				c.Set(string(middleware.ContextKeyUser), middleware.AuthSubject{UserID: auth.id})
				c.Set(string(middleware.ContextKeyUserRole), auth.role)
				c.Set("auth_method", auth.method)
				fn(c)
			})
			response := httptest.NewRecorder()
			router.ServeHTTP(response, httptest.NewRequest(http.MethodPost, "/test", nil))
			require.Equal(t, http.StatusForbidden, response.Code, auth)
		}
	}
}
