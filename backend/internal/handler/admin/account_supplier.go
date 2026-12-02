package admin

import (
	"errors"
	"net/http"
	"strconv"

	"github.com/Wei-Shaw/sub2api/internal/pkg/response"
	"github.com/Wei-Shaw/sub2api/internal/server/middleware"
	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/gin-gonic/gin"
)

type AccountSupplierHandler struct {
	svc *service.AccountSupplierService
}

func NewAccountSupplierHandler(svc *service.AccountSupplierService) *AccountSupplierHandler {
	return &AccountSupplierHandler{svc: svc}
}

func procurementResponseError(c *gin.Context, err error) {
	var protocol *service.SupplierProtocolError
	if errors.As(err, &protocol) {
		if protocol.RetryAfter > 0 {
			c.Header("Retry-After", strconv.FormatInt(int64(protocol.RetryAfter.Seconds()), 10))
		}
		response.ErrorWithDetails(c, http.StatusBadGateway, "supplier request unavailable; original orders remain recoverable", protocol.Code, nil)
		return
	}
	response.ErrorFrom(c, err)
}

func (h *AccountSupplierHandler) available(c *gin.Context) bool {
	if !procurementAdminAllowed(c) {
		return false
	}
	if h == nil || h.svc == nil {
		response.Error(c, http.StatusServiceUnavailable, "supplier service unavailable")
		return false
	}
	return true
}

func procurementAdminAllowed(c *gin.Context) bool {
	if !middleware.IsPrimaryAdmin(c) || c.GetString("auth_method") != "jwt" {
		response.Forbidden(c, "Full administrator session required")
		return false
	}
	c.Header("Cache-Control", "no-store")
	return true
}

func procurementNumericID(c *gin.Context, optional bool) (int64, bool) {
	raw := c.Param("id")
	if optional && raw == "" {
		return 0, true
	}
	id, err := strconv.ParseInt(raw, 10, 64)
	if err != nil || id <= 0 {
		response.BadRequest(c, "invalid id")
		return 0, false
	}
	return id, true
}

func (h *AccountSupplierHandler) List(c *gin.Context) {
	if !h.available(c) {
		return
	}
	items, err := h.svc.List(c.Request.Context())
	if err != nil {
		procurementResponseError(c, err)
		return
	}
	response.Success(c, gin.H{"items": items})
}

func (h *AccountSupplierHandler) Save(c *gin.Context) {
	if !h.available(c) {
		return
	}
	id, ok := procurementNumericID(c, true)
	if !ok {
		return
	}
	var in service.AccountSupplierInput
	c.Request.Body = http.MaxBytesReader(c.Writer, c.Request.Body, 64<<10)
	if err := c.ShouldBindJSON(&in); err != nil {
		response.BadRequest(c, "invalid supplier configuration")
		return
	}
	out, err := h.svc.Save(c.Request.Context(), id, in)
	if err != nil {
		procurementResponseError(c, err)
		return
	}
	if id == 0 {
		response.Created(c, out)
	} else {
		response.Success(c, out)
	}
}

func (h *AccountSupplierHandler) Catalog(c *gin.Context) {
	if !h.available(c) {
		return
	}
	id, ok := procurementNumericID(c, false)
	if !ok {
		return
	}
	out, err := h.svc.Catalog(c.Request.Context(), id)
	if err != nil {
		procurementResponseError(c, err)
		return
	}
	response.Success(c, out)
}

func (h *AccountSupplierHandler) Identity(c *gin.Context) {
	if !h.available(c) {
		return
	}
	id, ok := procurementNumericID(c, false)
	if !ok {
		return
	}
	out, err := h.svc.Identity(c.Request.Context(), id)
	if err != nil {
		procurementResponseError(c, err)
		return
	}
	response.Success(c, out)
}

func (h *AccountSupplierHandler) Presets(c *gin.Context) {
	if !procurementAdminAllowed(c) {
		return
	}
	response.Success(c, gin.H{"items": service.AccountSupplierPresets()})
}
