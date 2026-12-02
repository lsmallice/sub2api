package admin

import (
	"net/http"
	"strconv"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/pkg/response"
	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/gin-gonic/gin"
	"github.com/google/uuid"
)

type AccountProcurementHandler struct {
	svc *service.AccountProcurementService
}

func NewAccountProcurementHandler(svc *service.AccountProcurementService) *AccountProcurementHandler {
	return &AccountProcurementHandler{svc: svc}
}

func (h *AccountProcurementHandler) available(c *gin.Context) bool {
	if !procurementAdminAllowed(c) {
		return false
	}
	if h == nil || h.svc == nil {
		response.Error(c, http.StatusServiceUnavailable, "procurement service unavailable")
		return false
	}
	return true
}

func (h *AccountProcurementHandler) Stop() {
	if h != nil && h.svc != nil {
		h.svc.Stop()
	}
}

func procurementBind(c *gin.Context, out any) bool {
	c.Request.Body = http.MaxBytesReader(c.Writer, c.Request.Body, 64<<10)
	if err := c.ShouldBindJSON(out); err != nil {
		response.BadRequest(c, "invalid procurement request")
		return false
	}
	return true
}

func (h *AccountProcurementHandler) GetConfig(c *gin.Context) {
	if !h.available(c) {
		return
	}
	out, err := h.svc.Config(c.Request.Context())
	if err != nil {
		procurementResponseError(c, err)
		return
	}
	response.Success(c, out)
}
func (h *AccountProcurementHandler) SaveConfig(c *gin.Context) {
	if !h.available(c) {
		return
	}
	var in service.AccountProcurementConfig
	if !procurementBind(c, &in) {
		return
	}
	out, err := h.svc.SaveConfig(c.Request.Context(), in)
	if err != nil {
		procurementResponseError(c, err)
		return
	}
	response.Success(c, out)
}
func (h *AccountProcurementHandler) Rules(c *gin.Context) {
	if !h.available(c) {
		return
	}
	out, err := h.svc.Rules(c.Request.Context())
	if err != nil {
		procurementResponseError(c, err)
		return
	}
	response.Success(c, gin.H{"items": out})
}
func (h *AccountProcurementHandler) SaveRule(c *gin.Context) {
	if !h.available(c) {
		return
	}
	id, ok := procurementNumericID(c, true)
	if !ok {
		return
	}
	var in service.AccountProcurementRule
	if !procurementBind(c, &in) {
		return
	}
	in.ID = id
	out, err := h.svc.SaveRule(c.Request.Context(), in)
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
func (h *AccountProcurementHandler) Forecasts(c *gin.Context) {
	if !h.available(c) {
		return
	}
	rules, err := h.svc.Rules(c.Request.Context())
	if err != nil {
		procurementResponseError(c, err)
		return
	}
	out := make([]service.AccountProcurementForecast, 0, len(rules))
	for _, rule := range rules {
		forecast, err := h.svc.Forecast(c.Request.Context(), rule)
		if err != nil {
			procurementResponseError(c, err)
			return
		}
		out = append(out, *forecast)
	}
	response.Success(c, gin.H{"items": out})
}
func (h *AccountProcurementHandler) Orders(c *gin.Context) {
	if !h.available(c) {
		return
	}
	q := service.ProcurementOrderQuery{Limit: 50}
	if raw := c.Query("limit"); raw != "" {
		value, err := strconv.Atoi(raw)
		if err != nil || value < 1 || value > 200 {
			response.BadRequest(c, "invalid limit")
			return
		}
		q.Limit = value
	}
	if raw := c.Query("before"); raw != "" {
		value, err := time.Parse(time.RFC3339Nano, raw)
		if err != nil {
			response.BadRequest(c, "invalid cursor")
			return
		}
		q.Before = value
	}
	if raw := c.Query("before_id"); raw != "" {
		if _, err := uuid.Parse(raw); err != nil || q.Before.IsZero() {
			response.BadRequest(c, "invalid cursor id")
			return
		}
		q.BeforeID = raw
	}
	for key, target := range map[string]*int64{"rule_id": &q.RuleID, "channel_id": &q.ChannelID} {
		if raw := c.Query(key); raw != "" {
			value, err := strconv.ParseInt(raw, 10, 64)
			if err != nil || value <= 0 {
				response.BadRequest(c, "invalid filter")
				return
			}
			*target = value
		}
	}
	items, err := h.svc.Orders(c.Request.Context(), q)
	if err != nil {
		procurementResponseError(c, err)
		return
	}
	next := ""
	nextID := ""
	if len(items) == q.Limit {
		next = items[len(items)-1].CreatedAt.Format(time.RFC3339Nano)
		nextID = items[len(items)-1].ID
	}
	response.Success(c, gin.H{"items": items, "next_before": next, "next_before_id": nextID})
}
func (h *AccountProcurementHandler) Purchase(c *gin.Context) {
	if !h.available(c) {
		return
	}
	var in service.AccountProcurementPurchase
	if !procurementBind(c, &in) {
		return
	}
	out, err := h.svc.Purchase(c.Request.Context(), in)
	if err != nil {
		procurementResponseError(c, err)
		return
	}
	response.Accepted(c, out)
}
func (h *AccountProcurementHandler) Unblock(c *gin.Context) {
	if !h.available(c) {
		return
	}
	var in struct {
		Confirm bool `json:"confirm"`
	}
	if !procurementBind(c, &in) {
		return
	}
	if !in.Confirm {
		response.BadRequest(c, "confirm original order keeps polling and may charge alongside replacement")
		return
	}
	if err := h.svc.Unblock(c.Request.Context(), c.Param("id")); err != nil {
		procurementResponseError(c, err)
		return
	}
	response.Success(c, gin.H{"unblocked": c.Param("id"), "budget_retained": true, "polling_continues": true})
}
func (h *AccountProcurementHandler) Budgets(c *gin.Context) {
	if !h.available(c) {
		return
	}
	out, err := h.svc.Budgets(c.Request.Context())
	if err != nil {
		procurementResponseError(c, err)
		return
	}
	response.Success(c, gin.H{"items": out})
}
