//go:build unit

package migrations

import (
	"testing"

	"github.com/stretchr/testify/require"
)

func TestUsageLogHappyFirstTokenMigration(t *testing.T) {
	raw, err := FS.ReadFile("406_usage_logs_happy_first_token_ms.sql")
	require.NoError(t, err)
	sql := string(raw)

	require.Contains(t, sql, "ALTER TABLE usage_logs")
	require.Contains(t, sql, "ADD COLUMN IF NOT EXISTS happy_first_token_ms INT")
	require.NotContains(t, sql, "DROP COLUMN", "first_token_ms keeps the upstream TTFT caliber untouched")
	require.NotContains(t, sql, "ALTER TABLE groups", "each migration touches at most one hot table")
}
