package repository

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"strings"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/lib/pq"
)

type admissionProbeState struct {
	token, phase, model, identity string
	eligible                      bool
}

func loadAdmissionProbeState(ctx context.Context, tx *sql.Tx, id int64) (admissionProbeState, error) {
	var state admissionProbeState
	var extra, credentials, snapshot []byte
	var cipher, proxy, groups, status string
	var proxyID sql.NullInt64
	var schedulable, expiryGuard bool
	var expires *time.Time
	var updated, now time.Time
	err := tx.QueryRowContext(ctx, `SELECT a.extra,a.credentials,COALESCE(a.credentials_cipher,''),a.proxy_id,a.schedulable,a.status,a.expires_at,a.auto_pause_on_expired,a.updated_at,ARRAY(SELECT group_id FROM account_groups WHERE account_id=a.id ORDER BY group_id)::text,s.snapshot,clock_timestamp() FROM accounts a JOIN account_operations_deliveries d ON d.account_id=a.id JOIN account_operations_admission_snapshots s ON s.id=d.snapshot_id AND s.order_id=d.order_id WHERE a.id=$1 AND a.deleted_at IS NULL ORDER BY d.updated_at DESC LIMIT 1`, id).Scan(&extra, &credentials, &cipher, &proxyID, &schedulable, &status, &expires, &expiryGuard, &updated, &groups, &snapshot, &now)
	if err != nil {
		return state, err
	}
	var values map[string]any
	var intent service.AdmissionSnapshot
	if json.Unmarshal(extra, &values) != nil || json.Unmarshal(snapshot, &intent) != nil {
		return state, service.ErrAccountOperationsInvalid
	}
	marker, _ := values[service.AccountOperationsAdmissionKey].(map[string]any)
	state.token, _ = marker["token"].(string)
	state.phase, _ = marker["phase"].(string)
	state.model = intent.AdmissionModel
	state.eligible = state.token != "" && state.phase == "awaiting_verification" && intent.RequireVerification && state.model != "" && marker["model"] == state.model && schedulable && status == service.StatusActive && !(expiryGuard && expires != nil && !expires.After(now))
	if proxyID.Valid {
		// The account lock fixes proxy_id; SHARE also prevents non-key proxy
		// edits between this identity check and the admission commit. Proxy edits
		// can lock accounts in the reverse order, so never wait holding accounts.
		err = tx.QueryRowContext(ctx, `SELECT to_jsonb(p)::text FROM proxies p WHERE id=$1 AND deleted_at IS NULL FOR SHARE NOWAIT`, proxyID.Int64).Scan(&proxy)
		var pgError *pq.Error
		if errors.As(err, &pgError) && pgError.Code == "55P03" {
			return state, service.ErrAccountOperationsConflict
		}
		if err != nil && !errors.Is(err, sql.ErrNoRows) {
			return state, err
		}
		var p struct {
			Status string `json:"status"`
		}
		if json.Unmarshal([]byte(proxy), &p) != nil || p.Status != service.StatusActive {
			state.eligible = false
		}
	} else if intent.ProxyMode != "direct" {
		state.eligible = false
	}
	// The digest stays inside the leased job. Neither credentials nor the proxy
	// document is written to job metadata, domain events or logs.
	raw, _ := json.Marshal([]any{json.RawMessage(credentials), cipher, proxyID, proxy, groups, updated, expires, expiryGuard, schedulable, status})
	state.identity = operationsDigest(raw)
	return state, nil
}

func (r *accountOperationsRepository) ClaimAccountAdmissionProbe(ctx context.Context, owner string) (*service.AccountAdmissionProbeJob, error) {
	if owner == "" || len(owner) > 160 || strings.ContainsAny(owner, "\r\n\x00") {
		return nil, service.ErrAccountOperationsInvalid
	}
	tx, config, err := r.begin(ctx)
	if err != nil {
		return nil, err
	}
	defer tx.Rollback()
	var id int64
	err = tx.QueryRowContext(ctx, `SELECT a.id FROM accounts a JOIN account_operations_deliveries d ON d.account_id=a.id JOIN account_operations_admission_snapshots s ON s.id=d.snapshot_id AND s.order_id=d.order_id LEFT JOIN account_operations_admission_probes j ON j.account_id=a.id WHERE a.deleted_at IS NULL AND a.schedulable AND a.status='active' AND a.extra->'account_operations_admission'->>'phase'='awaiting_verification' AND COALESCE(a.extra->'account_operations_admission'->>'token','')<>'' AND s.snapshot->>'require_verification'='true' AND COALESCE(s.snapshot->>'admission_model','')<>'' AND a.extra->'account_operations_admission'->>'model'=s.snapshot->>'admission_model' AND (NOT a.auto_pause_on_expired OR a.expires_at IS NULL OR a.expires_at>clock_timestamp()) AND (a.proxy_id IS NULL OR EXISTS(SELECT 1 FROM proxies p WHERE p.id=a.proxy_id AND p.deleted_at IS NULL AND p.status='active')) AND (s.snapshot->>'proxy_mode'='direct' OR a.proxy_id IS NOT NULL) AND (j.lease_until IS NULL OR j.lease_until<=clock_timestamp()) AND (j.account_id IS NULL OR j.next_probe_at<=clock_timestamp() OR j.pause_token<>a.extra->'account_operations_admission'->>'token') ORDER BY COALESCE(j.next_probe_at,a.created_at),a.id FOR UPDATE OF a SKIP LOCKED LIMIT 1`).Scan(&id)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	state, err := loadAdmissionProbeState(ctx, tx, id)
	if err != nil || !state.eligible {
		return nil, err
	}
	job := &service.AccountAdmissionProbeJob{AccountID: id, Owner: owner, Token: state.token, Model: state.model, Identity: state.identity, EvidenceEpoch: config.EvidenceEpoch}
	if err = tx.QueryRowContext(ctx, `SELECT COALESCE((SELECT failure_version FROM account_operations_health WHERE account_id=$1),0)`, id).Scan(&job.FailureVersion); err != nil {
		return nil, err
	}
	err = tx.QueryRowContext(ctx, `INSERT INTO account_operations_admission_probes(account_id,pause_token,model,identity_digest,lease_owner,lease_until,started_at,evidence_epoch,failure_version) VALUES($1,$2,$3,$4,$5,clock_timestamp()+INTERVAL '120 seconds',clock_timestamp(),$6,$7) ON CONFLICT(account_id) DO UPDATE SET pause_token=EXCLUDED.pause_token,model=EXCLUDED.model,identity_digest=EXCLUDED.identity_digest,evidence_epoch=EXCLUDED.evidence_epoch,failure_version=EXCLUDED.failure_version,lease_owner=EXCLUDED.lease_owner,lease_fence=account_operations_admission_probes.lease_fence+1,lease_until=EXCLUDED.lease_until,started_at=EXCLUDED.started_at,attempts=account_operations_admission_probes.attempts+1,outcome='pending',updated_at=clock_timestamp() RETURNING lease_fence,started_at`, id, state.token, state.model, state.identity, owner, job.EvidenceEpoch, job.FailureVersion).Scan(&job.Fence, &job.StartedAt)
	if err != nil {
		return nil, err
	}
	if err = tx.Commit(); err != nil {
		return nil, err
	}
	return job, nil
}

func (r *accountOperationsRepository) CompleteAccountAdmissionProbe(ctx context.Context, job *service.AccountAdmissionProbeJob, outcome string) error {
	if job == nil || job.AccountID <= 0 || (outcome != "passed" && outcome != "failed" && outcome != "inconclusive") {
		return service.ErrAccountOperationsInvalid
	}
	tx, config, err := r.begin(ctx)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if err = lockOperationsTransitionAccounts(ctx, tx, config, job.AccountID); err != nil {
		return err
	}
	var valid bool
	var started time.Time
	err = tx.QueryRowContext(ctx, `SELECT COALESCE(lease_owner=$2 AND lease_fence=$3 AND pause_token=$4 AND model=$5 AND identity_digest=$6 AND evidence_epoch=$7 AND failure_version=$8 AND lease_until>clock_timestamp(),false),started_at FROM account_operations_admission_probes WHERE account_id=$1 FOR UPDATE`, job.AccountID, job.Owner, job.Fence, job.Token, job.Model, job.Identity, job.EvidenceEpoch, job.FailureVersion).Scan(&valid, &started)
	if err != nil {
		return err
	}
	if !valid {
		return service.ErrAccountOperationsConflict
	}
	state, err := loadAdmissionProbeState(ctx, tx, job.AccountID)
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return err
	}
	if err != nil || !state.eligible || state.token != job.Token || state.model != job.Model || state.identity != job.Identity || job.EvidenceEpoch != config.EvidenceEpoch {
		outcome = "stale"
	}
	var failureVersion int64
	if err = tx.QueryRowContext(ctx, `SELECT COALESCE((SELECT failure_version FROM account_operations_health WHERE account_id=$1),0)`, job.AccountID).Scan(&failureVersion); err != nil {
		return err
	}
	if failureVersion != job.FailureVersion && outcome == "passed" {
		outcome = "stale"
	}
	changed := []int64{}
	if outcome == "passed" {
		if _, err = tx.ExecContext(ctx, `INSERT INTO account_operations_health(account_id,last_success_at,verified_at,verified_started_at,evidence_epoch,verified_epoch,counter_epoch_started_at) VALUES($1,clock_timestamp(),clock_timestamp(),$2,$3,$3,clock_timestamp()) ON CONFLICT(account_id) DO UPDATE SET last_success_at=EXCLUDED.last_success_at,last_failure_at=NULL,verified_at=EXCLUDED.verified_at,verified_started_at=EXCLUDED.verified_started_at,evidence_epoch=EXCLUDED.evidence_epoch,verified_epoch=EXCLUDED.verified_epoch,counter_epoch_started_at=EXCLUDED.counter_epoch_started_at`, job.AccountID, started, job.EvidenceEpoch); err != nil {
			return err
		}
		if _, err = tx.ExecContext(ctx, `DELETE FROM account_operations_counters WHERE account_id=$1`, job.AccountID); err != nil {
			return err
		}
		// Never set schedulable=true here. Manual and other-controller pauses
		// retain their state; only this exact admission token is consumed.
		if _, err = tx.ExecContext(ctx, `UPDATE accounts SET extra=extra-'account_operations_admission',updated_at=clock_timestamp() WHERE id=$1`, job.AccountID); err != nil {
			return err
		}
		if _, err = tx.ExecContext(ctx, `UPDATE account_operations_deliveries SET state='admitted',reason='',updated_at=clock_timestamp() WHERE account_id=$1`, job.AccountID); err != nil {
			return err
		}
		changed, err = r.reconcileTx(ctx, tx, config, time.Now().UTC())
		if err != nil {
			return err
		}
		if err = enqueueSchedulerOutbox(ctx, tx, service.SchedulerOutboxEventAccountChanged, &job.AccountID, nil, nil); err != nil {
			return err
		}
		if err = operationsEvent(ctx, tx, &job.AccountID, nil, "health_recovered", "verified_admission_success"); err != nil {
			return err
		}
		changed = append(changed, job.AccountID)
	} else if err = operationsEvent(ctx, tx, &job.AccountID, nil, "admission_probe_deferred", outcome); err != nil {
		return err
	}
	if _, err = tx.ExecContext(ctx, `UPDATE account_operations_admission_probes SET lease_owner='',lease_until=NULL,next_probe_at=clock_timestamp()+INTERVAL '30 seconds',outcome=$2,updated_at=clock_timestamp() WHERE account_id=$1`, job.AccountID, outcome); err != nil {
		return err
	}
	if err = tx.Commit(); err != nil {
		return err
	}
	r.publish(ctx, changed)
	return nil
}
