package repository

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"net/netip"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/pkg/nativeipv6"
	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/google/uuid"
	"github.com/lib/pq"
)

func (r *accountOperationsRepository) DeliveryEgress(ctx context.Context, d service.DeliveryAdmission) (service.AccountDeliveryEgress, error) {
	var b service.AccountDeliveryEgress
	var extra, snapshot []byte
	err := r.db.QueryRowContext(ctx, `SELECT a.id,a.extra,s.snapshot FROM account_operations_deliveries d JOIN accounts a ON a.id=d.account_id JOIN account_operations_admission_snapshots s ON s.id=d.snapshot_id AND s.order_id=d.order_id WHERE d.order_id=$1 AND d.supplier_id=$2 AND d.identity_hash=$3 AND d.supplier_order_id=$4 AND d.snapshot_id=$5 AND a.deleted_at IS NULL`, d.OrderID, d.SupplierID, operationsDigest([]byte(d.Identity)), d.SupplierOrderID, d.SnapshotID).Scan(&b.AccountID, &extra, &snapshot)
	if err != nil {
		return b, err
	}
	if err = json.Unmarshal(snapshot, &b.Snapshot); err != nil {
		return b, err
	}
	var values map[string]any
	if err = json.Unmarshal(extra, &values); err != nil {
		return b, err
	}
	marker, _ := values[service.AccountOperationsAdmissionKey].(map[string]any)
	b.Token, _ = marker["token"].(string)
	b.OperationKey, _ = marker["operation_key"].(string)
	b.Pending = marker["phase"] == "awaiting_egress"
	if b.Pending && (b.Token == "" || b.OperationKey == "") {
		return b, service.ErrAccountOperationsInvalid
	}
	return b, nil
}

func (r *accountOperationsRepository) CompleteDeliveryEgress(ctx context.Context, b service.AccountDeliveryEgress, proxyID *int64) (service.DeliveryAdmissionResult, error) {
	out := service.DeliveryAdmissionResult{AccountID: b.AccountID, State: "pending_admission", Reason: "admission_egress_pending"}
	if b.AccountID <= 0 || !b.Pending || proxyID == nil || *proxyID <= 0 {
		return out, service.ErrAccountOperationsInvalid
	}
	tx, c, err := r.begin(ctx)
	if err != nil {
		return out, err
	}
	defer tx.Rollback()
	if err = lockOperationsTransitionAccounts(ctx, tx, c, b.AccountID); err != nil {
		return out, err
	}
	var raw []byte
	var currentProxy sql.NullInt64
	if err = tx.QueryRowContext(ctx, `SELECT extra,proxy_id FROM accounts WHERE id=$1 AND deleted_at IS NULL`, b.AccountID).Scan(&raw, &currentProxy); err != nil {
		return out, err
	}
	var extra map[string]any
	if err = json.Unmarshal(raw, &extra); err != nil {
		return out, err
	}
	marker, _ := extra[service.AccountOperationsAdmissionKey].(map[string]any)
	if marker["phase"] != "awaiting_egress" {
		out.State, out.Reason = "admitted", ""
		if marker["token"] != nil {
			out.State, out.Reason = "pending_admission", "awaiting_verified_admission"
		}
		return out, tx.Commit()
	}
	if marker["token"] != b.Token || marker["operation_key"] != b.OperationKey {
		return out, service.ErrAccountOperationsConflict
	}
	if currentProxy.Valid && currentProxy.Int64 != *proxyID {
		out.Reason = "admission_proxy_manually_changed"
		return out, tx.Commit()
	}
	var protocol, host, status string
	if err = tx.QueryRowContext(ctx, `SELECT protocol,host,status FROM proxies WHERE id=$1 AND deleted_at IS NULL FOR SHARE NOWAIT`, *proxyID).Scan(&protocol, &host, &status); err != nil {
		var pgError *pq.Error
		if errors.As(err, &pgError) && pgError.Code == "55P03" {
			return out, service.ErrAccountOperationsConflict
		}
		return out, err
	}
	if status != service.StatusActive {
		return out, service.ErrAccountOperationsInvalid
	}
	if b.Snapshot.ProxyMode == "fixed" {
		if b.Snapshot.ProxyID == nil || *b.Snapshot.ProxyID != *proxyID {
			return out, service.ErrAccountOperationsConflict
		}
	} else if b.Snapshot.ProxyMode == "auto_ipv6" {
		prefix, e := netip.ParsePrefix(b.Snapshot.IPv6Prefix)
		address, aerr := netip.ParseAddr(host)
		if protocol != nativeipv6.Scheme || e != nil || aerr != nil || !prefix.Contains(address) {
			return out, service.ErrAccountOperationsInvalid
		}
	} else {
		return out, service.ErrAccountOperationsInvalid
	}
	if b.Snapshot.RequireVerification {
		marker["phase"] = "awaiting_verification"
		marker["created_at"] = time.Now().UTC().Format(time.RFC3339Nano)
		marker["token"] = uuid.NewString()
		extra[service.AccountOperationsAdmissionKey] = marker
		out.Reason = "awaiting_verified_admission"
	} else {
		delete(extra, service.AccountOperationsAdmissionKey)
		out.State, out.Reason = "admitted", ""
	}
	raw, err = json.Marshal(extra)
	if err != nil {
		return out, err
	}
	if _, err = tx.ExecContext(ctx, `UPDATE accounts SET proxy_id=$2,extra=$3,updated_at=clock_timestamp() WHERE id=$1`, b.AccountID, *proxyID, string(raw)); err != nil {
		return out, err
	}
	if _, err = tx.ExecContext(ctx, `UPDATE account_operations_deliveries SET state=$2,reason=$3,updated_at=clock_timestamp() WHERE account_id=$1`, b.AccountID, out.State, out.Reason); err != nil {
		return out, err
	}
	if err = enqueueSchedulerOutbox(ctx, tx, service.SchedulerOutboxEventAccountChanged, &b.AccountID, nil, nil); err != nil {
		return out, err
	}
	if err = operationsEvent(ctx, tx, &b.AccountID, nil, "delivery_egress_bound", out.State); err != nil {
		return out, err
	}
	if err = tx.Commit(); err != nil {
		return out, err
	}
	r.publish(ctx, []int64{b.AccountID})
	return out, nil
}
