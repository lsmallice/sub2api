package repository

import (
	"context"
	"database/sql"
	"net/url"
	"os"
	"strings"
	"sync"
	"testing"

	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/google/uuid"
	"github.com/stretchr/testify/require"
)

func TestOperationsNotificationProjectionPostgres(t *testing.T) {
	dsn := os.Getenv("BETA_OPERATIONS_TEST_POSTGRES_DSN")
	if dsn == "" {
		t.Skip("BETA_OPERATIONS_TEST_POSTGRES_DSN must name a disposable local database")
	}
	u, err := url.Parse(dsn)
	require.NoError(t, err)
	require.Contains(t, []string{"localhost", "127.0.0.1", "::1"}, u.Hostname())
	base, err := sql.Open("postgres", dsn)
	require.NoError(t, err)
	schema := "beta_notify_" + strings.ReplaceAll(uuid.NewString(), "-", "")
	_, err = base.Exec(`CREATE SCHEMA ` + schema)
	require.NoError(t, err)
	query := u.Query()
	query.Set("search_path", schema)
	u.RawQuery = query.Encode()
	db, err := sql.Open("postgres", u.String())
	require.NoError(t, err)
	t.Cleanup(func() {
		_ = db.Close()
		_, _ = base.Exec(`DROP SCHEMA ` + schema + ` CASCADE`)
		_ = base.Close()
	})
	_, err = db.Exec(`
CREATE TABLE accounts(id BIGINT PRIMARY KEY,name TEXT);
CREATE TABLE groups(id BIGINT PRIMARY KEY,name TEXT);
CREATE TABLE account_operations_events(id BIGSERIAL PRIMARY KEY,account_id BIGINT,group_id BIGINT,kind TEXT,reason TEXT,created_at TIMESTAMPTZ DEFAULT NOW(),notification_projected_at TIMESTAMPTZ);
CREATE TABLE account_ops_threshold_events(id TEXT PRIMARY KEY,episode_id TEXT,phase TEXT,notification_enabled BOOLEAN,account_id BIGINT,kind TEXT,account_name TEXT,signal TEXT,first_seen TIMESTAMPTZ,last_seen TIMESTAMPTZ,state TEXT,identity TEXT,criteria TEXT,group_id TEXT,group_name TEXT);
INSERT INTO accounts VALUES(1,'test@example.test');
INSERT INTO groups VALUES(1,'Test');
INSERT INTO account_operations_events(account_id,group_id,kind,reason)
 SELECT 1,1,'health_paused','consecutive_threshold' FROM generate_series(1,150);`)
	require.NoError(t, err)
	repo := &accountOpsRepository{db: db}
	config := service.AccountOpsConfig{Enabled: true, HealthChanges: true, Recipient: "operator@example.test"}
	var workers sync.WaitGroup
	errors := make(chan error, 4)
	for range 4 {
		workers.Add(1)
		go func() {
			defer workers.Done()
			errors <- repo.ProjectOperationsNotifications(context.Background(), config)
		}()
	}
	workers.Wait()
	close(errors)
	for err := range errors {
		require.NoError(t, err)
	}
	var count int
	require.NoError(t, db.QueryRow(`SELECT count(*) FROM account_ops_threshold_events WHERE state='pending' AND notification_enabled`).Scan(&count))
	require.Equal(t, 150, count, "each committed operation has exactly one notification")
	require.NoError(t, repo.ProjectOperationsNotifications(context.Background(), config))
	require.NoError(t, db.QueryRow(`SELECT count(*) FROM account_ops_threshold_events`).Scan(&count))
	require.Equal(t, 150, count)
	_, err = db.Exec(`INSERT INTO account_operations_events(account_id,group_id,kind,reason) VALUES(1,1,'request_fallback_enabled','no_healthy_oauth')`)
	require.NoError(t, err)
	require.NoError(t, repo.ProjectOperationsNotifications(context.Background(), config))
	var state string
	require.NoError(t, db.QueryRow(`SELECT state FROM account_ops_threshold_events WHERE kind='request_fallback_enabled'`).Scan(&state))
	require.Equal(t, "suppressed", state, "disabled notification type retains history without sending")
	config.RequestFallback = true
	require.NoError(t, repo.ProjectOperationsNotifications(context.Background(), config))
	require.NoError(t, db.QueryRow(`SELECT state FROM account_ops_threshold_events WHERE kind='request_fallback_enabled'`).Scan(&state))
	require.Equal(t, "suppressed", state, "enabling notifications does not replay an old transition")
}
