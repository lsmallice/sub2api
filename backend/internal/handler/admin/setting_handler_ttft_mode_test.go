package admin

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
)

func TestSettingsTTFTModeSaveResponseMatchesRead(t *testing.T) {
	key := service.SettingKeyOpenAITTFTMode
	h, repo := newStepUpSwitchTestHandler(t, map[string]string{})
	for _, mode := range []string{service.OpenAITTFTModeVisible, service.OpenAITTFTModeSemantic} {
		t.Run(mode, func(t *testing.T) {
			for _, body := range []map[string]any{{key: mode}, {"site_name": "updated"}} {
				rec := doUpdateSettings(t, h, body, nil)
				require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())
				require.Equal(t, mode, repo.values[key])
				var saved struct {
					Data map[string]any `json:"data"`
				}
				require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &saved))
				require.Equal(t, mode, saved.Data[key])

				get := httptest.NewRecorder()
				c, _ := gin.CreateTestContext(get)
				c.Request = httptest.NewRequest(http.MethodGet, "/api/v1/admin/settings", nil)
				h.GetSettings(c)
				require.Equal(t, http.StatusOK, get.Code, get.Body.String())
				var loaded struct {
					Data map[string]any `json:"data"`
				}
				require.NoError(t, json.Unmarshal(get.Body.Bytes(), &loaded))
				require.Equal(t, saved.Data[key], loaded.Data[key])
			}
		})
	}
}
