package repository

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"slices"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/google/uuid"
	"github.com/lib/pq"
)

type accountOperationsRepository struct {
	db      *sql.DB
	changed func(context.Context, int64)
}

func NewAccountOperationsRepository(db *sql.DB, accounts service.AccountRepository) service.AccountOperationsRepository {
	r := &accountOperationsRepository{db: db}
	if a, ok := accounts.(*accountRepository); ok {
		r.changed = a.syncSchedulerAccountSnapshot
	}
	return r
}

// Lock order is the operations config row, accounts by ID, then domain rows.
// This bounded beta coordinator serializes only domain transactions. There is
// no supplier/probe/cache network I/O while the transaction is open.
func (r *accountOperationsRepository) begin(ctx context.Context) (*sql.Tx, service.AccountOperationsConfig, error) {
	return r.beginConfig(ctx, false)
}

// Successes share the configuration lock and lock only their own account. They
// never upgrade it: any fallback reconciliation runs in a new transaction.
func (r *accountOperationsRepository) beginConfig(ctx context.Context, shared bool) (*sql.Tx, service.AccountOperationsConfig, error) {
	tx, err := r.db.BeginTx(ctx, nil)
	if err != nil {
		return nil, service.AccountOperationsConfig{}, err
	}
	var raw []byte
	query := `SELECT config,evidence_epoch FROM account_operations_config WHERE id FOR UPDATE`
	if shared {
		query = `SELECT config,evidence_epoch FROM account_operations_config WHERE id FOR SHARE`
	}
	var c service.AccountOperationsConfig
	err = tx.QueryRowContext(ctx, query).Scan(&raw, &c.EvidenceEpoch)
	if err == nil {
		err = json.Unmarshal(raw, &c)
	}
	if err == nil {
		_, err = tx.ExecContext(ctx, `SELECT set_config('sub2api.account_operations_write','on',true)`)
	}
	if err != nil {
		_ = tx.Rollback()
		return nil, c, err
	}
	return tx, c, nil
}
func (r *accountOperationsRepository) GetConfig(ctx context.Context) (service.AccountOperationsConfig, error) {
	c := service.DefaultAccountOperationsConfig()
	var raw []byte
	err := r.db.QueryRowContext(ctx, `SELECT config,evidence_epoch FROM account_operations_config WHERE id`).Scan(&raw, &c.EvidenceEpoch)
	if err == nil {
		err = json.Unmarshal(raw, &c)
	}
	return c, err
}
func (r *accountOperationsRepository) SaveConfig(ctx context.Context, c service.AccountOperationsConfig) (service.AccountOperationsConfig, error) {
	if err := service.ValidateAccountOperationsConfig(c); err != nil {
		return c, err
	}
	tx, old, err := r.begin(ctx)
	if err != nil {
		return c, err
	}
	defer tx.Rollback()
	if c.Revision != old.Revision {
		return c, service.ErrAccountOperationsConflict
	}
	for _, rule := range c.Rules {
		var count int
		if err = tx.QueryRowContext(ctx, `SELECT count(*) FROM groups WHERE id=ANY($1) AND status='active' AND deleted_at IS NULL`, pq.Array(rule.GroupIDs)).Scan(&count); err != nil {
			return c, err
		}
		if count != len(rule.GroupIDs) {
			return c, service.ErrAccountOperationsInvalid
		}
	}
	for _, target := range c.RequestFallback.Targets {
		var valid bool
		if err = tx.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM accounts a JOIN account_groups ag ON ag.account_id=a.id JOIN groups g ON g.id=ag.group_id WHERE a.id=$1 AND g.id=$2 AND a.type='apikey' AND a.platform=g.platform AND a.platform='openai' AND a.status='active' AND a.deleted_at IS NULL AND g.status='active' AND g.deleted_at IS NULL AND a.parent_account_id IS NULL)`, target.AccountID, target.GroupID).Scan(&valid); err != nil {
			return c, err
		}
		if !valid {
			return c, service.ErrAccountOperationsInvalid
		}
	}
	c.Revision++
	c.EvidenceEpoch = old.EvidenceEpoch
	raw, err := json.Marshal(c)
	if err != nil {
		return c, err
	}
	if _, err = tx.ExecContext(ctx, `UPDATE account_operations_config SET revision=$1,config=$2,updated_at=clock_timestamp() WHERE id`, c.Revision, string(raw)); err != nil {
		return c, err
	}
	changed, err := r.reconcileTx(ctx, tx, c, time.Now().UTC())
	if err != nil {
		return c, err
	}
	if err = operationsEvent(ctx, tx, nil, nil, "configuration_changed", "policy_revision"); err != nil {
		return c, err
	}
	if err = tx.Commit(); err != nil {
		return c, err
	}
	r.publish(ctx, changed)
	return c, nil
}

func operationsEvent(ctx context.Context, tx *sql.Tx, account, group *int64, kind, reason string) error {
	_, err := tx.ExecContext(ctx, `INSERT INTO account_operations_events(account_id,group_id,kind,reason) VALUES($1,$2,$3,$4)`, account, group, kind, reason)
	return err
}
func (r *accountOperationsRepository) publish(ctx context.Context, ids []int64) {
	if r.changed == nil {
		return
	}
	slices.Sort(ids)
	ids = slices.Compact(ids)
	for _, id := range ids {
		r.changed(ctx, id)
	}
}

// Lock before inserting FK-backed outcomes: otherwise their implicit account
// key-share locks can invert an administrator's ordered bulk account locks.
func lockOperationsTransitionAccounts(ctx context.Context, tx *sql.Tx, c service.AccountOperationsConfig, additional ...int64) error {
	ids := append([]int64(nil), additional...)
	for _, target := range c.RequestFallback.Targets {
		ids = append(ids, target.AccountID)
	}
	rows, err := tx.QueryContext(ctx, `SELECT id FROM accounts WHERE id=ANY($1) OR extra ? 'account_operations_fallback' ORDER BY id FOR UPDATE`, pq.Array(ids))
	if err != nil {
		return err
	}
	defer rows.Close()
	for rows.Next() {
		var id int64
		if err = rows.Scan(&id); err != nil {
			return err
		}
	}
	return rows.Err()
}

func (r *accountOperationsRepository) RecordOutcome(ctx context.Context, e service.AccountOperationsOutcome) error {
	if !e.Terminal || e.AccountID <= 0 || e.AttemptID == "" {
		return service.ErrAccountOperationsInvalid
	}
	if !e.Success && service.AccountHealthOutcomeExcluded(e) && !e.VerifiedProbe {
		return nil
	}
	e.ErrorCode = service.AccountHealthErrorCode(e.ErrorCode)
	if e.CompletedAt.IsZero() {
		e.CompletedAt = time.Now().UTC()
	}
	if e.StartedAt.IsZero() {
		e.StartedAt = e.CompletedAt
	}
	// PostgreSQL timestamps have microsecond precision. Compare and persist the
	// same precision so a late success within one microsecond cannot reset a
	// later failure through a rounding difference on another replica.
	e.StartedAt = e.StartedAt.Truncate(time.Microsecond)
	e.CompletedAt = e.CompletedAt.Truncate(time.Microsecond)
	if e.CompletedAt.After(time.Now().Add(time.Minute)) || e.CompletedAt.Before(time.Now().Add(-24*time.Hour)) {
		return service.ErrAccountOperationsInvalid
	}
	tx, c, err := r.beginConfig(ctx, e.Success)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if !c.ObservationEnabled && !c.HealthEnabled && !c.RequestFallback.Enabled && !e.VerifiedProbe {
		return nil
	}
	query := `SELECT type,ARRAY(SELECT group_id FROM account_groups WHERE account_id=a.id ORDER BY group_id) FROM accounts a WHERE id=$1 AND deleted_at IS NULL AND parent_account_id IS NULL`
	if e.Success {
		query += ` FOR UPDATE`
	} else {
		if err = lockOperationsTransitionAccounts(ctx, tx, c, e.AccountID); err != nil {
			return err
		}
	}
	var groups pq.Int64Array
	var accountType string
	err = tx.QueryRowContext(ctx, query, e.AccountID).Scan(&accountType, &groups)
	if errors.Is(err, sql.ErrNoRows) {
		return nil
	}
	if err != nil {
		return err
	}
	if !e.Success && !service.IsAccountHealthError(e.ErrorClass) && !e.VerifiedProbe {
		custom := false
		for _, rule := range c.Rules {
			if service.AccountHealthRuleMatches(rule, e) && slices.ContainsFunc([]int64(groups), func(g int64) bool { return slices.Contains(rule.GroupIDs, g) }) {
				custom = true
				break
			}
		}
		if !custom {
			return nil
		}
		e.ErrorClass = "account_custom"
	}
	if e.Success {
		e.ErrorClass = ""
	}
	insert, err := tx.ExecContext(ctx, `INSERT INTO account_operations_outcomes(account_id,attempt_id,completed_at,success,error_class,revision) VALUES($1,$2,$3,$4,$5,$6) ON CONFLICT DO NOTHING`, e.AccountID, e.AttemptID, e.CompletedAt, e.Success, e.ErrorClass, c.Revision)
	if err != nil {
		return err
	}
	n, err := insert.RowsAffected()
	if err != nil || n == 0 {
		return err
	}
	if e.EvidenceEpoch != nil && *e.EvidenceEpoch != c.EvidenceEpoch {
		// A replica can have an old cached epoch for at most one refresh. A
		// queued pre-loss success must not restore confidence on its arrival.
		return tx.Commit()
	}
	var oldSuccess, oldFailure, counterEpochStarted *time.Time
	var evidenceEpoch int64
	var updated time.Time
	var oldPause sql.NullString
	err = tx.QueryRowContext(ctx, `SELECT h.last_success_at,h.last_failure_at,h.pause_token,c.updated_at,COALESCE(h.evidence_epoch,0),h.counter_epoch_started_at FROM account_operations_config c LEFT JOIN account_operations_health h ON h.account_id=$1 WHERE c.id`, e.AccountID).Scan(&oldSuccess, &oldFailure, &oldPause, &updated, &evidenceEpoch, &counterEpochStarted)
	if err != nil {
		return err
	}
	evidenceLost := evidenceEpoch != c.EvidenceEpoch
	if counterEpochStarted != nil && !e.CompletedAt.After(*counterEpochStarted) {
		if !e.Success {
			// Current-generation failures still fence a concurrent admission
			// probe, even when their clock cannot advance the counter baseline.
			if _, err = tx.ExecContext(ctx, `UPDATE account_operations_health SET failure_version=failure_version+1 WHERE account_id=$1`, e.AccountID); err != nil {
				return err
			}
		}
		return tx.Commit()
	}
	reestablish := evidenceLost && e.Success && (oldFailure == nil || e.CompletedAt.After(*oldFailure))
	meaningful := evidenceLost || oldSuccess == nil || oldFailure != nil && !oldSuccess.After(*oldFailure) || oldSuccess != nil && e.CompletedAt.Sub(*oldSuccess) > time.Duration(c.FreshnessSeconds)*time.Second
	if !e.Success {
		meaningful = oldFailure == nil || oldSuccess != nil && oldSuccess.After(*oldFailure)
	}
	if oldPause.Valid {
		meaningful = false
	}
	_, err = tx.ExecContext(ctx, `INSERT INTO account_operations_health(account_id,last_success_at,last_failure_at,evidence_epoch,counter_epoch_started_at,failure_version) VALUES($1,CASE WHEN $2 THEN $3::timestamptz END,CASE WHEN NOT $2 THEN $3::timestamptz END,CASE WHEN $4 THEN $5 ELSE 0 END,CASE WHEN $4 THEN $3::timestamptz END,CASE WHEN $2 THEN 0 ELSE 1 END) ON CONFLICT(account_id) DO UPDATE SET last_success_at=CASE WHEN $4 THEN $3 WHEN $2 THEN GREATEST(account_operations_health.last_success_at,$3) ELSE account_operations_health.last_success_at END,last_failure_at=CASE WHEN NOT $2 THEN GREATEST(account_operations_health.last_failure_at,$3) ELSE account_operations_health.last_failure_at END,evidence_epoch=CASE WHEN $4 THEN $5 ELSE account_operations_health.evidence_epoch END,counter_epoch_started_at=CASE WHEN $4 THEN $3 ELSE account_operations_health.counter_epoch_started_at END,failure_version=account_operations_health.failure_version+CASE WHEN $2 THEN 0 ELSE 1 END`, e.AccountID, e.Success, e.CompletedAt, reestablish, c.EvidenceEpoch)
	if err != nil {
		return err
	}
	if e.VerifiedProbe && e.Success {
		if _, err = tx.ExecContext(ctx, `UPDATE account_operations_health SET verified_at=$2,verified_started_at=$3,verified_epoch=$4 WHERE account_id=$1 AND (verified_at IS NULL OR verified_at<$2 OR verified_epoch<>$4)`, e.AccountID, e.CompletedAt, e.StartedAt, c.EvidenceEpoch); err != nil {
			return err
		}
	}
	var pauseRule *service.AccountHealthRule
	needsCounterUpdate := !e.Success || oldFailure != nil && (oldSuccess == nil || !oldSuccess.After(*oldFailure))
	if evidenceLost {
		// A lost success may have broken any old streak; a lost failure leaves
		// a window incomplete. Only a complete success after the loss epoch
		// establishes a new counting baseline, for both modes.
		needsCounterUpdate = false
		if reestablish {
			if _, err = tx.ExecContext(ctx, `DELETE FROM account_operations_counters WHERE account_id=$1`, e.AccountID); err != nil {
				return err
			}
		}
	}
	if c.HealthEnabled && needsCounterUpdate && accountType == service.AccountTypeOAuth && !e.StartedAt.Before(updated) {
		for _, rule := range c.Rules {
			applies := false
			for _, g := range groups {
				if slices.Contains(rule.GroupIDs, g) {
					applies = true
					break
				}
			}
			if !applies {
				continue
			}
			var revision int64
			var consecutive int
			var raw []byte
			err = tx.QueryRowContext(ctx, `SELECT revision,consecutive,to_json(failures) FROM account_operations_counters WHERE account_id=$1 AND rule_id=$2`, e.AccountID, rule.ID).Scan(&revision, &consecutive, &raw)
			if err != nil && !errors.Is(err, sql.ErrNoRows) {
				return err
			}
			v := service.AccountHealthCounter{}
			if err == nil && revision == c.Revision {
				v.Consecutive = consecutive
				if err = json.Unmarshal(raw, &v.Failures); err != nil {
					return err
				}
			}
			counterOutcome := e
			// A delayed completion from another replica must not reset a streak
			// whose later failure has already committed.
			if e.Success && oldFailure != nil && !e.CompletedAt.After(*oldFailure) {
				counterOutcome.Terminal = false
			}
			if !e.Success && rule.Mode == "consecutive" && oldSuccess != nil && !e.CompletedAt.After(*oldSuccess) {
				counterOutcome.Terminal = false
			}
			v, trigger := service.AdvanceAccountHealthCounter(v, rule, counterOutcome)
			_, err = tx.ExecContext(ctx, `INSERT INTO account_operations_counters(account_id,rule_id,revision,consecutive,failures) VALUES($1,$2,$3,$4,$5) ON CONFLICT(account_id,rule_id) DO UPDATE SET revision=EXCLUDED.revision,consecutive=EXCLUDED.consecutive,failures=EXCLUDED.failures`, e.AccountID, rule.ID, c.Revision, v.Consecutive, pq.Array(v.Failures))
			if err != nil {
				return err
			}
			if trigger && (pauseRule == nil || rule.CooldownSeconds > pauseRule.CooldownSeconds) {
				copy := rule
				pauseRule = &copy
			}
		}
	}
	changed := []int64{}
	if pauseRule != nil {
		var token sql.NullString
		if err = tx.QueryRowContext(ctx, `SELECT pause_token FROM account_operations_health WHERE account_id=$1`, e.AccountID).Scan(&token); err != nil {
			return err
		}
		if !token.Valid {
			token.String = uuid.NewString()
			until := e.CompletedAt.Add(time.Duration(pauseRule.CooldownSeconds) * time.Second)
			if _, err = tx.ExecContext(ctx, `UPDATE account_operations_health SET pause_token=$2,paused_at=$3,pause_until=$4,rule_id=$5,revision=$6 WHERE account_id=$1`, e.AccountID, token.String, e.CompletedAt, until, pauseRule.ID, c.Revision); err != nil {
				return err
			}
			// Durable pause first participates in reconciliation. Account projection
			// and fallback changes below become visible together at commit.
			ids, err := r.reconcileTx(ctx, tx, c, time.Now().UTC())
			if err != nil {
				return err
			}
			changed = append(changed, ids...)
			if _, err = tx.ExecContext(ctx, `UPDATE accounts SET extra=jsonb_set(COALESCE(extra,'{}'),'{account_operations_pause}',jsonb_build_object('token',$2::text)),updated_at=clock_timestamp() WHERE id=$1`, e.AccountID, token.String); err != nil {
				return err
			}
			if err = enqueueSchedulerOutbox(ctx, tx, service.SchedulerOutboxEventAccountChanged, &e.AccountID, nil, nil); err != nil {
				return err
			}
			if err = operationsEvent(ctx, tx, &e.AccountID, nil, "health_paused", pauseRule.Mode+"_threshold"); err != nil {
				return err
			}
			changed = append(changed, e.AccountID)
		}
	} else if !e.Success && c.RequestFallback.Enabled && meaningful {
		ids, err := r.reconcileTx(ctx, tx, c, time.Now().UTC())
		if err != nil {
			return err
		}
		changed = append(changed, ids...)
	}
	if err = tx.Commit(); err != nil {
		return err
	}
	r.publish(ctx, changed)
	if e.Success && c.RequestFallback.Enabled && meaningful {
		return r.reconcileHealthTransition(ctx)
	}
	return nil
}

func (r *accountOperationsRepository) reconcileHealthTransition(ctx context.Context) error {
	tx, c, err := r.begin(ctx)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	ids, err := r.reconcileTx(ctx, tx, c, time.Now().UTC())
	if err != nil {
		return err
	}
	if err = tx.Commit(); err != nil {
		return err
	}
	r.publish(ctx, ids)
	return nil
}

func (r *accountOperationsRepository) MarkDegraded(ctx context.Context) error {
	_, err := r.db.ExecContext(ctx, `UPDATE account_operations_config SET degraded_at=clock_timestamp(),evidence_epoch=evidence_epoch+1 WHERE id`)
	return err
}
func (r *accountOperationsRepository) Reconcile(ctx context.Context) error {
	tx, c, err := r.begin(ctx)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	var at sql.NullTime
	if err = tx.QueryRowContext(ctx, `SELECT reconciled_at FROM account_operations_config WHERE id`).Scan(&at); err != nil {
		return err
	}
	if at.Valid && time.Since(at.Time) < 4*time.Second {
		return nil
	}
	ids, err := r.reconcileTx(ctx, tx, c, time.Now().UTC())
	if err != nil {
		return err
	}
	if _, err = tx.ExecContext(ctx, `UPDATE account_operations_config SET reconciled_at=clock_timestamp() WHERE id`); err != nil {
		return err
	}
	if _, err = tx.ExecContext(ctx, `DELETE FROM account_operations_outcomes WHERE (account_id,attempt_id) IN (SELECT account_id,attempt_id FROM account_operations_outcomes WHERE completed_at<NOW()-INTERVAL '2 days' ORDER BY completed_at LIMIT 1000)`); err != nil {
		return err
	}
	if err = tx.Commit(); err != nil {
		return err
	}
	r.publish(ctx, ids)
	return nil
}

func (r *accountOperationsRepository) Events(ctx context.Context, before int64, limit int) ([]service.AccountOperationsEvent, error) {
	rows, err := r.db.QueryContext(ctx, `SELECT id,account_id,group_id,kind,reason,created_at FROM account_operations_events WHERE ($1::bigint=0 OR id<$1) ORDER BY id DESC LIMIT $2`, before, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []service.AccountOperationsEvent{}
	for rows.Next() {
		var e service.AccountOperationsEvent
		if err = rows.Scan(&e.ID, &e.AccountID, &e.GroupID, &e.Kind, &e.Reason, &e.CreatedAt); err != nil {
			return nil, err
		}
		out = append(out, e)
	}
	return out, rows.Err()
}
