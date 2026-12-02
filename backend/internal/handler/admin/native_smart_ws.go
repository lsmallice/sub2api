package admin

import (
	"github.com/Wei-Shaw/sub2api/internal/pkg/response"
	"github.com/Wei-Shaw/sub2api/internal/server/middleware"
	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/gin-gonic/gin"
)

type NativeSmartWSHandler struct {
	gateway *service.OpenAIGatewayService
}

func NewNativeSmartWSHandler(gateway *service.OpenAIGatewayService) *NativeSmartWSHandler {
	return &NativeSmartWSHandler{gateway: gateway}
}

func (h *NativeSmartWSHandler) Status(c *gin.Context) {
	if !middleware.IsPrimaryAdmin(c) {
		response.Forbidden(c, "Administrator access required")
		return
	}
	if h.gateway == nil {
		response.Success(c, gin.H{"enabled": false, "available": false})
		return
	}
	response.Success(c, h.gateway.NativeSmartWSStats())
}
