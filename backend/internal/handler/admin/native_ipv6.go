package admin

import (
	"context"

	"github.com/Wei-Shaw/sub2api/internal/handler/dto"
	"github.com/Wei-Shaw/sub2api/internal/pkg/nativeipv6"
	"github.com/Wei-Shaw/sub2api/internal/pkg/response"
	"github.com/Wei-Shaw/sub2api/internal/server/middleware"
	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/gin-gonic/gin"
)

func (h *ProxyHandler) ipv6Controller(c *gin.Context) (*service.NativeIPv6Controller, bool) {
	if !middleware.IsPrimaryAdmin(c) {
		response.Forbidden(c, "Full administrator access required")
		return nil, false
	}
	p, ok := h.adminService.(interface {
		NativeIPv6() *service.NativeIPv6Controller
	})
	if !ok {
		response.Error(c, 503, "Ipv6 is unavailable")
		return nil, false
	}
	return p.NativeIPv6(), true
}

func (h *ProxyHandler) NativeIPv6Status(c *gin.Context) {
	p, ok := h.ipv6Controller(c)
	if !ok {
		return
	}
	status, err := p.Status(c.Request.Context())
	if err != nil {
		response.ErrorFrom(c, err)
		return
	}
	response.Success(c, status)
}

func (h *ProxyHandler) NativeIPv6Save(c *gin.Context) {
	p, ok := h.ipv6Controller(c)
	if !ok {
		return
	}
	var policy nativeipv6.Policy
	if err := c.ShouldBindJSON(&policy); err != nil {
		response.BadRequest(c, "Invalid Ipv6 settings")
		return
	}
	result, err := p.SavePolicy(c.Request.Context(), policy)
	if err != nil {
		response.ErrorFrom(c, err)
		return
	}
	response.Success(c, result)
}

func (h *ProxyHandler) NativeIPv6Allocate(c *gin.Context) {
	p, ok := h.ipv6Controller(c)
	if !ok {
		return
	}
	var req struct {
		Operation string `json:"operation" binding:"required,uuid"`
	}
	if err := c.ShouldBindJSON(&req); err != nil {
		response.BadRequest(c, "A UUID allocation operation is required")
		return
	}
	executeAdminIdempotentJSON(c, "admin.proxies.ipv6.allocate", req, service.DefaultWriteIdempotencyTTL(), func(ctx context.Context) (any, error) {
		proxy, err := p.Allocate(ctx, "manual:"+req.Operation)
		if err != nil {
			return nil, err
		}
		return dto.ProxyFromServiceAdmin(proxy), nil
	})
}
