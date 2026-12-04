package repository

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/lib/pq"
	"github.com/shopspring/decimal"
)

type accountProcurementRepository struct{ db *sql.DB }

func NewAccountProcurementRepository(db *sql.DB) service.AccountProcurementRepository {
	return &accountProcurementRepository{db: db}
}

func (r *accountProcurementRepository) Config(ctx context.Context) (*service.AccountProcurementConfig, error) {
	var cfg service.AccountProcurementConfig
	err := r.db.QueryRowContext(ctx, `SELECT purchasing_enabled,automation_enabled,revision FROM account_procurement_config WHERE singleton`).Scan(&cfg.PurchasingEnabled, &cfg.AutomationEnabled, &cfg.Revision)
	return &cfg, err
}

func (r *accountProcurementRepository) SaveConfig(ctx context.Context, cfg service.AccountProcurementConfig) (*service.AccountProcurementConfig, error) {
	err := r.db.QueryRowContext(ctx, `UPDATE account_procurement_config SET purchasing_enabled=$1,automation_enabled=$2,revision=revision+1 WHERE singleton AND revision=$3 RETURNING revision`, cfg.PurchasingEnabled, cfg.AutomationEnabled, cfg.Revision).Scan(&cfg.Revision)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, service.ErrProcurementConflict
	}
	return &cfg, err
}

func (r *accountProcurementRepository) Rules(ctx context.Context) ([]service.AccountProcurementRule, error) {
	rows, err := r.db.QueryContext(ctx, `SELECT id,revision,config,enabled FROM account_procurement_rules ORDER BY id LIMIT 500`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	items := make([]service.AccountProcurementRule, 0)
	for rows.Next() {
		var rule service.AccountProcurementRule
		var raw []byte
		var id, revision int64
		var enabled bool
		if err := rows.Scan(&id, &revision, &raw, &enabled); err != nil {
			return nil, err
		}
		if err := json.Unmarshal(raw, &rule); err != nil {
			return nil, err
		}
		rule.ID, rule.Revision, rule.Enabled = id, revision, enabled
		items = append(items, rule)
	}
	return items, rows.Err()
}

func (r *accountProcurementRepository) SaveRule(ctx context.Context, rule *service.AccountProcurementRule) error {
	raw, err := json.Marshal(rule)
	if err != nil {
		return err
	}
	if rule.ID == 0 {
		return r.db.QueryRowContext(ctx, `INSERT INTO account_procurement_rules(config,enabled) VALUES($1,$2) RETURNING id,revision`, raw, rule.Enabled).Scan(&rule.ID, &rule.Revision)
	}
	err = r.db.QueryRowContext(ctx, `UPDATE account_procurement_rules SET config=$1,enabled=$2,revision=revision+1,updated_at=NOW() WHERE id=$3 AND revision=$4 RETURNING revision`, raw, rule.Enabled, rule.ID, rule.Revision).Scan(&rule.Revision)
	if errors.Is(err, sql.ErrNoRows) {
		return service.ErrProcurementConflict
	}
	return err
}

const procurementOrderColumns = `id,request_id,snapshot,connection_cipher,progress,supplier_order_id,budget_state,demand_blocking,unblocked_at,submission_started_at,attempts,next_poll_at,poll_stopped,lease_owner,lease_fence,lease_until,created_at,updated_at,admission_bound_at,trigger`

func scanProcurementOrder(row interface{ Scan(...any) error }) (*service.AccountProcurementOrder, error) {
	var out service.AccountProcurementOrder
	var snapshot, progress []byte
	var id, requestID, cipher, supplierID, budget, owner, trigger string
	var blocking, stopped bool
	var unblocked, submitted, leased, bound sql.NullTime
	var attempts int
	var fence int64
	var next, created, updated time.Time
	err := row.Scan(&id, &requestID, &snapshot, &cipher, &progress, &supplierID, &budget, &blocking, &unblocked, &submitted, &attempts, &next, &stopped, &owner, &fence, &leased, &created, &updated, &bound, &trigger)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, service.ErrProcurementNotFound
	}
	if err != nil {
		return nil, err
	}
	if err = json.Unmarshal(snapshot, &out); err != nil {
		return nil, err
	}
	if err = json.Unmarshal(progress, &out); err != nil {
		return nil, err
	}
	out.ID, out.RequestID, out.ChannelSnapshotCipher, out.SupplierOrderID, out.BudgetState = id, requestID, cipher, supplierID, budget
	out.DemandBlocking, out.PollStopped, out.LeaseOwner, out.LeaseFence = blocking, stopped, owner, fence
	out.Attempts, out.NextPollAt, out.CreatedAt, out.UpdatedAt = attempts, next, created, updated
	out.Trigger = trigger
	out.AdmissionBindingState, out.AdmissionBoundAt = "pending", nil
	if bound.Valid {
		out.AdmissionBindingState, out.AdmissionBoundAt = "bound", &bound.Time
	}
	if unblocked.Valid {
		out.UnblockedAt = &unblocked.Time
	}
	if submitted.Valid {
		out.SubmissionStartedAt = &submitted.Time
	}
	if leased.Valid {
		out.LeaseUntil = &leased.Time
	}
	return &out, nil
}

func procurementProgress(order *service.AccountProcurementOrder) ([]byte, error) {
	return json.Marshal(map[string]any{
		"supplier_status": order.SupplierStatus, "entitlement_status": order.EntitlementStatus, "billing_status": order.BillingStatus, "billing_state": order.BillingState,
		"download_status": order.DownloadStatus, "admission_status": order.AdmissionStatus, "delivery_version": order.DeliveryVersion,
		"applied_version": order.AppliedVersion, "delivery_mismatch_polls": order.DeliveryMismatchPolls, "identity": order.Identity, "lease_expires_at": order.LeaseExpiresAt,
		"account_id": order.AccountID, "result_ready": order.ResultReady, "error_code": order.ErrorCode,
	})
}

func (r *accountProcurementRepository) Orders(ctx context.Context, query service.ProcurementOrderQuery) ([]service.AccountProcurementOrder, error) {
	limit := min(max(query.Limit, 1), 200)
	var before any
	if !query.Before.IsZero() {
		before = query.Before
	}
	var beforeID any
	if query.BeforeID != "" {
		beforeID = query.BeforeID
	}
	rows, err := r.db.QueryContext(ctx, `SELECT `+procurementOrderColumns+` FROM account_procurement_orders WHERE ($1::timestamptz IS NULL OR created_at<$1 OR (created_at=$1 AND $5::uuid IS NOT NULL AND id<$5)) AND ($2::bigint=0 OR rule_id=$2) AND ($3::bigint=0 OR channel_id=$3) ORDER BY created_at DESC,id DESC LIMIT $4`, before, query.RuleID, query.ChannelID, limit, beforeID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	items := make([]service.AccountProcurementOrder, 0)
	for rows.Next() {
		item, err := scanProcurementOrder(rows)
		if err != nil {
			return nil, err
		}
		items = append(items, *item)
	}
	return items, rows.Err()
}

func (r *accountProcurementRepository) Order(ctx context.Context, id string) (*service.AccountProcurementOrder, error) {
	return scanProcurementOrder(r.db.QueryRowContext(ctx, `SELECT `+procurementOrderColumns+` FROM account_procurement_orders WHERE id=$1`, id))
}
func (r *accountProcurementRepository) OrderByRequest(ctx context.Context, id string) (*service.AccountProcurementOrder, error) {
	return scanProcurementOrder(r.db.QueryRowContext(ctx, `SELECT `+procurementOrderColumns+` FROM account_procurement_orders WHERE request_id=$1`, id))
}

func (r *accountProcurementRepository) RuleState(ctx context.Context, id int64, observedAt time.Time) (*service.ProcurementRuleState, error) {
	state := &service.ProcurementRuleState{}
	err := r.db.QueryRowContext(ctx, `SELECT COUNT(*) FROM account_procurement_orders WHERE rule_id=$1 AND (demand_blocking OR admitted_at>$2)`, id, observedAt).Scan(&state.InFlight)
	if err != nil {
		return nil, err
	}
	state.LastOrder, err = scanProcurementOrder(r.db.QueryRowContext(ctx, `SELECT `+procurementOrderColumns+` FROM account_procurement_orders WHERE rule_id=$1 ORDER BY created_at DESC,id DESC LIMIT 1`, id))
	if errors.Is(err, service.ErrProcurementNotFound) {
		err = nil
	}
	if err != nil {
		return nil, err
	}
	var since sql.NullTime
	if err = r.db.QueryRowContext(ctx, `SELECT capacity_high_since FROM account_procurement_rule_observations WHERE rule_id=$1`, id).Scan(&since); err != nil && !errors.Is(err, sql.ErrNoRows) {
		return nil, err
	}
	if since.Valid {
		value := since.Time
		state.CapacityHighSince = &value
	}
	return state, nil
}

// ObserveCapacity records the first moment a rule saw sustained capacity
// pressure. The clock lives outside the rule row so a forecast pass never
// bumps the rule revision or races a concurrent edit.
func (r *accountProcurementRepository) ObserveCapacity(ctx context.Context, ruleID int64, since *time.Time) error {
	if ruleID <= 0 {
		return service.ErrProcurementNotFound
	}
	_, err := r.db.ExecContext(ctx, `INSERT INTO account_procurement_rule_observations(rule_id,capacity_high_since) VALUES($1,$2) ON CONFLICT(rule_id) DO UPDATE SET capacity_high_since=EXCLUDED.capacity_high_since,updated_at=NOW()`, ruleID, since)
	return err
}

func (r *accountProcurementRepository) RecordRoutingDecision(ctx context.Context, decision service.ProcurementRoutingDecision) error {
	detail, err := json.Marshal(decision)
	if err != nil {
		return err
	}
	_, err = r.db.ExecContext(ctx, `INSERT INTO account_procurement_routing_events(id,rule_id,detail) VALUES($1,$2,$3)`, decision.ID, decision.RuleID, detail)
	return err
}

func (r *accountProcurementRepository) ReserveOrder(ctx context.Context, order *service.AccountProcurementOrder, catalog *service.SupplierCatalog, maxBlocking int) error {
	tx, err := r.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	var purchasing, automation bool
	if err = tx.QueryRowContext(ctx, `SELECT purchasing_enabled,automation_enabled FROM account_procurement_config WHERE singleton FOR SHARE`).Scan(&purchasing, &automation); err != nil {
		return err
	}
	if !purchasing || (order.RuleID > 0 && !automation) {
		return service.ErrProcurementDisabled
	}
	var limit, reserved, spent decimal.Decimal
	if err = tx.QueryRowContext(ctx, `SELECT budget_limit,reserved,spent FROM account_procurement_wallets WHERE wallet_key=$1 FOR UPDATE`, order.WalletKey).Scan(&limit, &reserved, &spent); err != nil {
		return err
	}
	// Check idempotency after the wallet lock so duplicate HTTP callers converge.
	existing, err := scanProcurementOrder(tx.QueryRowContext(ctx, `SELECT `+procurementOrderColumns+` FROM account_procurement_orders WHERE request_id=$1`, order.RequestID))
	if err == nil {
		if existing.RequestFingerprint != order.RequestFingerprint {
			return service.ErrProcurementConflict
		}
		*order = *existing
		return tx.Commit()
	}
	if !errors.Is(err, service.ErrProcurementNotFound) {
		return err
	}
	if order.RuleID > 0 {
		var revision int64
		var enabled bool
		if err = tx.QueryRowContext(ctx, `SELECT revision,enabled FROM account_procurement_rules WHERE id=$1 FOR UPDATE`, order.RuleID).Scan(&revision, &enabled); err != nil {
			return err
		}
		if !enabled || revision != order.RuleRevision {
			return service.ErrProcurementConflict
		}
		var count int
		if err = tx.QueryRowContext(ctx, `SELECT COUNT(*) FROM account_procurement_orders WHERE rule_id=$1 AND (demand_blocking OR admitted_at>$2)`, order.RuleID, order.HealthObservedAt).Scan(&count); err != nil {
			return err
		}
		if count >= maxBlocking {
			return service.ErrProcurementConflict
		}
	}
	var channelRevision int64
	var enabled bool
	var wallet string
	if err = tx.QueryRowContext(ctx, `SELECT revision,enabled,wallet_key FROM account_suppliers WHERE id=$1 FOR SHARE`, order.ChannelID).Scan(&channelRevision, &enabled, &wallet); err != nil {
		return err
	}
	if !enabled || wallet != order.WalletKey || channelRevision != order.ChannelRevision {
		return service.ErrProcurementConflict
	}
	if order.ReplacementFor != "" {
		var state string
		var ruleID sql.NullInt64
		if err = tx.QueryRowContext(ctx, `SELECT budget_state,rule_id FROM account_procurement_orders WHERE id=$1 FOR UPDATE`, order.ReplacementFor).Scan(&state, &ruleID); err != nil {
			return err
		}
		if state != "released" || !ruleID.Valid || ruleID.Int64 != order.RuleID {
			return service.ErrProcurementConflict
		}
		var replaced bool
		if err = tx.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM account_procurement_orders WHERE replacement_for=$1)`, order.ReplacementFor).Scan(&replaced); err != nil {
			return err
		}
		if replaced {
			return service.ErrProcurementConflict
		}
	}
	if !limit.IsPositive() || reserved.Add(spent).Add(order.Price).GreaterThan(limit) {
		return service.ErrProcurementBudget
	}
	var chargedSince decimal.Decimal
	if err = tx.QueryRowContext(ctx, `SELECT COALESCE(SUM(amount),0) FROM account_procurement_orders WHERE wallet_key=$1 AND budget_state='spent' AND spent_at >= $2`, order.WalletKey, catalog.FetchedAt).Scan(&chargedSince); err != nil {
		return err
	}
	if reserved.Add(chargedSince).Add(order.Price).GreaterThan(catalog.Available) {
		return service.ErrProcurementBudget
	}
	if order.RuleID > 0 {
		var fresh bool
		if err = tx.QueryRowContext(ctx, `SELECT clock_timestamp() < $1 AND clock_timestamp() < $2::timestamptz + INTERVAL '1 minute'`, order.HealthValidUntil, order.HealthObservedAt).Scan(&fresh); err != nil {
			return err
		}
		if !fresh {
			return service.ErrProcurementConflict
		}
	}
	_, err = tx.ExecContext(ctx, `UPDATE account_procurement_wallets SET reserved=reserved+$2,available=$3,observed_at=$4 WHERE wallet_key=$1`, order.WalletKey, order.Price.String(), catalog.Available.String(), catalog.FetchedAt)
	if err != nil {
		return err
	}
	raw, err := json.Marshal(order)
	if err != nil {
		return err
	}
	var ruleID, replacement any
	if order.RuleID > 0 {
		ruleID = order.RuleID
	}
	if order.ReplacementFor != "" {
		replacement = order.ReplacementFor
	}
	err = tx.QueryRowContext(ctx, `INSERT INTO account_procurement_orders(id,request_id,rule_id,rule_revision,replacement_for,channel_id,wallet_key,amount,snapshot,connection_cipher,trigger) VALUES($1,$2,$3,$4,$5,$6,$7,$8,$9,$10,$11) RETURNING created_at,updated_at,next_poll_at`, order.ID, order.RequestID, ruleID, order.RuleRevision, replacement, order.ChannelID, order.WalletKey, order.Price.String(), raw, order.ChannelSnapshotCipher, order.Trigger).Scan(&order.CreatedAt, &order.UpdatedAt, &order.NextPollAt)
	if err != nil {
		var conflict *pq.Error
		if errors.As(err, &conflict) && conflict.Code == "23505" {
			return service.ErrProcurementConflict
		}
		return err
	}
	_, err = tx.ExecContext(ctx, `INSERT INTO account_procurement_events(order_id,kind) VALUES($1,'reserved')`, order.ID)
	if err != nil {
		return err
	}
	return tx.Commit()
}

func (r *accountProcurementRepository) ClaimOrder(ctx context.Context, owner string, ttl time.Duration) (*service.AccountProcurementOrder, error) {
	tx, err := r.db.BeginTx(ctx, nil)
	if err != nil {
		return nil, err
	}
	defer tx.Rollback()
	var enabled bool
	if err = tx.QueryRowContext(ctx, `SELECT purchasing_enabled FROM account_procurement_config WHERE singleton FOR SHARE`).Scan(&enabled); err != nil {
		return nil, err
	}
	// Serialize only channel admission, never the subsequent network operation.
	var channelID int64
	err = tx.QueryRowContext(ctx, `SELECT s.id FROM account_suppliers s WHERE EXISTS (SELECT 1 FROM account_procurement_orders o WHERE o.channel_id=s.id AND NOT o.poll_stopped AND o.next_poll_at<=NOW() AND (o.lease_until IS NULL OR o.lease_until<=NOW()) AND ($1 OR o.admission_bound_at IS NULL OR o.submission_started_at IS NOT NULL)) AND (SELECT COUNT(*) FROM account_procurement_orders a WHERE a.channel_id=s.id AND a.lease_until>NOW()) < s.max_concurrency ORDER BY (SELECT MIN(x.next_poll_at) FROM account_procurement_orders x WHERE x.channel_id=s.id AND NOT x.poll_stopped),s.id FOR UPDATE OF s SKIP LOCKED LIMIT 1`, enabled).Scan(&channelID)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	// Recheck occupancy after obtaining the channel lock (READ COMMITTED).
	var room bool
	if err = tx.QueryRowContext(ctx, `SELECT (SELECT COUNT(*) FROM account_procurement_orders WHERE channel_id=$1 AND lease_until>NOW()) < max_concurrency FROM account_suppliers WHERE id=$1`, channelID).Scan(&room); err != nil {
		return nil, err
	}
	if !room {
		return nil, nil
	}
	order, err := scanProcurementOrder(tx.QueryRowContext(ctx, `SELECT `+procurementOrderColumns+` FROM account_procurement_orders WHERE channel_id=$1 AND NOT poll_stopped AND next_poll_at<=NOW() AND (lease_until IS NULL OR lease_until<=NOW()) AND ($2 OR admission_bound_at IS NULL OR submission_started_at IS NOT NULL) ORDER BY next_poll_at,id FOR UPDATE SKIP LOCKED LIMIT 1`, channelID, enabled))
	if errors.Is(err, service.ErrProcurementNotFound) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	// Claiming a binding task is not evidence that a paid request has started.
	err = tx.QueryRowContext(ctx, `UPDATE account_procurement_orders SET lease_owner=$2,lease_fence=lease_fence+1,lease_until=NOW()+($3::bigint*INTERVAL '1 second'),updated_at=NOW() WHERE id=$1 RETURNING lease_fence,lease_until`, order.ID, owner, int64(ttl/time.Second)).Scan(&order.LeaseFence, &order.LeaseUntil)
	if err != nil {
		return nil, err
	}
	order.LeaseOwner = owner
	if err = tx.Commit(); err != nil {
		return nil, err
	}
	return order, nil
}

func (r *accountProcurementRepository) MarkAdmissionBound(ctx context.Context, order *service.AccountProcurementOrder) error {
	tx, err := r.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	var bound sql.NullTime
	var valid bool
	err = tx.QueryRowContext(ctx, `SELECT admission_bound_at,lease_owner=$2 AND lease_fence=$3 AND lease_until>clock_timestamp() FROM account_procurement_orders WHERE id=$1 FOR UPDATE`, order.ID, order.LeaseOwner, order.LeaseFence).Scan(&bound, &valid)
	if err != nil {
		return err
	}
	if !valid {
		return service.ErrProcurementLease
	}
	if !bound.Valid {
		err = tx.QueryRowContext(ctx, `UPDATE account_procurement_orders SET admission_bound_at=clock_timestamp(),updated_at=clock_timestamp() WHERE id=$1 RETURNING admission_bound_at`, order.ID).Scan(&bound.Time)
		if err != nil {
			return err
		}
		if _, err = tx.ExecContext(ctx, `INSERT INTO account_procurement_events(order_id,kind) VALUES($1,'admission_bound')`, order.ID); err != nil {
			return err
		}
	}
	if err = tx.Commit(); err != nil {
		return err
	}
	order.AdmissionBindingState, order.AdmissionBoundAt = "bound", &bound.Time
	return nil
}

func (r *accountProcurementRepository) BeginSupplierAttempt(ctx context.Context, order *service.AccountProcurementOrder) error {
	tx, err := r.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	var enabled bool
	if err = tx.QueryRowContext(ctx, `SELECT purchasing_enabled FROM account_procurement_config WHERE singleton FOR SHARE`).Scan(&enabled); err != nil {
		return err
	}
	var submitted, bound sql.NullTime
	var valid bool
	err = tx.QueryRowContext(ctx, `SELECT submission_started_at,admission_bound_at,lease_owner=$2 AND lease_fence=$3 AND lease_until>clock_timestamp() FROM account_procurement_orders WHERE id=$1 FOR UPDATE`, order.ID, order.LeaseOwner, order.LeaseFence).Scan(&submitted, &bound, &valid)
	if err != nil {
		return err
	}
	if !valid {
		return service.ErrProcurementLease
	}
	if !bound.Valid {
		return service.ErrProcurementConflict
	}
	if !enabled && !submitted.Valid {
		return service.ErrProcurementDisabled
	}
	var started time.Time
	var attempts int
	err = tx.QueryRowContext(ctx, `UPDATE account_procurement_orders SET submission_started_at=COALESCE(submission_started_at,clock_timestamp()),attempts=attempts+1,updated_at=clock_timestamp() WHERE id=$1 RETURNING submission_started_at,attempts`, order.ID).Scan(&started, &attempts)
	if err != nil {
		return err
	}
	if err = tx.Commit(); err != nil {
		return err
	}
	order.SubmissionStartedAt, order.Attempts = &started, attempts
	return nil
}

func (r *accountProcurementRepository) SaveClaim(ctx context.Context, order *service.AccountProcurementOrder) error {
	progress, err := procurementProgress(order)
	if err != nil {
		return err
	}
	tx, err := r.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	var wallet string
	if err = tx.QueryRowContext(ctx, `SELECT wallet_key FROM account_procurement_wallets WHERE wallet_key=$1 FOR UPDATE`, order.WalletKey).Scan(&wallet); err != nil {
		return err
	}
	var previous, remote string
	var valid, blocking bool
	var oldProgress []byte
	err = tx.QueryRowContext(ctx, `SELECT budget_state,supplier_order_id,(lease_owner=$2 AND lease_fence=$3 AND lease_until>NOW()),demand_blocking,progress FROM account_procurement_orders WHERE id=$1 FOR UPDATE`, order.ID, order.LeaseOwner, order.LeaseFence).Scan(&previous, &remote, &valid, &blocking, &oldProgress)
	if err != nil {
		return err
	}
	if !valid {
		return service.ErrProcurementLease
	}
	if remote != "" && remote != order.SupplierOrderID {
		return service.ErrProcurementConflict
	}
	if previous != order.BudgetState {
		if (previous != "reserved" && !(previous == "spent" && order.BudgetState == "released")) || (order.BudgetState != "spent" && order.BudgetState != "released") {
			return service.ErrProcurementConflict
		}
		spent := decimal.Zero
		release := order.Price
		if order.BudgetState == "spent" {
			spent = order.Price
		}
		if previous == "spent" {
			release = decimal.Zero
			spent = order.Price.Neg()
		}
		_, err = tx.ExecContext(ctx, `UPDATE account_procurement_wallets SET reserved=reserved-$2,spent=spent+$3 WHERE wallet_key=$1`, wallet, release.String(), spent.String())
		if err != nil {
			return err
		}
	}
	// Manual unblock racing this worker is monotonic and never undone.
	_, err = tx.ExecContext(ctx, `UPDATE account_procurement_orders SET progress=$2,supplier_order_id=$3,budget_state=$4,demand_blocking=demand_blocking AND $5,next_poll_at=$6,poll_stopped=$7,lease_owner='',lease_until=NULL,spent_at=CASE WHEN budget_state='reserved' AND $4='spent' THEN NOW() ELSE spent_at END,admitted_at=CASE WHEN $8 THEN COALESCE(admitted_at,NOW()) ELSE admitted_at END,updated_at=NOW() WHERE id=$1`, order.ID, progress, order.SupplierOrderID, order.BudgetState, order.DemandBlocking, order.NextPollAt, order.PollStopped, order.AdmissionStatus == "admitted")
	if err != nil {
		return err
	}
	var oldFields map[string]json.RawMessage
	if err = json.Unmarshal(oldProgress, &oldFields); err != nil {
		return err
	}
	canonicalOld, err := json.Marshal(oldFields)
	if err != nil {
		return err
	}
	if string(canonicalOld) != string(progress) || previous != order.BudgetState || blocking != order.DemandBlocking {
		detail, _ := json.Marshal(map[string]any{"supplier_status": order.SupplierStatus, "billing_status": order.BillingStatus, "admission_status": order.AdmissionStatus, "error_code": order.ErrorCode, "budget_state": order.BudgetState})
		_, err = tx.ExecContext(ctx, `INSERT INTO account_procurement_events(order_id,kind,detail) VALUES($1,'reconciled',$2)`, order.ID, detail)
		if err != nil {
			return err
		}
	}
	return tx.Commit()
}

func (r *accountProcurementRepository) Unblock(ctx context.Context, id string) error {
	tx, err := r.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	var changed string
	err = tx.QueryRowContext(ctx, `UPDATE account_procurement_orders SET demand_blocking=FALSE,unblocked_at=COALESCE(unblocked_at,NOW()),updated_at=NOW() WHERE id=$1 AND submission_started_at IS NOT NULL AND budget_state<>'released' AND COALESCE(progress->>'admission_status','')<>'admitted' RETURNING id`, id).Scan(&changed)
	if errors.Is(err, sql.ErrNoRows) {
		return service.ErrProcurementConflict
	}
	if err != nil {
		return err
	}
	_, err = tx.ExecContext(ctx, `INSERT INTO account_procurement_events(order_id,kind) VALUES($1,'demand_unblocked_budget_retained')`, id)
	if err != nil {
		return err
	}
	return tx.Commit()
}

func (r *accountProcurementRepository) Budgets(ctx context.Context) ([]service.AccountProcurementBudget, error) {
	rows, err := r.db.QueryContext(ctx, `SELECT wallet_key,budget_limit,reserved,spent,available,observed_at FROM account_procurement_wallets ORDER BY wallet_key`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	items := make([]service.AccountProcurementBudget, 0)
	for rows.Next() {
		var item service.AccountProcurementBudget
		var available decimal.NullDecimal
		var observed sql.NullTime
		if err = rows.Scan(&item.WalletKey, &item.Limit, &item.Reserved, &item.Spent, &available, &observed); err != nil {
			return nil, err
		}
		if available.Valid {
			item.Available = &available.Decimal
		}
		if observed.Valid {
			item.ObservedAt = &observed.Time
		}
		items = append(items, item)
	}
	return items, rows.Err()
}
