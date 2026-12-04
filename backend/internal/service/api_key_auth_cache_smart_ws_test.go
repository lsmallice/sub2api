package service

import (
	"context"
	"encoding/json"
	"testing"

	"github.com/stretchr/testify/require"
)

func smartWSSnapshotPayload(t *testing.T, enabled bool) []byte {
	t.Helper()
	groupID := int64(105)
	apiKey := &APIKey{
		ID: 91, UserID: 42, GroupID: &groupID, Key: "sk-smartws-roundtrip", Status: StatusActive,
		User: &User{ID: 42, Status: StatusActive},
		Group: &Group{
			ID: groupID, Name: "smartws-roundtrip", Platform: PlatformOpenAI, Status: StatusActive,
			Hydrated: true, SmartWSEnabled: enabled,
		},
	}
	payload, err := json.Marshal(&APIKeyAuthCacheEntry{Snapshot: (&APIKeyService{}).snapshotFromAPIKey(context.Background(), apiKey)})
	require.NoError(t, err)
	return payload
}

// The auth snapshot is the hot-path source for ctxkey.Group. If the group
// switch were dropped here, every cached request would read it as off and the
// per-group SmartWS switch could never authorize traffic.
func TestAPIKeyAuthSnapshotSmartWSRoundtrip(t *testing.T) {
	for _, enabled := range []bool{true, false} {
		materialized := materializeAuthSnapshot(t, smartWSSnapshotPayload(t, enabled))
		require.Equal(t, enabled, materialized.Group.SmartWSEnabled)
	}
}

// Snapshots written by a binary that predates the switch carry no
// smart_ws_enabled field. Treating that as "off" would keep a group the
// database has enabled from using the transport until the entry expires, so
// those entries must not be served from cache.
func TestAPIKeyAuthSnapshotWithoutSmartWSEvicts(t *testing.T) {
	payload := smartWSSnapshotPayload(t, true)
	var raw map[string]any
	require.NoError(t, json.Unmarshal(payload, &raw))
	group, ok := raw["snapshot"].(map[string]any)["group"].(map[string]any)
	require.True(t, ok)
	delete(group, "smart_ws_enabled")
	legacy, err := json.Marshal(raw)
	require.NoError(t, err)
	var cached APIKeyAuthCacheEntry
	require.NoError(t, json.Unmarshal(legacy, &cached))
	materialized, used, err := (&APIKeyService{}).applyAuthCacheEntry("sk-smartws-roundtrip", &cached)
	require.NoError(t, err)
	require.False(t, used, "an old-binary snapshot must be reloaded from PostgreSQL")
	require.Nil(t, materialized)
}
