package service

import (
	"context"
	"testing"

	"github.com/stretchr/testify/require"
)

func TestContentModerationUpdateConfig_PolicyResponse200(t *testing.T) {
	ctx := context.Background()
	settings := &contentModerationTestSettingRepo{values: map[string]string{
		SettingKeyRiskControlEnabled:      "true",
		SettingKeyContentModerationConfig: `{"block_status":451,"block_message":"policy fixture"}`,
	}}
	svc := NewContentModerationService(settings, nil, nil, nil, nil, nil, nil, nil)
	t.Cleanup(svc.Stop)
	_, enabled := svc.LocalPolicyResponse(ctx)
	require.False(t, enabled)
	enable := true
	view, err := svc.UpdateConfig(ctx, UpdateContentModerationConfigInput{PolicyResponse200: &enable})
	require.NoError(t, err)
	require.True(t, view.PolicyResponse200)
	require.Equal(t, 451, view.BlockStatus)
	message, enabled := svc.LocalPolicyResponse(ctx)
	require.True(t, enabled)
	require.Equal(t, "policy fixture", message)
	view, err = svc.UpdateConfig(ctx, UpdateContentModerationConfigInput{})
	require.NoError(t, err)
	require.True(t, view.PolicyResponse200)
	other := NewContentModerationService(settings, nil, nil, nil, nil, nil, nil, nil)
	t.Cleanup(other.Stop)
	view, err = other.GetConfig(ctx)
	require.NoError(t, err)
	require.True(t, view.PolicyResponse200)
	enable = false
	view, err = other.UpdateConfig(ctx, UpdateContentModerationConfigInput{PolicyResponse200: &enable})
	require.NoError(t, err)
	require.False(t, view.PolicyResponse200)
	require.Equal(t, 451, view.BlockStatus)
	_, enabled = other.LocalPolicyResponse(ctx)
	require.False(t, enabled)
}
