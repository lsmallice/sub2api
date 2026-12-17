//go:build integration

package repository

import (
	"context"
	"testing"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/google/uuid"
	"github.com/stretchr/testify/require"
)

func TestContentModerationTraceIDsAndLogOnlyBlocks(t *testing.T) {
	ctx := context.Background()
	repo := NewContentModerationRepository(integrationDB)
	var userID int64
	require.NoError(t, integrationDB.QueryRowContext(ctx,
		`INSERT INTO users(email, password_hash) VALUES ($1, 'fixture') RETURNING id`,
		uuid.NewString()+"@example.test").Scan(&userID))
	t.Cleanup(func() {
		_, err := integrationDB.ExecContext(ctx, `DELETE FROM content_moderation_logs WHERE user_id=$1`, userID)
		require.NoError(t, err)
		_, err = integrationDB.ExecContext(ctx, `DELETE FROM users WHERE id=$1`, userID)
		require.NoError(t, err)
	})
	for _, action := range []string{service.FlaggedPromptRejected, service.FlaggedPromptHashBlocked, service.FlaggedPromptSessionBlocked} {
		entry := &service.ContentModerationLog{
			UserID: &userID, RequestID: uuid.NewString(), ClientRequestID: uuid.NewString(), DownstreamRequestID: uuid.NewString(),
			Action: action, Flagged: true, Mode: "risk_control_log_only",
		}
		require.NoError(t, repo.CreateLog(ctx, entry))
		for _, trace := range []string{entry.RequestID, entry.ClientRequestID, entry.DownstreamRequestID} {
			rows, _, err := repo.ListLogs(ctx, service.ContentModerationLogFilter{Result: "blocked", Search: trace})
			require.NoError(t, err)
			require.Len(t, rows, 1)
			require.Equal(t, entry.ID, rows[0].ID)
			require.Equal(t, entry.ClientRequestID, rows[0].ClientRequestID)
			require.Equal(t, entry.DownstreamRequestID, rows[0].DownstreamRequestID)
		}
	}
	count, err := repo.CountFlaggedByUserSince(ctx, userID, time.Now().Add(-time.Hour), false)
	require.NoError(t, err)
	require.Zero(t, count)
}
