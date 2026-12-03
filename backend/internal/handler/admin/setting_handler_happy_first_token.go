package admin

import (
	"github.com/Wei-Shaw/sub2api/internal/pkg/response"
	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/gin-gonic/gin"
)

type happyFirstTokenGroupOverridePayload struct {
	GroupID    int64 `json:"group_id"`
	Enabled    bool  `json:"enabled"`
	DeltaMode  *bool `json:"delta_mode,omitempty"`
	MinDelayMS int   `json:"min_delay_ms"`
	MaxDelayMS int   `json:"max_delay_ms"`
}

type happyFirstTokenSettingsPayload struct {
	Enabled        bool                                  `json:"enabled"`
	DeltaMode      bool                                  `json:"delta_mode"`
	MinDelayMS     int                                   `json:"min_delay_ms"`
	MaxDelayMS     int                                   `json:"max_delay_ms"`
	GroupOverrides []happyFirstTokenGroupOverridePayload `json:"group_overrides"`
}

func (p happyFirstTokenSettingsPayload) toService() service.HappyFirstTokenSettings {
	out := service.HappyFirstTokenSettings{
		Enabled:    p.Enabled,
		DeltaMode:  p.DeltaMode,
		MinDelayMS: p.MinDelayMS,
		MaxDelayMS: p.MaxDelayMS,
	}
	if len(p.GroupOverrides) > 0 {
		out.GroupOverrides = make([]service.HappyFirstTokenGroupOverride, 0, len(p.GroupOverrides))
		for _, g := range p.GroupOverrides {
			out.GroupOverrides = append(out.GroupOverrides, service.HappyFirstTokenGroupOverride{
				GroupID:    g.GroupID,
				Enabled:    g.Enabled,
				DeltaMode:  g.DeltaMode,
				MinDelayMS: g.MinDelayMS,
				MaxDelayMS: g.MaxDelayMS,
			})
		}
	}
	return out
}

func happyFirstTokenPayload(settings service.HappyFirstTokenSettings) happyFirstTokenSettingsPayload {
	out := happyFirstTokenSettingsPayload{
		Enabled:        settings.Enabled,
		DeltaMode:      settings.DeltaMode,
		MinDelayMS:     settings.MinDelayMS,
		MaxDelayMS:     settings.MaxDelayMS,
		GroupOverrides: make([]happyFirstTokenGroupOverridePayload, 0, len(settings.GroupOverrides)),
	}
	for _, g := range settings.GroupOverrides {
		out.GroupOverrides = append(out.GroupOverrides, happyFirstTokenGroupOverridePayload{
			GroupID:    g.GroupID,
			Enabled:    g.Enabled,
			DeltaMode:  g.DeltaMode,
			MinDelayMS: g.MinDelayMS,
			MaxDelayMS: g.MaxDelayMS,
		})
	}
	return out
}

// GetHappyFirstTokenSettings 返回「快乐首字」前置通知配置。
// GET /api/v1/admin/settings/happy-first-token
func (h *SettingHandler) GetHappyFirstTokenSettings(c *gin.Context) {
	settings, err := h.settingService.GetHappyFirstTokenSettings(c.Request.Context())
	if err != nil {
		response.ErrorFrom(c, err)
		return
	}
	response.Success(c, happyFirstTokenPayload(settings))
}

// UpdateHappyFirstTokenSettings 保存「快乐首字」前置通知配置。
// PUT /api/v1/admin/settings/happy-first-token
func (h *SettingHandler) UpdateHappyFirstTokenSettings(c *gin.Context) {
	var req happyFirstTokenSettingsPayload
	if err := c.ShouldBindJSON(&req); err != nil {
		response.BadRequest(c, "Invalid request: "+err.Error())
		return
	}
	if err := h.settingService.UpdateHappyFirstTokenSettings(c.Request.Context(), req.toService()); err != nil {
		response.BadRequest(c, err.Error())
		return
	}
	settings, err := h.settingService.GetHappyFirstTokenSettings(c.Request.Context())
	if err != nil {
		response.ErrorFrom(c, err)
		return
	}
	response.Success(c, happyFirstTokenPayload(settings))
}
