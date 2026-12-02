package repository

import (
	"context"
	"database/sql"
	"os"
	"path/filepath"
	"sync"
	"testing"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/lib/pq"
	"github.com/stretchr/testify/require"
)

func admissionProbeTestDB(t *testing.T) (*sql.DB, *accountOperationsRepository) {
	t.Helper()
	db, repo := operationsTestDB(t)
	raw, err := os.ReadFile(filepath.Join("..", "..", "migrations", "403_account_operations_admission_probes.sql"))
	require.NoError(t, err)
	_, err = db.Exec(string(raw))
	require.NoError(t, err)
	_, err = db.Exec(`INSERT INTO groups(id,name) VALUES(1,'probe-group'); INSERT INTO accounts(id,name,platform,type,credentials,extra,schedulable) VALUES(1,'pending-delivery','openai','oauth','{"access_token":"local-fake-token"}','{"account_operations_admission":{"token":"test-token","phase":"awaiting_verification","model":"frozen-model"}}',true); INSERT INTO account_groups(account_id,group_id) VALUES(1,1); INSERT INTO account_operations_admission_snapshots(id,order_id,snapshot) VALUES('snapshot-probe','order-probe','{"require_verification":true,"admission_model":"frozen-model","proxy_mode":"direct"}'); INSERT INTO account_operations_deliveries(order_id,supplier_id,identity_hash,supplier_order_id,snapshot_id,version,credential_digest,account_id,state) VALUES('order-probe','supplier-probe','identity-probe','remote-probe','snapshot-probe',1,'local-digest',1,'pending_admission')`)
	require.NoError(t, err)
	return db, repo
}

func admissionProbeTestMutation(t *testing.T, repo *accountOperationsRepository, query string) {
	t.Helper()
	tx, _, err := repo.begin(context.Background())
	require.NoError(t, err)
	defer tx.Rollback()
	_, err = tx.Exec(query)
	require.NoError(t, err)
	require.NoError(t, tx.Commit())
}

func assertAdmissionProbeStillPending(t *testing.T, db *sql.DB) {
	t.Helper()
	var pending, verified bool
	require.NoError(t, db.QueryRow(`SELECT extra ? 'account_operations_admission',EXISTS(SELECT 1 FROM account_operations_health WHERE account_id=1 AND verified_at IS NOT NULL) FROM accounts WHERE id=1`).Scan(&pending, &verified))
	require.True(t, pending)
	require.False(t, verified, "failed, changed or uncertain probes must not leave reusable success evidence")
}

func TestAccountAdmissionProbePostgresOneLeaseAndSuccessfulAdmission(t *testing.T) {
	db, repo := admissionProbeTestDB(t)
	ctx := context.Background()
	jobs := make(chan *service.AccountAdmissionProbeJob, 2)
	errors := make(chan error, 2)
	var wg sync.WaitGroup
	for _, owner := range []string{"blue", "green"} {
		wg.Add(1)
		go func(owner string) {
			defer wg.Done()
			job, err := repo.ClaimAccountAdmissionProbe(ctx, owner)
			jobs <- job
			errors <- err
		}(owner)
	}
	wg.Wait()
	close(jobs)
	close(errors)
	for err := range errors {
		require.NoError(t, err)
	}
	var claimed *service.AccountAdmissionProbeJob
	for job := range jobs {
		if job != nil {
			require.Nil(t, claimed, "two replicas must not probe one quarantine simultaneously")
			claimed = job
		}
	}
	require.NotNil(t, claimed)
	require.Equal(t, "frozen-model", claimed.Model)
	require.NoError(t, repo.CompleteAccountAdmissionProbe(ctx, claimed, "passed"))
	var pending, enabled, verified bool
	var state string
	require.NoError(t, db.QueryRow(`SELECT a.extra ? 'account_operations_admission',a.schedulable,h.verified_at IS NOT NULL,d.state FROM accounts a JOIN account_operations_health h ON h.account_id=a.id JOIN account_operations_deliveries d ON d.account_id=a.id WHERE a.id=1`).Scan(&pending, &enabled, &verified, &state))
	require.False(t, pending)
	require.True(t, enabled)
	require.True(t, verified)
	require.Equal(t, "admitted", state)
	require.ErrorIs(t, repo.CompleteAccountAdmissionProbe(ctx, claimed, "passed"), service.ErrAccountOperationsConflict)
	next, err := repo.ClaimAccountAdmissionProbe(ctx, "another")
	require.NoError(t, err)
	require.Nil(t, next)
}

func TestAccountAdmissionProbePostgresDeferredAndExpiredLease(t *testing.T) {
	db, repo := admissionProbeTestDB(t)
	ctx := context.Background()
	for _, result := range []string{"failed", "inconclusive"} {
		_, err := db.Exec(`UPDATE account_operations_admission_probes SET next_probe_at=NOW()-INTERVAL '1 second'`)
		require.NoError(t, err)
		job, err := repo.ClaimAccountAdmissionProbe(ctx, "blue")
		require.NoError(t, err)
		require.NotNil(t, job)
		require.NoError(t, repo.CompleteAccountAdmissionProbe(ctx, job, result))
		assertAdmissionProbeStillPending(t, db)
	}
	_, err := db.Exec(`UPDATE account_operations_admission_probes SET next_probe_at=NOW()-INTERVAL '1 second'`)
	require.NoError(t, err)
	old, err := repo.ClaimAccountAdmissionProbe(ctx, "blue")
	require.NoError(t, err)
	require.NotNil(t, old)
	_, err = db.Exec(`UPDATE account_operations_admission_probes SET lease_until=NOW()-INTERVAL '1 second'`)
	require.NoError(t, err)
	next, err := repo.ClaimAccountAdmissionProbe(ctx, "green")
	require.NoError(t, err)
	require.NotNil(t, next)
	require.Greater(t, next.Fence, old.Fence)
	require.ErrorIs(t, repo.CompleteAccountAdmissionProbe(ctx, old, "passed"), service.ErrAccountOperationsConflict)
	assertAdmissionProbeStillPending(t, db)
	require.NoError(t, repo.CompleteAccountAdmissionProbe(ctx, next, "passed"))
}

func TestAccountAdmissionProbePostgresNeverProbesUnboundEgress(t *testing.T) {
	db, repo := admissionProbeTestDB(t)
	admissionProbeTestMutation(t, repo, `UPDATE accounts SET extra=jsonb_set(extra,'{account_operations_admission,phase}','"awaiting_egress"') WHERE id=1`)
	job, err := repo.ClaimAccountAdmissionProbe(context.Background(), "blue")
	require.NoError(t, err)
	require.Nil(t, job)
	assertAdmissionProbeStillPending(t, db)
}

func TestAccountAdmissionProbePostgresRejectsChangedEvidence(t *testing.T) {
	for name, mutation := range map[string]string{
		"credentials":       `UPDATE accounts SET credentials='{"access_token":"changed"}' WHERE id=1`,
		"proxy":             `INSERT INTO proxies(id,name,protocol,host,port,status) VALUES(1,'new proxy','http','127.0.0.1',9999,'active'); UPDATE accounts SET proxy_id=1 WHERE id=1`,
		"token":             `UPDATE accounts SET extra=jsonb_set(extra,'{account_operations_admission,token}','"new-token"') WHERE id=1`,
		"phase":             `UPDATE accounts SET extra=jsonb_set(extra,'{account_operations_admission,phase}','"awaiting_egress"') WHERE id=1`,
		"manual_pause":      `UPDATE accounts SET schedulable=false WHERE id=1`,
		"group":             `DELETE FROM account_groups WHERE account_id=1`,
		"degraded_observer": `UPDATE account_operations_config SET evidence_epoch=evidence_epoch+1,degraded_at=clock_timestamp() WHERE id`,
	} {
		t.Run(name, func(t *testing.T) {
			db, repo := admissionProbeTestDB(t)
			job, err := repo.ClaimAccountAdmissionProbe(context.Background(), "blue")
			require.NoError(t, err)
			require.NotNil(t, job)
			admissionProbeTestMutation(t, repo, mutation)
			require.NoError(t, repo.CompleteAccountAdmissionProbe(context.Background(), job, "passed"))
			assertAdmissionProbeStillPending(t, db)
			if name == "manual_pause" {
				var schedulable bool
				require.NoError(t, db.QueryRow(`SELECT schedulable FROM accounts WHERE id=1`).Scan(&schedulable))
				require.False(t, schedulable)
			}
		})
	}
}

func TestAccountAdmissionProbePostgresEpochBaselineAndLateResults(t *testing.T) {
	db, repo := admissionProbeTestDB(t)
	ctx := context.Background()
	config := service.DefaultAccountOperationsConfig()
	config.HealthEnabled = true
	config.Rules = []service.AccountHealthRule{{ID: "auth", Mode: "consecutive", Threshold: 1, WindowSeconds: 60, CooldownSeconds: 60, GroupIDs: []int64{1}, ErrorClasses: []string{"account_auth"}}}
	_, err := repo.SaveConfig(ctx, config)
	require.NoError(t, err)
	old, err := repo.ClaimAccountAdmissionProbe(ctx, "blue")
	require.NoError(t, err)
	require.NotNil(t, old)
	require.NoError(t, repo.MarkDegraded(ctx))
	// Deliberately skew metadata: equality of the captured generation, not an
	// application-clock comparison, must invalidate the old success.
	_, err = db.Exec(`UPDATE account_operations_config SET degraded_at=NOW()-INTERVAL '2 hours'; INSERT INTO account_operations_health(account_id,evidence_epoch,verified_epoch,last_failure_at) VALUES(1,0,0,NOW()-INTERVAL '1 second'); INSERT INTO account_operations_counters(account_id,rule_id,revision,consecutive) VALUES(1,'auth',1,99)`)
	require.NoError(t, err)
	old.StartedAt = time.Now().Add(2 * time.Hour)
	require.NoError(t, repo.CompleteAccountAdmissionProbe(ctx, old, "passed"))
	assertAdmissionProbeStillPending(t, db)
	_, err = db.Exec(`UPDATE account_operations_admission_probes SET next_probe_at=NOW()-INTERVAL '1 second'`)
	require.NoError(t, err)
	fresh, err := repo.ClaimAccountAdmissionProbe(ctx, "green")
	require.NoError(t, err)
	require.NotNil(t, fresh)
	require.EqualValues(t, 1, fresh.EvidenceEpoch)
	fresh.StartedAt = time.Now().Add(-2 * time.Hour)
	require.NoError(t, repo.CompleteAccountAdmissionProbe(ctx, fresh, "passed"))
	var evidenceEpoch, verifiedEpoch, counters int64
	var baseline, clearedFailure bool
	require.NoError(t, db.QueryRow(`SELECT evidence_epoch,verified_epoch,counter_epoch_started_at IS NOT NULL,last_failure_at IS NULL,(SELECT count(*) FROM account_operations_counters WHERE account_id=1) FROM account_operations_health WHERE account_id=1`).Scan(&evidenceEpoch, &verifiedEpoch, &baseline, &clearedFailure, &counters))
	require.EqualValues(t, 1, evidenceEpoch)
	require.EqualValues(t, 1, verifiedEpoch)
	require.True(t, baseline)
	require.True(t, clearedFailure)
	require.Zero(t, counters)
	for _, success := range []bool{true, false} {
		now := time.Now().Add(20 * time.Second)
		require.NoError(t, repo.RecordOutcome(ctx, service.AccountOperationsOutcome{AccountID: 1, AttemptID: "old-epoch-" + time.Now().String(), StartedAt: now, CompletedAt: now, Terminal: true, Success: success, ErrorClass: "account_auth", EvidenceEpoch: &old.EvidenceEpoch}))
	}
	var paused bool
	require.NoError(t, db.QueryRow(`SELECT pause_token IS NOT NULL FROM account_operations_health WHERE account_id=1`).Scan(&paused))
	require.False(t, paused)
	now := time.Now().UTC()
	require.NoError(t, repo.RecordOutcome(ctx, service.AccountOperationsOutcome{AccountID: 1, AttemptID: "new-epoch-real-failure", StartedAt: now, CompletedAt: now, Terminal: true, ErrorClass: "account_auth", EvidenceEpoch: &fresh.EvidenceEpoch}))
	require.NoError(t, db.QueryRow(`SELECT pause_token IS NOT NULL FROM account_operations_health WHERE account_id=1`).Scan(&paused))
	require.True(t, paused, "new baseline must permit threshold-one protection")
}

func TestAccountAdmissionProbePostgresNewEpochFailurePreventsRecovery(t *testing.T) {
	db, repo := admissionProbeTestDB(t)
	ctx := context.Background()
	config := service.DefaultAccountOperationsConfig()
	config.ObservationEnabled = true
	_, err := repo.SaveConfig(ctx, config)
	require.NoError(t, err)
	_, err = db.Exec(`INSERT INTO account_operations_health(account_id,evidence_epoch) VALUES(1,0)`)
	require.NoError(t, err)
	require.NoError(t, repo.MarkDegraded(ctx))
	job, err := repo.ClaimAccountAdmissionProbe(ctx, "green")
	require.NoError(t, err)
	require.NotNil(t, job)
	require.EqualValues(t, 1, job.EvidenceEpoch)
	// A valid result from a slow-clock replica is still a newly received failure.
	skewed := job.StartedAt.Add(-20 * time.Second)
	require.NoError(t, repo.RecordOutcome(ctx, service.AccountOperationsOutcome{AccountID: 1, AttemptID: "failure-during-new-epoch-probe", StartedAt: skewed, CompletedAt: skewed, Terminal: true, ErrorClass: "account_auth", EvidenceEpoch: &job.EvidenceEpoch}))
	var healthEpoch int64
	require.NoError(t, db.QueryRow(`SELECT evidence_epoch FROM account_operations_health WHERE account_id=1`).Scan(&healthEpoch))
	require.Zero(t, healthEpoch, "a failure must not establish a trusted health baseline")
	require.NoError(t, repo.CompleteAccountAdmissionProbe(ctx, job, "passed"))
	assertAdmissionProbeStillPending(t, db)
	var failureRetained bool
	require.NoError(t, db.QueryRow(`SELECT last_failure_at IS NOT NULL FROM account_operations_health WHERE account_id=1`).Scan(&failureRetained))
	require.True(t, failureRetained)
}

func seedAdmissionProbeProxy(t *testing.T, db *sql.DB) {
	t.Helper()
	_, err := db.Exec(`INSERT INTO proxies(id,name,protocol,host,port,status) VALUES(1,'shared proxy','http','127.0.0.1',9999,'active'); UPDATE accounts SET proxy_id=1 WHERE id=1`)
	require.NoError(t, err)
}

func waitAdmissionSQLBlock(t *testing.T, db *sql.DB, blocker int) {
	t.Helper()
	require.Eventually(t, func() bool {
		var waiting bool
		err := db.QueryRow(`SELECT EXISTS(SELECT 1 FROM pg_stat_activity WHERE $1=ANY(pg_blocking_pids(pid)))`, blocker).Scan(&waiting)
		return err == nil && waiting
	}, 3*time.Second, 10*time.Millisecond, "expected real concurrent SQL lock wait")
}

func TestAccountAdmissionProbePostgresLocksProxyThroughCompletion(t *testing.T) {
	db, repo := admissionProbeTestDB(t)
	seedAdmissionProbeProxy(t, db)
	ctx, cancel := context.WithTimeout(context.Background(), 8*time.Second)
	defer cancel()
	job, err := repo.ClaimAccountAdmissionProbe(ctx, "blue")
	require.NoError(t, err)
	gate, err := db.BeginTx(ctx, nil)
	require.NoError(t, err)
	defer gate.Rollback()
	var pid int
	require.NoError(t, gate.QueryRowContext(ctx, `SELECT pg_backend_pid()`).Scan(&pid))
	_, err = gate.ExecContext(ctx, `SELECT pg_advisory_xact_lock(74613,1)`)
	require.NoError(t, err)
	_, err = db.ExecContext(ctx, `CREATE FUNCTION pause_admission_success() RETURNS trigger LANGUAGE plpgsql AS $$ BEGIN PERFORM pg_advisory_xact_lock(74613,1); RETURN NEW; END $$; CREATE TRIGGER pause_admission_success BEFORE INSERT ON account_operations_health FOR EACH ROW EXECUTE FUNCTION pause_admission_success()`)
	require.NoError(t, err)
	complete := make(chan error, 1)
	go func() { complete <- repo.CompleteAccountAdmissionProbe(ctx, job, "passed") }()
	waitAdmissionSQLBlock(t, db, pid)
	edit, err := db.BeginTx(ctx, nil)
	require.NoError(t, err)
	_, err = edit.ExecContext(ctx, `SELECT id FROM proxies WHERE id=1 FOR NO KEY UPDATE NOWAIT`)
	var pgError *pq.Error
	require.ErrorAs(t, err, &pgError)
	require.Equal(t, pq.ErrorCode("55P03"), pgError.Code, "non-key proxy edits must be excluded after identity check")
	require.NoError(t, edit.Rollback())
	require.NoError(t, gate.Commit())
	require.NoError(t, <-complete)
	_, err = db.ExecContext(ctx, `UPDATE proxies SET host='127.0.0.2' WHERE id=1`)
	require.NoError(t, err)
}

func TestAccountAdmissionProbePostgresProxyEditLockOrderConflict(t *testing.T) {
	for _, path := range []string{"billing_snapshot", "expired_proxy"} {
		t.Run(path, func(t *testing.T) {
			db, repo := admissionProbeTestDB(t)
			seedAdmissionProbeProxy(t, db)
			ctx, cancel := context.WithTimeout(context.Background(), 8*time.Second)
			defer cancel()
			var editSQL string
			if path == "billing_snapshot" {
				_, err := db.Exec(`INSERT INTO accounts(id,name,platform,type,credentials,extra,proxy_id,schedulable) VALUES(2,'fallback','openai','apikey','{}','{"account_operations_fallback":{},"upstream_billing_probe":{}}',1,false)`)
				require.NoError(t, err)
				editSQL = `UPDATE accounts SET extra=extra-'upstream_billing_probe' WHERE id=2; UPDATE proxies SET host='127.0.0.2' WHERE id=1`
			} else {
				editSQL = `UPDATE proxies SET status='inactive' WHERE id=1; UPDATE accounts SET updated_at=clock_timestamp() WHERE proxy_id=1`
			}
			job, err := repo.ClaimAccountAdmissionProbe(ctx, "blue")
			require.NoError(t, err)
			gate, err := db.BeginTx(ctx, nil)
			require.NoError(t, err)
			defer gate.Rollback()
			var gatePID int
			require.NoError(t, gate.QueryRowContext(ctx, `SELECT pg_backend_pid() FROM account_operations_admission_probes WHERE account_id=1 FOR UPDATE`).Scan(&gatePID))
			edit, err := db.BeginTx(ctx, nil)
			require.NoError(t, err)
			defer edit.Rollback()
			_, err = edit.ExecContext(ctx, `SELECT id FROM proxies WHERE id=1 FOR NO KEY UPDATE`)
			require.NoError(t, err)
			complete := make(chan error, 1)
			go func() { complete <- repo.CompleteAccountAdmissionProbe(ctx, job, "passed") }()
			waitAdmissionSQLBlock(t, db, gatePID) // Completion now holds account/fallback locks.
			var completionPID int
			require.NoError(t, db.QueryRowContext(ctx, `SELECT pid FROM pg_stat_activity WHERE $1=ANY(pg_blocking_pids(pid)) LIMIT 1`, gatePID).Scan(&completionPID))
			edited := make(chan error, 1)
			go func() {
				_, err := edit.ExecContext(ctx, editSQL)
				edited <- err
			}()
			waitAdmissionSQLBlock(t, db, completionPID)
			require.NoError(t, gate.Commit())
			require.ErrorIs(t, <-complete, service.ErrAccountOperationsConflict, "must exit instead of waiting in a proxy/account lock cycle")
			require.NoError(t, <-edited)
			require.NoError(t, edit.Commit())
			require.NoError(t, repo.CompleteAccountAdmissionProbe(ctx, job, "passed"))
			assertAdmissionProbeStillPending(t, db) // Old identity cannot recover after the edit.
		})
	}
}

func TestAccountAdmissionProbePostgresClaimDuringProxyExpiry(t *testing.T) {
	db, repo := admissionProbeTestDB(t)
	seedAdmissionProbeProxy(t, db)
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	edit, err := db.BeginTx(ctx, nil)
	require.NoError(t, err)
	defer edit.Rollback()
	_, err = edit.ExecContext(ctx, `UPDATE proxies SET status='inactive' WHERE id=1`)
	require.NoError(t, err)
	job, err := repo.ClaimAccountAdmissionProbe(ctx, "blue")
	require.Nil(t, job)
	require.ErrorIs(t, err, service.ErrAccountOperationsConflict)
	_, err = edit.ExecContext(ctx, `UPDATE accounts SET updated_at=clock_timestamp() WHERE proxy_id=1`)
	require.NoError(t, err)
	require.NoError(t, edit.Commit())
	job, err = repo.ClaimAccountAdmissionProbe(ctx, "green")
	require.NoError(t, err)
	require.Nil(t, job)
	assertAdmissionProbeStillPending(t, db)
}
