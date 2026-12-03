package routes

import (
	"github.com/Wei-Shaw/sub2api/internal/handler"
	"github.com/gin-gonic/gin"
)

func registerBetaOperationsRoutes(admin *gin.RouterGroup, h *handler.Handlers) {
	if v := h.Admin.AccountOperations; v != nil {
		r := admin.Group("/account-operations")
		r.GET("/config", v.GetConfig)
		r.PUT("/config", v.SaveConfig)
		r.GET("/snapshot", v.Snapshot)
		r.GET("/events", v.Events)
		r.POST("/accounts/:id/recover", v.Recover)
	}
	if v := h.Admin.NativeSmartWS; v != nil {
		admin.GET("/gateway/native-smartws", v.Status)
		admin.GET("/account-operations/transport", v.Status)
	}
	if v := h.Admin.AccountSupplier; v != nil {
		r := admin.Group("/account-suppliers")
		r.GET("", v.List)
		r.POST("", v.Save)
		r.PUT("/:id", v.Save)
		r.GET("/presets", v.Presets)
		r.GET("/:id/catalog", v.Catalog)
		r.GET("/:id/identity", v.Identity)
	}
	if v := h.Admin.AccountProcurement; v != nil {
		r := admin.Group("/account-procurement")
		r.GET("/config", v.GetConfig)
		r.PUT("/config", v.SaveConfig)
		r.GET("/rules", v.Rules)
		r.POST("/rules", v.SaveRule)
		r.PUT("/rules/:id", v.SaveRule)
		r.GET("/forecasts", v.Forecasts)
		r.GET("/orders", v.Orders)
		r.POST("/orders", v.Purchase)
		r.POST("/orders/:id/unblock", v.Unblock)
		r.GET("/budgets", v.Budgets)
	}
}
