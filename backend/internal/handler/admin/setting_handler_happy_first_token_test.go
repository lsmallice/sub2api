package admin

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/Wei-Shaw/sub2api/internal/config"
	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
	"github.com/tidwall/gjson"
)

type happyFirstTokenSettingRepo struct {
	data map[string]string
}

func (r *happyFirstTokenSettingRepo) Get(context.Context, string) (*service.Setting, error) {
	return nil, service.ErrSettingNotFound
}

func (r *happyFirstTokenSettingRepo) GetValue(_ context.Context, key string) (string, error) {
	if r == nil || r.data == nil {
		return "", service.ErrSettingNotFound
	}
	value, ok := r.data[key]
	if !ok {
		return "", service.ErrSettingNotFound
	}
	return value, nil
}

func (r *happyFirstTokenSettingRepo) Set(_ context.Context, key, value string) error {
	if r == nil {
		return errors.New("setting repo is nil")
	}
	if r.data == nil {
		r.data = map[string]string{}
	}
	r.data[key] = value
	return nil
}

func (r *happyFirstTokenSettingRepo) GetMultiple(ctx context.Context, keys []string) (map[string]string, error) {
	out := make(map[string]string, len(keys))
	for _, key := range keys {
		if value, err := r.GetValue(ctx, key); err == nil {
			out[key] = value
		}
	}
	return out, nil
}

func (r *happyFirstTokenSettingRepo) SetMultiple(ctx context.Context, settings map[string]string) error {
	for key, value := range settings {
		if err := r.Set(ctx, key, value); err != nil {
			return err
		}
	}
	return nil
}

func (r *happyFirstTokenSettingRepo) GetAll(context.Context) (map[string]string, error) {
	out := make(map[string]string, len(r.data))
	for key, value := range r.data {
		out[key] = value
	}
	return out, nil
}

func (r *happyFirstTokenSettingRepo) Delete(_ context.Context, key string) error {
	delete(r.data, key)
	return nil
}

func TestSettingHandlerHappyFirstTokenRoundTrip(t *testing.T) {
	gin.SetMode(gin.TestMode)
	svc := service.NewSettingService(&happyFirstTokenSettingRepo{data: map[string]string{}}, &config.Config{})
	h := &SettingHandler{settingService: svc}

	put := httptest.NewRecorder()
	putCtx, _ := gin.CreateTestContext(put)
	putCtx.Request = httptest.NewRequest(http.MethodPut, "/api/v1/admin/settings/happy-first-token",
		strings.NewReader(`{"enabled":true,"delta_mode":true,"min_delay_ms":100,"max_delay_ms":300,"group_overrides":[]}`))
	putCtx.Request.Header.Set("Content-Type", "application/json")
	h.UpdateHappyFirstTokenSettings(putCtx)
	require.Equal(t, http.StatusOK, put.Code)
	require.True(t, gjson.Get(put.Body.String(), "data.enabled").Bool())
	require.True(t, gjson.Get(put.Body.String(), "data.delta_mode").Bool())
	require.Equal(t, int64(300), gjson.Get(put.Body.String(), "data.max_delay_ms").Int())

	get := httptest.NewRecorder()
	getCtx, _ := gin.CreateTestContext(get)
	getCtx.Request = httptest.NewRequest(http.MethodGet, "/api/v1/admin/settings/happy-first-token", nil)
	h.GetHappyFirstTokenSettings(getCtx)
	require.Equal(t, http.StatusOK, get.Code)
	require.True(t, gjson.Get(get.Body.String(), "data.enabled").Bool())
	require.True(t, gjson.Get(get.Body.String(), "data.group_overrides").IsArray(),
		"group_overrides must be an array even when empty")

	invalid := httptest.NewRecorder()
	invalidCtx, _ := gin.CreateTestContext(invalid)
	invalidCtx.Request = httptest.NewRequest(http.MethodPut, "/api/v1/admin/settings/happy-first-token",
		strings.NewReader(`{"enabled":true,"min_delay_ms":500,"max_delay_ms":100}`))
	invalidCtx.Request.Header.Set("Content-Type", "application/json")
	h.UpdateHappyFirstTokenSettings(invalidCtx)
	require.Equal(t, http.StatusBadRequest, invalid.Code)
}
