package repository

import (
	"context"
	"database/sql"
	"encoding/json"
	"net/url"
	"os"
	"path/filepath"
	"sync"
	"testing"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/google/uuid"
	"github.com/stretchr/testify/require"
)

func operationsTestDB(t *testing.T) (*sql.DB, *accountOperationsRepository) {
	t.Helper()
	dsn := os.Getenv("ACCOUNT_OPERATIONS_TEST_DSN")
	if dsn == "" {
		t.Skip("set ACCOUNT_OPERATIONS_TEST_DSN to an isolated local PostgreSQL")
	}
	u, err := url.Parse(dsn)
	require.NoError(t, err)
	require.Contains(t, []string{"127.0.0.1", "localhost", "::1"}, u.Hostname(), "tests only allow local disposable PostgreSQL")
	admin, err := sql.Open("postgres", dsn)
	require.NoError(t, err)
	t.Cleanup(func() { admin.Close() })
	schema := "ops_" + uuid.NewString()[:8]
	_, err = admin.Exec(`CREATE SCHEMA ` + schema)
	require.NoError(t, err)
	t.Cleanup(func() { _, _ = admin.Exec(`DROP SCHEMA ` + schema + ` CASCADE`) })
	q := u.Query()
	q.Set("search_path", schema)
	u.RawQuery = q.Encode()
	db, err := sql.Open("postgres", u.String())
	require.NoError(t, err)
	db.SetMaxOpenConns(8)
	t.Cleanup(func() { db.Close() })
	for _, file := range []string{"001_init.sql", "036_scheduler_outbox.sql", "152_scheduler_outbox_dedup_key.sql", "153_scheduler_outbox_pending_dedup_key_index_notx.sql"} {
		raw, err := os.ReadFile(filepath.Join("..", "..", "migrations", file))
		require.NoError(t, err)
		_, err = db.Exec(string(raw))
		require.NoError(t, err, file)
	}
	_, err = db.Exec(`ALTER TABLE accounts ADD COLUMN schedulable boolean NOT NULL DEFAULT true,ADD COLUMN credentials_cipher text,ADD COLUMN expires_at timestamptz,ADD COLUMN auto_pause_on_expired boolean NOT NULL DEFAULT true,ADD COLUMN load_factor int,ADD COLUMN parent_account_id bigint,ADD COLUMN rate_limit_reset_at timestamptz,ADD COLUMN overload_until timestamptz,ADD COLUMN temp_unschedulable_until timestamptz; ALTER TABLE groups ADD COLUMN platform text NOT NULL DEFAULT 'openai';`)
	require.NoError(t, err)
	raw, err := os.ReadFile(filepath.Join("..", "..", "migrations", "400_account_operations_beta.sql"))
	require.NoError(t, err)
	_, err = db.Exec(string(raw))
	require.NoError(t, err)
	return db, &accountOperationsRepository{db: db}
}

func seedOperations(t *testing.T, db *sql.DB) {
	t.Helper()
	_, err := db.Exec(`INSERT INTO groups(id,name) VALUES(1,'g1'),(2,'g2'); INSERT INTO accounts(id,name,platform,type,credentials,schedulable) VALUES(1,'oauth1','openai','oauth','{}',true),(2,'oauth2','openai','oauth','{}',true),(3,'fallback','openai','apikey','{"api_key":"test","model_mapping":{"gpt-test":"gpt-test"}}',false),(4,'oauth4','openai','oauth','{}',true); INSERT INTO account_groups(account_id,group_id) VALUES(1,1),(2,1),(3,1),(3,2),(4,2); SELECT setval(pg_get_serial_sequence('accounts','id'),4)`)
	require.NoError(t, err)
}
func operationsConfig() service.AccountOperationsConfig {
	c := service.DefaultAccountOperationsConfig()
	c.HealthEnabled = true
	c.Rules = []service.AccountHealthRule{{ID: "auth", Mode: "consecutive", Threshold: 2, WindowSeconds: 60, CooldownSeconds: 1, GroupIDs: []int64{1, 2}, ErrorClasses: []string{"account_auth"}}}
	c.RequestFallback = service.AccountRequestFallbackConfig{Enabled: true, Targets: []service.AccountRequestFallbackTarget{{GroupID: 1, AccountID: 3, Models: []string{"gpt-test"}, Protocols: []string{"responses"}}, {GroupID: 2, AccountID: 3, Models: []string{"gpt-test"}, Protocols: []string{"responses"}}}}
	return c
}
func recordOperations(t *testing.T, r *accountOperationsRepository, id int64, key string, success bool) {
	t.Helper()
	now := time.Now().UTC()
	require.NoError(t, r.RecordOutcome(context.Background(), service.AccountOperationsOutcome{AccountID: id, AttemptID: key, StartedAt: now, CompletedAt: now, Terminal: true, Success: success, ErrorClass: "account_auth"}))
}

func TestAccountOperationsPostgresConcurrentPauseDedupAndOwnership(t *testing.T) {
	db, r := operationsTestDB(t)
	seedOperations(t, db)
	ctx := context.Background()
	c, err := r.SaveConfig(ctx, operationsConfig())
	require.NoError(t, err)
	for _, id := range []int64{1, 2, 4} {
		recordOperations(t, r, id, "healthy", true)
	}
	for _, id := range []int64{1, 2} {
		recordOperations(t, r, id, "failure-one", false)
		recordOperations(t, r, id, "failure-one", false)
	}
	var pauses int
	require.NoError(t, db.QueryRow(`SELECT count(*) FROM account_operations_health WHERE pause_token IS NOT NULL`).Scan(&pauses))
	require.Zero(t, pauses)
	errors := make(chan error, 2)
	var wg sync.WaitGroup
	for _, id := range []int64{1, 2} {
		wg.Add(1)
		go func(id int64) {
			defer wg.Done()
			now := time.Now().UTC()
			errors <- r.RecordOutcome(ctx, service.AccountOperationsOutcome{AccountID: id, AttemptID: "failure-two", StartedAt: now, CompletedAt: now, Terminal: true, ErrorClass: "account_auth"})
		}(id)
	}
	wg.Wait()
	close(errors)
	for err := range errors {
		require.NoError(t, err)
	}
	require.NoError(t, db.QueryRow(`SELECT count(*) FROM account_operations_health WHERE pause_token IS NOT NULL`).Scan(&pauses))
	require.Equal(t, 2, pauses)
	var sched bool
	var raw []byte
	require.NoError(t, db.QueryRow(`SELECT schedulable,extra FROM accounts WHERE id=3`).Scan(&sched, &raw))
	require.True(t, sched)
	a := &service.Account{}
	require.NoError(t, json.Unmarshal(raw, &a.Extra))
	g1, g2 := int64(1), int64(2)
	require.True(t, service.AccountOperationsFallbackEligible(a, &g1, "gpt-test", "responses"))
	require.False(t, service.AccountOperationsFallbackEligible(a, &g2, "gpt-test", "responses"))
	// Generic account saves include schedulable even when editing other fields.
	_, err = db.Exec(`UPDATE accounts SET name='edited',proxy_id=NULL,schedulable=true,extra='{}' WHERE id=3`)
	require.NoError(t, err)
	require.NoError(t, db.QueryRow(`SELECT extra FROM accounts WHERE id=3`).Scan(&raw))
	require.NoError(t, json.Unmarshal(raw, &a.Extra))
	require.False(t, service.AccountOperationsFallbackEligible(a, &g2, "gpt-test", "responses"))
	// An explicit manual enable, even already true, transfers ownership.
	_, err = db.Exec(`BEGIN; SELECT set_config('sub2api.account_operations_manual_accounts','3',true); UPDATE accounts SET schedulable=true WHERE id=3; COMMIT`)
	require.NoError(t, err)
	c.RequestFallback.Enabled = false
	_, err = r.SaveConfig(ctx, c)
	require.NoError(t, err)
	require.NoError(t, db.QueryRow(`SELECT schedulable FROM accounts WHERE id=3`).Scan(&sched))
	require.True(t, sched)
	var token string
	require.NoError(t, db.QueryRow(`SELECT pause_token FROM account_operations_health WHERE account_id=1`).Scan(&token))
	err = r.Recover(ctx, 1, service.AccountOperationsRecovery{Confirm: true, PauseToken: token})
	require.ErrorIs(t, err, service.ErrAccountOperationsInvalid)
	_, err = db.Exec(`UPDATE account_operations_health SET pause_until=NOW()-INTERVAL '1 second' WHERE account_id=1`)
	require.NoError(t, err)
	now := time.Now().UTC()
	require.NoError(t, r.RecordOutcome(ctx, service.AccountOperationsOutcome{AccountID: 1, AttemptID: "verified-after-pause", StartedAt: now, CompletedAt: now, Terminal: true, Success: true, VerifiedProbe: true}))
	_, err = db.Exec(`UPDATE accounts SET schedulable=false WHERE id=1`)
	require.NoError(t, err)
	err = r.Recover(ctx, 1, service.AccountOperationsRecovery{Confirm: true, PauseToken: token})
	require.ErrorIs(t, err, service.ErrAccountOperationsInvalid)
	_, err = db.Exec(`UPDATE accounts SET schedulable=true WHERE id=1`)
	require.NoError(t, err)
	require.NoError(t, r.Recover(ctx, 1, service.AccountOperationsRecovery{Confirm: true, PauseToken: token}))
	var count int
	require.NoError(t, db.QueryRow(`SELECT count(*) FROM account_operations_events WHERE kind='health_paused'`).Scan(&count))
	require.Equal(t, 2, count)
}

func TestAccountOperationsPostgresUnknownAndDefaultOff(t *testing.T) {
	db, r := operationsTestDB(t)
	seedOperations(t, db)
	ctx := context.Background()
	recordOperations(t, r, 1, "off", false)
	var n int
	require.NoError(t, db.QueryRow(`SELECT count(*) FROM account_operations_outcomes`).Scan(&n))
	require.Zero(t, n)
	c := operationsConfig()
	c.HealthEnabled = false
	_, err := r.SaveConfig(ctx, c)
	require.NoError(t, err)
	snap, err := r.Snapshot(ctx, []int64{1})
	require.NoError(t, err)
	require.False(t, snap.Known)
	require.Len(t, snap.Accounts, 2)
	var active bool
	require.NoError(t, db.QueryRow(`SELECT schedulable FROM accounts WHERE id=3`).Scan(&active))
	require.False(t, active)
	for _, d := range snap.Fallback {
		require.Equal(t, "unknown", d.State)
	}
	_, err = db.Exec(`UPDATE accounts SET schedulable=false WHERE id=1 OR id=2`)
	require.NoError(t, err)
	require.NoError(t, r.Reconcile(ctx))
	require.NoError(t, db.QueryRow(`SELECT schedulable FROM accounts WHERE id=3`).Scan(&active))
	require.True(t, active)
	_, err = db.Exec(`UPDATE accounts SET schedulable=false WHERE id=3; UPDATE account_operations_config SET reconciled_at=NULL`)
	require.NoError(t, err)
	require.NoError(t, r.Reconcile(ctx))
	require.NoError(t, db.QueryRow(`SELECT schedulable FROM accounts WHERE id=3`).Scan(&active))
	require.False(t, active)
}

func TestAccountOperationsPostgresObservationOnlyAndStaleSuccess(t *testing.T) {
	db, r := operationsTestDB(t)
	seedOperations(t, db)
	ctx := context.Background()
	c := operationsConfig()
	c.HealthEnabled = false
	c.ObservationEnabled = true
	c.RequestFallback.Enabled = false
	c, err := r.SaveConfig(ctx, c)
	require.NoError(t, err)
	for i := 0; i < 3; i++ {
		recordOperations(t, r, 1, uuid.NewString(), false)
	}
	var count int
	require.NoError(t, db.QueryRow(`SELECT count(*) FROM account_operations_health WHERE pause_token IS NOT NULL`).Scan(&count))
	require.Zero(t, count)
	recordOperations(t, r, 1, "observation-success", true)
	snapshot, err := r.Snapshot(ctx, []int64{1})
	require.NoError(t, err)
	require.Equal(t, "healthy", snapshot.Accounts[0].Health)
	c.HealthEnabled = true
	_, err = r.SaveConfig(ctx, c)
	require.NoError(t, err)
	started := time.Now().UTC()
	recordOperations(t, r, 1, "new-failure", false)
	require.NoError(t, db.QueryRow(`SELECT consecutive FROM account_operations_counters WHERE account_id=1 AND rule_id='auth'`).Scan(&count))
	require.Equal(t, 1, count)
	require.NoError(t, r.RecordOutcome(ctx, service.AccountOperationsOutcome{AccountID: 1, AttemptID: "delayed-success", StartedAt: started, CompletedAt: started, Terminal: true, Success: true}))
	require.NoError(t, db.QueryRow(`SELECT consecutive FROM account_operations_counters WHERE account_id=1 AND rule_id='auth'`).Scan(&count))
	require.Equal(t, 1, count)
	recordOperations(t, r, 1, "second-failure", false)
	require.NoError(t, db.QueryRow(`SELECT count(*) FROM account_operations_health WHERE pause_token IS NOT NULL`).Scan(&count))
	require.Equal(t, 1, count)
}

func TestAccountOperationsPostgresSuccessDoesNotLockCoordinatorOrFallback(t *testing.T) {
	db, r := operationsTestDB(t)
	seedOperations(t, db)
	ctx := context.Background()
	_, err := r.SaveConfig(ctx, operationsConfig())
	require.NoError(t, err)
	for _, id := range []int64{1, 2, 4} {
		recordOperations(t, r, id, "initial-success", true)
	}
	barrier, err := db.BeginTx(ctx, nil)
	require.NoError(t, err)
	defer barrier.Rollback()
	// Both locks would block the former success path. A shared config lock plus
	// only the observed account permits all three successes to commit here.
	_, err = barrier.Exec(`SELECT config FROM account_operations_config WHERE id FOR SHARE; SELECT id FROM accounts WHERE id=3 FOR UPDATE`)
	require.NoError(t, err)
	deadline, cancel := context.WithTimeout(ctx, 2*time.Second)
	defer cancel()
	errs := make(chan error, 3)
	for _, id := range []int64{1, 2, 4} {
		go func(id int64) {
			now := time.Now().UTC()
			errs <- r.RecordOutcome(deadline, service.AccountOperationsOutcome{AccountID: id, AttemptID: "parallel-success", Terminal: true, Success: true, StartedAt: now, CompletedAt: now})
		}(id)
	}
	for i := 0; i < 3; i++ {
		require.NoError(t, <-errs)
	}
	var count int
	require.NoError(t, db.QueryRow(`SELECT count(*) FROM account_operations_outcomes WHERE attempt_id='parallel-success'`).Scan(&count))
	require.Equal(t, 3, count)
}

func TestAccountOperationsPostgresCustomErrorsDedupAndExclusions(t *testing.T) {
	db, r := operationsTestDB(t)
	seedOperations(t, db)
	ctx := context.Background()
	c := operationsConfig()
	c.RequestFallback.Enabled = false
	c.Rules[0].ErrorClasses = nil
	c.Rules[0].ErrorCodes = []string{"resource_unavailable"}
	c.Rules[0].HTTPStatuses = []int{503}
	_, err := r.SaveConfig(ctx, c)
	require.NoError(t, err)
	now := time.Now().UTC()
	e := service.AccountOperationsOutcome{AccountID: 1, AttemptID: "custom-code", Terminal: true, ErrorClass: "unknown", ErrorCode: "RESOURCE_UNAVAILABLE", StatusCode: 200, StartedAt: now, CompletedAt: now}
	require.NoError(t, r.RecordOutcome(ctx, e))
	require.NoError(t, r.RecordOutcome(ctx, e))
	for _, class := range []string{"request_content", "canceled", "local_capacity"} {
		ignored := e
		ignored.AttemptID = class
		ignored.ErrorClass = class
		ignored.StatusCode = 503
		require.NoError(t, r.RecordOutcome(ctx, ignored))
	}
	var count int
	require.NoError(t, db.QueryRow(`SELECT consecutive FROM account_operations_counters WHERE account_id=1`).Scan(&count))
	require.Equal(t, 1, count)
	e.AttemptID = "custom-status"
	e.ErrorCode = ""
	e.ErrorClass = "account_upstream"
	e.StatusCode = 503
	e.StartedAt = time.Now().UTC()
	e.CompletedAt = e.StartedAt
	require.NoError(t, r.RecordOutcome(ctx, e))
	require.NoError(t, db.QueryRow(`SELECT count(*) FROM account_operations_health WHERE pause_token IS NOT NULL`).Scan(&count))
	require.Equal(t, 1, count)
	var stored string
	require.NoError(t, db.QueryRow(`SELECT string_agg(row_to_json(o)::text,'') FROM account_operations_outcomes o`).Scan(&stored))
	require.NotContains(t, stored, "RESOURCE_UNAVAILABLE")
	require.NotContains(t, stored, "resource_unavailable")
}

func TestAccountOperationsPostgresTimestampPrecisionCannotResetLaterFailure(t *testing.T) {
	db, r := operationsTestDB(t)
	seedOperations(t, db)
	ctx := context.Background()
	c := operationsConfig()
	c.RequestFallback.Enabled = false
	_, err := r.SaveConfig(ctx, c)
	require.NoError(t, err)
	base := time.Now().UTC().Add(time.Millisecond).Truncate(time.Microsecond)
	failure := service.AccountOperationsOutcome{AccountID: 1, AttemptID: "newer-failure", Terminal: true, ErrorClass: "account_auth", StartedAt: base, CompletedAt: base.Add(300 * time.Nanosecond)}
	require.NoError(t, r.RecordOutcome(ctx, failure))
	success := failure
	success.AttemptID = "older-success"
	success.Success = true
	success.CompletedAt = base.Add(200 * time.Nanosecond)
	require.NoError(t, r.RecordOutcome(ctx, success))
	var count int
	require.NoError(t, db.QueryRow(`SELECT consecutive FROM account_operations_counters WHERE account_id=1`).Scan(&count))
	require.Equal(t, 1, count)
	failure.AttemptID = "next-failure"
	failure.CompletedAt = base.Add(time.Microsecond)
	require.NoError(t, r.RecordOutcome(ctx, failure))
	require.NoError(t, db.QueryRow(`SELECT count(*) FROM account_operations_health WHERE pause_token IS NOT NULL`).Scan(&count))
	require.Equal(t, 1, count)
}

func TestAccountOperationsPostgresDegradedEpochDiscardsIncompleteCounters(t *testing.T) {
	for _, mode := range []string{"consecutive", "window"} {
		t.Run(mode, func(t *testing.T) {
			db, r := operationsTestDB(t)
			seedOperations(t, db)
			ctx := context.Background()
			c := operationsConfig()
			c.RequestFallback.Enabled = false
			c.Rules[0].Mode = mode
			_, err := r.SaveConfig(ctx, c)
			require.NoError(t, err)
			recordOperations(t, r, 1, "before-loss", false)
			beforeLoss := time.Now().UTC()
			require.NoError(t, r.MarkDegraded(ctx)) // a success may have been dropped
			staleEpoch := int64(0)
			skewedTime := time.Now().UTC().Add(30 * time.Second)
			require.NoError(t, r.RecordOutcome(ctx, service.AccountOperationsOutcome{AccountID: 1, AttemptID: "queued-skewed-success", Terminal: true, Success: true, StartedAt: skewedTime, CompletedAt: skewedTime, EvidenceEpoch: &staleEpoch}))
			recordOperations(t, r, 1, "after-loss", false)
			snapshot, err := r.Snapshot(ctx, []int64{1})
			require.NoError(t, err)
			require.Equal(t, "unknown", snapshot.Accounts[0].Health)
			require.False(t, snapshot.Known)
			var count int
			require.NoError(t, db.QueryRow(`SELECT count(*) FROM account_operations_health WHERE pause_token IS NOT NULL`).Scan(&count))
			require.Zero(t, count)
			recordOperations(t, r, 1, "new-complete-success", true)
			require.NoError(t, db.QueryRow(`SELECT count(*) FROM account_operations_counters WHERE account_id=1`).Scan(&count))
			require.Zero(t, count, "both consecutive and window history must reset")
			require.NoError(t, r.RecordOutcome(ctx, service.AccountOperationsOutcome{AccountID: 1, AttemptID: "queued-skewed-failure", Terminal: true, ErrorClass: "account_auth", StartedAt: skewedTime, CompletedAt: skewedTime, EvidenceEpoch: &staleEpoch}))
			require.NoError(t, r.RecordOutcome(ctx, service.AccountOperationsOutcome{AccountID: 1, AttemptID: "delayed-before-epoch", Terminal: true, ErrorClass: "account_auth", StartedAt: beforeLoss, CompletedAt: beforeLoss}))
			recordOperations(t, r, 1, "fresh-failure-one", false)
			require.NoError(t, db.QueryRow(`SELECT count(*) FROM account_operations_health WHERE pause_token IS NOT NULL`).Scan(&count))
			require.Zero(t, count)
			recordOperations(t, r, 1, "fresh-failure-two", false)
			require.NoError(t, db.QueryRow(`SELECT count(*) FROM account_operations_health WHERE pause_token IS NOT NULL`).Scan(&count))
			require.Equal(t, 1, count)
		})
	}
}

func TestAccountOperationsPostgresFailureVersionFencesProbeAcrossEpochs(t *testing.T) {
	db, r := operationsTestDB(t)
	seedOperations(t, db)
	ctx := context.Background()
	c := service.DefaultAccountOperationsConfig()
	c.ObservationEnabled = true
	_, err := r.SaveConfig(ctx, c)
	require.NoError(t, err)
	readVersions := func(wantFailure, wantEpoch int64) {
		t.Helper()
		var failure, epoch int64
		require.NoError(t, db.QueryRow(`SELECT failure_version,evidence_epoch FROM account_operations_health WHERE account_id=1`).Scan(&failure, &epoch))
		require.Equal(t, wantFailure, failure)
		require.Equal(t, wantEpoch, epoch)
	}
	recordOperations(t, r, 1, "before-loss", false)
	readVersions(1, 0)
	require.NoError(t, r.MarkDegraded(ctx))
	staleEpoch, currentEpoch := int64(0), int64(1)
	now := time.Now().UTC()
	e := service.AccountOperationsOutcome{AccountID: 1, AttemptID: "stale-epoch", Terminal: true, ErrorClass: "account_auth", StartedAt: now, CompletedAt: now, EvidenceEpoch: &staleEpoch}
	require.NoError(t, r.RecordOutcome(ctx, e))
	readVersions(1, 0)
	e.AttemptID, e.EvidenceEpoch = "current-failure", &currentEpoch
	require.NoError(t, r.RecordOutcome(ctx, e))
	readVersions(2, 0) // Current failure fences the probe while health is still unknown.
	require.NoError(t, r.RecordOutcome(ctx, e))
	readVersions(2, 0) // Durable attempt dedup also protects the failure fence.
	recordOperations(t, r, 1, "complete-success", true)
	readVersions(2, 1) // A success never rewinds the failure version.
	e.AttemptID = "current-failure-slower-clock"
	e.CompletedAt = now.Add(-time.Second)
	require.NoError(t, r.RecordOutcome(ctx, e))
	readVersions(3, 1) // An application clock cannot hide a new accepted failure.
}

func TestAccountOperationsPostgresSealedFallbackModelCompatibility(t *testing.T) {
	db, r := operationsTestDB(t)
	seedOperations(t, db)
	configureRepositoryAtRest(t)
	_, sealed, cipher, err := credentialsStorageParams(map[string]any{"api_key": "private-key", "model_mapping": map[string]any{"other-model": "other-model"}})
	require.NoError(t, err)
	_, err = db.Exec(`UPDATE accounts SET credentials=$1,credentials_cipher=$2 WHERE id=3`, sealed, cipher)
	require.NoError(t, err)
	_, err = db.Exec(`UPDATE accounts SET schedulable=false WHERE type='oauth'`)
	require.NoError(t, err)
	_, err = r.SaveConfig(context.Background(), operationsConfig())
	require.NoError(t, err)
	var count int
	require.NoError(t, db.QueryRow(`SELECT count(*) FROM account_operations_fallback_demands WHERE state='unavailable'`).Scan(&count))
	require.Equal(t, 2, count)
	var schedulable bool
	require.NoError(t, db.QueryRow(`SELECT schedulable FROM accounts WHERE id=3`).Scan(&schedulable))
	require.False(t, schedulable)
}

func TestAccountOperationsPostgresExternalControllerKeepsScopeGuard(t *testing.T) {
	db, r := operationsTestDB(t)
	seedOperations(t, db)
	ctx := context.Background()
	_, err := db.Exec(`UPDATE accounts SET schedulable=false WHERE type='oauth'`)
	require.NoError(t, err)
	_, err = r.SaveConfig(ctx, operationsConfig())
	require.NoError(t, err)
	_, err = db.Exec(`UPDATE accounts SET schedulable=false WHERE id=3`)
	require.NoError(t, err)
	require.NoError(t, r.Reconcile(ctx))
	_, err = db.Exec(`UPDATE accounts SET schedulable=true WHERE id=3; UPDATE accounts SET schedulable=true WHERE id=1`)
	require.NoError(t, err)
	recordOperations(t, r, 1, "restored-first-group", true)
	var raw []byte
	var sched bool
	require.NoError(t, db.QueryRow(`SELECT schedulable,extra FROM accounts WHERE id=3`).Scan(&sched, &raw))
	require.True(t, sched)
	a := &service.Account{}
	require.NoError(t, json.Unmarshal(raw, &a.Extra))
	g1, g2 := int64(1), int64(2)
	require.False(t, service.AccountOperationsFallbackEligible(a, &g1, "gpt-test", "responses"))
	require.True(t, service.AccountOperationsFallbackEligible(a, &g2, "gpt-test", "responses"))
	_, err = db.Exec(`UPDATE accounts SET schedulable=true WHERE id=4`)
	require.NoError(t, err)
	recordOperations(t, r, 4, "restored-other-group", true)
	require.NoError(t, db.QueryRow(`SELECT schedulable,extra FROM accounts WHERE id=3`).Scan(&sched, &raw))
	require.True(t, sched)
	a.Extra = nil
	require.NoError(t, json.Unmarshal(raw, &a.Extra))
	require.False(t, service.AccountOperationsFallbackEligible(a, &g2, "gpt-test", "responses"))
}

func TestAccountOperationsPostgresDeliveryImmutableAndPendingAdmission(t *testing.T) {
	db, r := operationsTestDB(t)
	seedOperations(t, db)
	configureRepositoryAtRest(t)
	ctx := context.Background()
	snapshot := service.AdmissionSnapshot{ID: "snapshot", Version: 1, CreatedAt: time.Now(), Platform: "openai", Concurrency: 7, Priority: 31, LoadFactor: 2, GroupIDs: []int64{1}, WSMode: "off", ProxyMode: "direct", RequireVerification: true, AdmissionModel: "gpt-test"}
	require.NoError(t, r.BindAdmission(ctx, "order", snapshot))
	require.NoError(t, r.BindAdmission(ctx, "order", snapshot))
	changed := snapshot
	changed.Concurrency++
	require.ErrorIs(t, r.BindAdmission(ctx, "order", changed), service.ErrAccountOperationsConflict)
	require.ErrorIs(t, r.BindAdmission(ctx, "different-order", snapshot), service.ErrAccountOperationsConflict)
	d := service.DeliveryAdmission{SnapshotID: snapshot.ID, OrderID: "order", SupplierID: "supplier", SupplierOrderID: "upstream", Identity: "identity", Version: 1, Credentials: map[string]any{"access_token": "secret1", "email": "same@example.test"}, IdentityVerified: true, OrderVerified: true}
	out, err := r.AdmitDelivery(ctx, d)
	require.NoError(t, err)
	require.Equal(t, "review", out.State)
	require.Zero(t, out.AccountID)
	lease := time.Now().Add(24 * time.Hour).UTC()
	d.LeaseUntil = &lease
	out, err = r.AdmitDelivery(ctx, d)
	require.NoError(t, err)
	require.Equal(t, "pending_admission", out.State)
	require.Greater(t, out.AccountID, int64(4))
	id := out.AccountID
	again, err := r.AdmitDelivery(ctx, d)
	require.NoError(t, err)
	require.Equal(t, "pending_admission", again.State)
	require.Equal(t, id, again.AccountID)
	var token string
	require.NoError(t, db.QueryRow(`SELECT extra->'account_operations_admission'->>'token' FROM accounts WHERE id=$1`, id).Scan(&token))
	now := time.Now().UTC()
	require.NoError(t, r.RecordOutcome(ctx, service.AccountOperationsOutcome{AccountID: id, AttemptID: "strict-probe", StartedAt: now, CompletedAt: now, Terminal: true, Success: true, VerifiedProbe: true}))
	require.NoError(t, r.Recover(ctx, id, service.AccountOperationsRecovery{Confirm: true, PauseToken: token}))
	again, err = r.AdmitDelivery(ctx, d)
	require.NoError(t, err)
	require.Equal(t, "admitted", again.State)
	_, err = db.Exec(`UPDATE accounts SET concurrency=19,priority=83,schedulable=false WHERE id=$1;`, id)
	require.NoError(t, err)
	_, err = db.Exec(`DELETE FROM account_groups WHERE account_id=$1`, id)
	require.NoError(t, err)
	_, err = db.Exec(`INSERT INTO account_groups(account_id,group_id) VALUES($1,2)`, id)
	require.NoError(t, err)
	d.Version = 2
	d.Credentials["access_token"] = "secret2"
	changedLease := lease.Add(10 * 24 * time.Hour)
	d.LeaseUntil = &changedLease
	out, err = r.AdmitDelivery(ctx, d)
	require.NoError(t, err)
	require.Equal(t, "updated", out.State)
	require.Equal(t, id, out.AccountID)
	var concurrency, priority int
	var actualLease time.Time
	var sched bool
	var cipher string
	var raw []byte
	require.NoError(t, db.QueryRow(`SELECT concurrency,priority,expires_at,schedulable,credentials_cipher,credentials FROM accounts WHERE id=$1`, id).Scan(&concurrency, &priority, &actualLease, &sched, &cipher, &raw))
	require.Equal(t, 19, concurrency)
	require.Equal(t, 83, priority)
	require.WithinDuration(t, lease, actualLease, time.Microsecond)
	require.False(t, sched)
	require.NotContains(t, string(raw), "secret")
	require.NotEmpty(t, cipher)
	var group int64
	require.NoError(t, db.QueryRow(`SELECT group_id FROM account_groups WHERE account_id=$1`, id).Scan(&group))
	require.EqualValues(t, 2, group)
	d.OrderID = "other-order"
	_, err = r.AdmitDelivery(ctx, d)
	require.ErrorIs(t, err, service.ErrAdmissionReview)
}

func TestAccountOperationsPostgresDeliveryEgressProxyLockConflictRetainsPending(t *testing.T) {
	db, r := operationsTestDB(t)
	seedOperations(t, db)
	configureRepositoryAtRest(t)
	ctx := context.Background()
	var proxyID int64
	require.NoError(t, db.QueryRow(`INSERT INTO proxies(name,protocol,host,port,status) VALUES('operator proxy','http','127.0.0.1',3128,'active') RETURNING id`).Scan(&proxyID))
	snapshot := service.AdmissionSnapshot{ID: "egress-snapshot", Version: 1, CreatedAt: time.Now(), Platform: "openai", Concurrency: 3, Priority: 30, LoadFactor: 1, GroupIDs: []int64{1}, WSMode: "off", ProxyMode: "fixed", ProxyID: &proxyID}
	require.NoError(t, r.BindAdmission(ctx, "egress-order", snapshot))
	lease := time.Now().Add(time.Hour)
	delivery := service.DeliveryAdmission{SnapshotID: snapshot.ID, OrderID: "egress-order", SupplierID: "supplier", SupplierOrderID: "upstream-egress", Identity: "egress-identity", Version: 1, Credentials: map[string]any{"access_token": "private"}, LeaseUntil: &lease, IdentityVerified: true, OrderVerified: true}
	created, err := r.AdmitDelivery(ctx, delivery)
	require.NoError(t, err)
	require.Equal(t, "pending_admission", created.State)
	binding, err := r.DeliveryEgress(ctx, delivery)
	require.NoError(t, err)
	require.True(t, binding.Pending)
	admin, err := db.BeginTx(ctx, nil)
	require.NoError(t, err)
	defer admin.Rollback()
	_, err = admin.Exec(`UPDATE proxies SET name='edited proxy' WHERE id=$1`, proxyID)
	require.NoError(t, err)
	bounded, cancel := context.WithTimeout(ctx, time.Second)
	defer cancel()
	result, err := r.CompleteDeliveryEgress(bounded, binding, &proxyID)
	require.ErrorIs(t, err, service.ErrAccountOperationsConflict, "proxy contention must not block while holding the account lock")
	require.Equal(t, "pending_admission", result.State)
	var id int64
	require.NoError(t, admin.QueryRow(`SELECT id FROM accounts WHERE id=$1 FOR UPDATE NOWAIT`, created.AccountID).Scan(&id), "the failed binding releases its account locks before the administrator continues")
	require.NoError(t, admin.Commit())
	again, err := r.DeliveryEgress(ctx, delivery)
	require.NoError(t, err)
	require.Equal(t, binding.Token, again.Token)
	require.Equal(t, binding.OperationKey, again.OperationKey)
	var actualProxy sql.NullInt64
	require.NoError(t, db.QueryRow(`SELECT proxy_id FROM accounts WHERE id=$1`, created.AccountID).Scan(&actualProxy))
	require.False(t, actualProxy.Valid)
	result, err = r.CompleteDeliveryEgress(ctx, again, &proxyID)
	require.NoError(t, err)
	require.Equal(t, "admitted", result.State)
	repeated, err := r.AdmitDelivery(ctx, delivery)
	require.NoError(t, err)
	require.Equal(t, created.AccountID, repeated.AccountID)
	require.Equal(t, "admitted", repeated.State)
	var count int
	require.NoError(t, db.QueryRow(`SELECT count(*) FROM proxies WHERE id=$1`, proxyID).Scan(&count))
	require.Equal(t, 1, count, "operator proxy remains owned by its operator")
}
