package admin

import (
	"errors"
	"net/http"
	"strconv"
	"strings"

	"github.com/Wei-Shaw/sub2api/internal/pkg/response"
	"github.com/Wei-Shaw/sub2api/internal/server/middleware"
	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/gin-gonic/gin"
)

type AccountOperationsHandler struct {
	svc *service.AccountOperationsService
}

func NewAccountOperationsHandler(svc *service.AccountOperationsService) *AccountOperationsHandler {
	return &AccountOperationsHandler{svc: svc}
}
func (h *AccountOperationsHandler) Engine() *service.AccountOperationsService {
	if h == nil {
		return nil
	}
	return h.svc
}
func (h *AccountOperationsHandler) Stop() {
	if h != nil && h.svc != nil {
		h.svc.Stop()
	}
}
func (h *AccountOperationsHandler) allow(c *gin.Context) bool {
	if !middleware.IsPrimaryAdmin(c) {
		response.Forbidden(c, "Primary administrator access required")
		return false
	}
	if h == nil || h.svc == nil {
		response.Error(c, http.StatusServiceUnavailable, "Account operations unavailable")
		return false
	}
	return true
}
func accountOperationsError(c *gin.Context, err error) {
	if errors.Is(err, service.ErrAccountOperationsConflict) {
		response.Error(c, http.StatusConflict, "Account operations changed; reload configuration or pause ownership")
		return
	}
	if errors.Is(err, service.ErrAccountOperationsInvalid) || errors.Is(err, service.ErrAdmissionReview) {
		response.BadRequest(c, "Invalid configuration or missing fresh verified recovery evidence")
		return
	}
	response.Error(c, http.StatusServiceUnavailable, "Account operations unavailable")
}
func (h *AccountOperationsHandler) GetConfig(c *gin.Context) {
	if !h.allow(c) {
		return
	}
	v, err := h.svc.GetConfig(c.Request.Context())
	if err != nil {
		accountOperationsError(c, err)
		return
	}
	response.Success(c, v)
}
func (h *AccountOperationsHandler) SaveConfig(c *gin.Context) {
	if !h.allow(c) {
		return
	}
	var v service.AccountOperationsConfig
	if c.ShouldBindJSON(&v) != nil {
		response.BadRequest(c, "Invalid account operations settings")
		return
	}
	out, err := h.svc.SaveConfig(c.Request.Context(), v)
	if err != nil {
		accountOperationsError(c, err)
		return
	}
	response.Success(c, out)
}
func (h *AccountOperationsHandler) Snapshot(c *gin.Context) {
	if !h.allow(c) {
		return
	}
	groups := []int64{}
	if raw := c.Query("group_ids"); raw != "" {
		for _, text := range strings.Split(raw, ",") {
			id, err := strconv.ParseInt(text, 10, 64)
			if err != nil || id <= 0 {
				response.BadRequest(c, "Invalid group IDs")
				return
			}
			groups = append(groups, id)
		}
	}
	out, err := h.svc.Snapshot(c.Request.Context(), groups)
	if err != nil {
		accountOperationsError(c, err)
		return
	}
	response.Success(c, out)
}
func (h *AccountOperationsHandler) Events(c *gin.Context) {
	if !h.allow(c) {
		return
	}
	before, err := strconv.ParseInt(c.DefaultQuery("before_id", "0"), 10, 64)
	if err != nil {
		response.BadRequest(c, "Invalid event cursor")
		return
	}
	limit, err := strconv.Atoi(c.DefaultQuery("limit", "50"))
	if err != nil {
		response.BadRequest(c, "Invalid event limit")
		return
	}
	out, err := h.svc.Events(c.Request.Context(), before, limit)
	if err != nil {
		accountOperationsError(c, err)
		return
	}
	response.Success(c, out)
}
func (h *AccountOperationsHandler) Recover(c *gin.Context) {
	if !h.allow(c) {
		return
	}
	id, err := strconv.ParseInt(c.Param("id"), 10, 64)
	if err != nil {
		response.BadRequest(c, "Invalid account ID")
		return
	}
	var request service.AccountOperationsRecovery
	if c.ShouldBindJSON(&request) != nil {
		response.BadRequest(c, "Confirm the current owned pause")
		return
	}
	if err = h.svc.Recover(c.Request.Context(), id, request); err != nil {
		accountOperationsError(c, err)
		return
	}
	response.Success(c, gin.H{"ok": true})
}
