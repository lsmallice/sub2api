package service

import (
	"testing"

	"github.com/stretchr/testify/require"
)

func TestNativeSmartWSStatsDoesNotInitializeRuntime(t *testing.T) {
	for _, tc := range []struct {
		name, enabled, groups, state string
		requested                    bool
		forceHTTP                    bool
	}{
		{name: "explicit off", enabled: "false", state: "disabled"},
		{name: "default enabled", groups: "9,3", state: "waiting_for_request", requested: true},
		{name: "configured", enabled: "true", groups: "9,3,9", state: "waiting_for_request", requested: true},
		{name: "invalid groups", enabled: "true", groups: "3,invalid", state: "invalid_groups", requested: true},
		{name: "force http", enabled: "true", groups: "3", state: "blocked_by_gateway", requested: true, forceHTTP: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Setenv("NATIVE_SMARTWS_ENABLED", tc.enabled)
			t.Setenv("NATIVE_SMARTWS_GROUP_IDS", tc.groups)
			cfg := nativeSmartWSTestConfig()
			cfg.Gateway.OpenAIWS.ForceHTTP = tc.forceHTTP
			s := &OpenAIGatewayService{cfg: cfg}
			stats := s.NativeSmartWSStats()
			require.Equal(t, tc.state, stats["state"])
			require.Equal(t, tc.requested, stats["configured_enabled"])
			require.Equal(t, false, stats["enabled"])
			require.Equal(t, false, stats["pool_initialized"])
			require.Equal(t, nativeSmartWSRequestLimit, stats["request_limit_bytes"])
			require.NotContains(t, stats, "connections")
			require.False(t, s.nativeSmartWS.initialized)
			require.Nil(t, s.nativeSmartWS.pool)
			if tc.name == "configured" {
				require.Equal(t, []int64{3, 9}, stats["group_ids"])
			}
		})
	}
}

func TestNativeSmartWSStatsUsesInitializedConfigAndReportsDrain(t *testing.T) {
	t.Setenv("NATIVE_SMARTWS_ENABLED", "true")
	t.Setenv("NATIVE_SMARTWS_GROUP_IDS", "3")
	s := &OpenAIGatewayService{cfg: nativeSmartWSTestConfig()}
	pool, _ := s.nativeSmartWSPoolForGroup(3, false)
	require.NotNil(t, pool)
	t.Cleanup(s.closeNativeSmartWSPool)
	t.Setenv("NATIVE_SMARTWS_ENABLED", "false")
	t.Setenv("NATIVE_SMARTWS_GROUP_IDS", "99")
	stats := s.NativeSmartWSStats()
	require.Equal(t, "running", stats["state"])
	require.Equal(t, true, stats["enabled"])
	require.Equal(t, true, stats["configured_enabled"])
	require.Equal(t, []int64{3}, stats["group_ids"])
	require.Equal(t, 0, stats["connections"])
	s.closeNativeSmartWSPool()
	stats = s.NativeSmartWSStats()
	require.Equal(t, "closed", stats["state"])
	require.Equal(t, false, stats["enabled"])
	require.Equal(t, true, stats["closed"])
}
