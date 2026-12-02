package repository

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/pkg/atrest"
	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/google/uuid"
	"github.com/lib/pq"
)

func (r *accountOperationsRepository) BindAdmission(ctx context.Context, orderID string, v service.AdmissionSnapshot) error {
	if orderID == "" || service.ValidateAccountAdmissionSnapshot(v) != nil {
		return service.ErrAccountOperationsInvalid
	}
	raw, err := json.Marshal(v)
	if err != nil {
		return err
	}
	_, err = r.db.ExecContext(ctx, `INSERT INTO account_operations_admission_snapshots(id,order_id,snapshot) VALUES($1,$2,$3) ON CONFLICT DO NOTHING`, v.ID, orderID, string(raw))
	if err != nil {
		return err
	}
	var same bool
	err = r.db.QueryRowContext(ctx, `SELECT id=$2 AND snapshot=$3::jsonb FROM account_operations_admission_snapshots WHERE order_id=$1`, orderID, v.ID, string(raw)).Scan(&same)
	if errors.Is(err, sql.ErrNoRows) || err == nil && !same {
		return service.ErrAccountOperationsConflict
	}
	return err
}

func operationsDigest(value []byte) string {
	sum := sha256.Sum256(value)
	return hex.EncodeToString(sum[:])
}

func (r *accountOperationsRepository) AdmitDelivery(ctx context.Context, d service.DeliveryAdmission) (service.DeliveryAdmissionResult, error) {
	out := service.DeliveryAdmissionResult{State: "review"}
	if !d.IdentityVerified || !d.OrderVerified || d.Version < 1 || d.Identity == "" || d.OrderID == "" || d.SupplierOrderID == "" {
		out.Reason = "unverified_identity_or_order"
		return out, service.ErrAdmissionReview
	}
	if !atrest.Enabled() {
		out.Reason = "credential_encryption_required"
		return out, service.ErrAdmissionReview
	}
	credentialJSON, err := json.Marshal(d.Credentials)
	if err != nil {
		return out, service.ErrAdmissionReview
	}
	identity := operationsDigest([]byte(d.Identity))
	digest := operationsDigest(credentialJSON)
	tx, _, err := r.begin(ctx)
	if err != nil {
		return out, err
	}
	defer tx.Rollback()
	var snapshotRaw []byte
	if err = tx.QueryRowContext(ctx, `SELECT snapshot FROM account_operations_admission_snapshots WHERE id=$1 AND order_id=$2`, d.SnapshotID, d.OrderID).Scan(&snapshotRaw); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			out.Reason = "admission_snapshot_order_mismatch"
			return out, service.ErrAdmissionReview
		}
		return out, err
	}
	var snapshot service.AdmissionSnapshot
	if err = json.Unmarshal(snapshotRaw, &snapshot); err != nil {
		return out, err
	}
	if service.ValidateAccountAdmissionSnapshot(snapshot) != nil {
		return out, service.ErrAdmissionReview
	}
	var existingOrder, existingSupplierOrder, existingSnapshot, oldDigest, state string
	var version int64
	var accountID sql.NullInt64
	err = tx.QueryRowContext(ctx, `SELECT order_id,supplier_order_id,snapshot_id,version,credential_digest,account_id,state FROM account_operations_deliveries WHERE supplier_id=$1 AND identity_hash=$2 FOR UPDATE`, d.SupplierID, identity).Scan(&existingOrder, &existingSupplierOrder, &existingSnapshot, &version, &oldDigest, &accountID, &state)
	found := err == nil
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return out, err
	}
	if found && (existingOrder != d.OrderID || existingSupplierOrder != d.SupplierOrderID || existingSnapshot != d.SnapshotID) {
		out.Reason = "delivery_identity_order_conflict"
		return out, service.ErrAdmissionReview
	}
	if found && accountID.Valid {
		out.AccountID = accountID.Int64
		var pending bool
		if err = tx.QueryRowContext(ctx, `SELECT extra ? 'account_operations_admission' FROM accounts WHERE id=$1 AND deleted_at IS NULL`, out.AccountID).Scan(&pending); err != nil {
			return out, err
		}
		if d.Version < version || d.Version == version && digest == oldDigest {
			out.State = "admitted"
			if pending {
				out.State = "pending_admission"
				out.Reason = "awaiting_verified_admission"
			}
			return out, tx.Commit()
		}
		if d.Version == version {
			out.Reason = "delivery_version_conflict"
			return out, service.ErrAdmissionReview
		}
		var plain []byte
		var cipher string
		if err = tx.QueryRowContext(ctx, `SELECT credentials,COALESCE(credentials_cipher,'') FROM accounts WHERE id=$1 AND deleted_at IS NULL AND type='oauth' FOR UPDATE`, out.AccountID).Scan(&plain, &cipher); err != nil {
			return out, err
		}
		current, err := decodeCredentialsStored(plain, cipher)
		if err != nil {
			return out, errors.New("stored credentials unavailable")
		}
		for _, key := range []string{"account_id", "chatgpt_account_id", "chatgpt_user_id", "email"} {
			oldValue, oldOK := current[key]
			newValue, newOK := d.Credentials[key]
			if oldOK && newOK && oldValue != newValue {
				out.Reason = "credential_identity_changed"
				return out, service.ErrAdmissionReview
			}
		}
		for key, value := range d.Credentials {
			current[key] = value
		}
		_, sealed, cipherValue, err := credentialsStorageParams(current)
		if err != nil {
			return out, errors.New("credential encryption unavailable")
		}
		// Only credentials change. The real lease, proxy, groups, pause owners,
		// concurrency, priority and operator-set credential metadata survive.
		if _, err = tx.ExecContext(ctx, `UPDATE accounts SET credentials=$2,credentials_cipher=$3,updated_at=clock_timestamp() WHERE id=$1`, out.AccountID, sealed, cipherValue); err != nil {
			return out, err
		}
		out.State = "updated"
		if pending {
			out.State = "pending_admission"
			out.Reason = "awaiting_verified_admission"
		}
		if _, err = tx.ExecContext(ctx, `UPDATE account_operations_health SET last_success_at=NULL,last_failure_at=NULL,verified_at=NULL,verified_started_at=NULL,counter_epoch_started_at=NULL WHERE account_id=$1`, out.AccountID); err != nil {
			return out, err
		}
		if _, err = tx.ExecContext(ctx, `DELETE FROM account_operations_counters WHERE account_id=$1`, out.AccountID); err != nil {
			return out, err
		}
	} else {
		now := time.Now().UTC()
		if d.LeaseUntil == nil || !d.LeaseUntil.After(now) {
			out.Reason = "real_lease_unknown_or_expired"
			if _, err = tx.ExecContext(ctx, `INSERT INTO account_operations_deliveries(order_id,supplier_id,identity_hash,supplier_order_id,snapshot_id,version,credential_digest,state,reason) VALUES($1,$2,$3,$4,$5,$6,$7,'review',$8) ON CONFLICT(order_id,supplier_id,identity_hash) DO UPDATE SET reason=EXCLUDED.reason,updated_at=clock_timestamp()`, d.OrderID, d.SupplierID, identity, d.SupplierOrderID, d.SnapshotID, d.Version, digest, out.Reason); err != nil {
				return out, err
			}
			if err = operationsEvent(ctx, tx, nil, nil, "delivery_review", out.Reason); err != nil {
				return out, err
			}
			return out, tx.Commit()
		}
		var count int
		if err = tx.QueryRowContext(ctx, `SELECT count(*) FROM groups WHERE id=ANY($1) AND platform=$2 AND status='active' AND deleted_at IS NULL`, pq.Array(snapshot.GroupIDs), snapshot.Platform).Scan(&count); err != nil {
			return out, err
		}
		if len(snapshot.GroupIDs) == 0 || count != len(snapshot.GroupIDs) {
			out.Reason = "admission_groups_unavailable"
			return out, service.ErrAdmissionReview
		}
		_, sealed, cipher, err := credentialsStorageParams(d.Credentials)
		if err != nil {
			return out, errors.New("credential encryption unavailable")
		}
		extraValues := map[string]any{"codex_fingerprint_seed": uuid.NewString(), "openai_oauth_responses_websockets_v2_mode": snapshot.WSMode, "openai_oauth_responses_websockets_v2_enabled": snapshot.WSMode != "off"}
		needsEgress := snapshot.ProxyMode != "direct"
		if snapshot.RequireVerification || needsEgress {
			phase := "awaiting_verification"
			if needsEgress {
				phase = "awaiting_egress"
			}
			key, _ := json.Marshal([]string{d.OrderID, d.SupplierID, identity})
			extraValues[service.AccountOperationsAdmissionKey] = map[string]any{"token": uuid.NewString(), "created_at": now.Format(time.RFC3339Nano), "model": snapshot.AdmissionModel, "phase": phase, "operation_key": "operations-order:" + operationsDigest(key)}
		}
		extra, err := json.Marshal(extraValues)
		if err != nil {
			return out, err
		}
		name := "Supplier OAuth " + identity[:12]
		if err = tx.QueryRowContext(ctx, `INSERT INTO accounts(name,platform,type,credentials,credentials_cipher,extra,proxy_id,concurrency,priority,load_factor,status,schedulable,expires_at,auto_pause_on_expired) VALUES($1,$2,'oauth',$3,$4,$5,NULL,$6,$7,$8,'active',true,$9,true) RETURNING id`, name, snapshot.Platform, sealed, cipher, string(extra), snapshot.Concurrency, snapshot.Priority, snapshot.LoadFactor, d.LeaseUntil).Scan(&out.AccountID); err != nil {
			return out, err
		}
		for _, group := range snapshot.GroupIDs {
			if _, err = tx.ExecContext(ctx, `INSERT INTO account_groups(account_id,group_id,priority) VALUES($1,$2,$3)`, out.AccountID, group, snapshot.Priority); err != nil {
				return out, err
			}
		}
		out.State = "admitted"
		if snapshot.RequireVerification || needsEgress {
			out.State = "pending_admission"
			out.Reason = "awaiting_verified_admission"
			if needsEgress {
				out.Reason = "admission_egress_pending"
			}
		}
	}
	if _, err = tx.ExecContext(ctx, `INSERT INTO account_operations_deliveries(order_id,supplier_id,identity_hash,supplier_order_id,snapshot_id,version,credential_digest,account_id,state,reason) VALUES($1,$2,$3,$4,$5,$6,$7,$8,$9,$10) ON CONFLICT(order_id,supplier_id,identity_hash) DO UPDATE SET version=EXCLUDED.version,credential_digest=EXCLUDED.credential_digest,account_id=EXCLUDED.account_id,state=EXCLUDED.state,reason=EXCLUDED.reason,updated_at=clock_timestamp()`, d.OrderID, d.SupplierID, identity, d.SupplierOrderID, d.SnapshotID, d.Version, digest, out.AccountID, out.State, out.Reason); err != nil {
		return out, err
	}
	if err = enqueueSchedulerOutbox(ctx, tx, service.SchedulerOutboxEventAccountChanged, &out.AccountID, nil, buildSchedulerGroupPayload(snapshot.GroupIDs)); err != nil {
		return out, err
	}
	if err = operationsEvent(ctx, tx, &out.AccountID, nil, "delivery_"+out.State, out.Reason); err != nil {
		return out, err
	}
	if err = tx.Commit(); err != nil {
		return out, err
	}
	r.publish(ctx, []int64{out.AccountID})
	return out, nil
}
