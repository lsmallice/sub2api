//go:build integration

package repository

// 投影漏列回归（repository 半程）：认证专用查询 GetByKeyForAuth 的分组显式
// 投影必须携带 smart_ws_enabled。网关热路径从认证快照物化出的分组对象读取
// 该开关，投影漏列时值恒为 false，分组开关在真实流量上永远不生效（2.4.31
// 上线后线上连接池始终不初始化的直接原因）。新增快照分组字段时必须同步
// 扩展 GetByKeyForAuth 的 WithGroup Select 并在本测试补断言。

import (
	"context"
	"fmt"
	"testing"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/stretchr/testify/require"
)

func TestGetByKeyForAuthCarriesSmartWSProjection(t *testing.T) {
	ctx := context.Background()
	suffix := time.Now().UnixNano()
	group := mustCreateGroup(t, integrationEntClient, &service.Group{
		Name:     fmt.Sprintf("smart-ws-proj-group-%d", suffix),
		Platform: service.PlatformOpenAI,
	})
	require.NoError(t, integrationEntClient.Group.UpdateOneID(group.ID).
		SetSmartWsEnabled(true).Exec(ctx))
	user := mustCreateUser(t, integrationEntClient, &service.User{
		Email: fmt.Sprintf("smart-ws-proj-%d@example.com", suffix), Concurrency: 5,
	})
	groupID := group.ID
	keyValue := fmt.Sprintf("sk-smart-ws-proj-%d", suffix)
	apiKeyRepo := NewAPIKeyRepository(integrationEntClient, integrationDB)
	key := &service.APIKey{UserID: user.ID, GroupID: &groupID, Key: keyValue, Name: "smart-ws-proj", Status: service.StatusActive}
	require.NoError(t, apiKeyRepo.Create(ctx, key))
	t.Cleanup(func() {
		_, err := integrationDB.ExecContext(ctx, "DELETE FROM auth_cache_invalidation_outbox WHERE cache_key = encode(sha256(convert_to($1, 'UTF8')), 'hex')", keyValue)
		require.NoError(t, err)
		_, err = integrationDB.ExecContext(ctx, "DELETE FROM api_keys WHERE id = $1", key.ID)
		require.NoError(t, err)
		_, err = integrationDB.ExecContext(ctx, "DELETE FROM users WHERE id = $1", user.ID)
		require.NoError(t, err)
		_, err = integrationDB.ExecContext(ctx, "DELETE FROM groups WHERE id = $1", group.ID)
		require.NoError(t, err)
	})

	got, err := apiKeyRepo.GetByKeyForAuth(ctx, keyValue)
	require.NoError(t, err)
	require.NotNil(t, got.Group, "认证查询必须带出分组")

	require.Equal(t, service.PlatformOpenAI, got.Group.Platform)
	require.True(t, got.Group.SmartWSEnabled,
		"smart_ws_enabled 必须进入认证投影（投影漏列会让分组开关静默失效）")
}
