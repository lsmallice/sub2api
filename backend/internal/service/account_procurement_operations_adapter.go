package service

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"strconv"
)

// This adapter is the only procurement dependency on account operations.
// It translates the shared health snapshot; it never reconstructs health or
// updates scheduling state from a supplier/order status.
type ProcurementOperationsAdapter struct {
	operations *AccountOperationsService
}

func NewProcurementOperationsAdapter(operations *AccountOperationsService) AccountProcurementOperations {
	return &ProcurementOperationsAdapter{operations: operations}
}

func (a *ProcurementOperationsAdapter) ProcurementHealthSnapshot(ctx context.Context, groupID int64) (*ProcurementHealthSnapshot, error) {
	if a == nil || a.operations == nil || groupID <= 0 {
		return nil, ErrAccountOperationsInvalid
	}
	snapshot, err := a.operations.Snapshot(ctx, []int64{groupID})
	if err != nil {
		return nil, err
	}
	return procurementSnapshotFromOperations(snapshot), nil
}

func procurementSnapshotFromOperations(snapshot AccountOperationsSnapshot) *ProcurementHealthSnapshot {
	result := &ProcurementHealthSnapshot{
		Version: strconv.FormatInt(snapshot.Revision, 10), ObservedAt: snapshot.ObservedAt,
		ValidUntil: snapshot.FreshUntil, Complete: snapshot.Known && !snapshot.Degraded,
		Accounts: make([]ProcurementAccountCapacity, 0, len(snapshot.Accounts)),
	}
	for _, account := range snapshot.Accounts {
		if account.Health == "unknown" {
			result.Complete = false
		}
		capacity := ProcurementAccountCapacity{AccountID: account.AccountID, HealthyOAuth: account.Health == "healthy", Capacity: account.Concurrency}
		if account.LeaseKnown {
			capacity.LeaseExpiresAt = account.LeaseUntil
		}
		result.Accounts = append(result.Accounts, capacity)
	}
	return result
}

func parseProcurementAdmissionOverrides(raw json.RawMessage) (AdmissionOverrides, error) {
	var overrides AdmissionOverrides
	if len(raw) == 0 || len(raw) > 16<<10 {
		return overrides, ErrAccountOperationsInvalid
	}
	decoder := json.NewDecoder(bytes.NewReader(raw))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(&overrides); err != nil {
		return overrides, ErrAccountOperationsInvalid
	}
	if err := decoder.Decode(new(any)); err != io.EOF {
		return overrides, ErrAccountOperationsInvalid
	}
	return overrides, nil
}

func (a *ProcurementOperationsAdapter) ValidateProcurementAdmission(ctx context.Context, raw json.RawMessage) error {
	if a == nil || a.operations == nil {
		return ErrAccountOperationsInvalid
	}
	overrides, err := parseProcurementAdmissionOverrides(raw)
	if err != nil {
		return err
	}
	return a.operations.ValidateAdmission(ctx, overrides)
}

func (a *ProcurementOperationsAdapter) ResolveProcurementAdmission(ctx context.Context, raw json.RawMessage) (json.RawMessage, error) {
	if a == nil || a.operations == nil {
		return nil, ErrAccountOperationsInvalid
	}
	overrides, err := parseProcurementAdmissionOverrides(raw)
	if err != nil {
		return nil, err
	}
	snapshot, err := a.operations.ResolveAdmission(ctx, overrides)
	if err != nil {
		return nil, err
	}
	return json.Marshal(snapshot)
}

func (a *ProcurementOperationsAdapter) BindProcurementAdmission(ctx context.Context, orderID string, raw json.RawMessage) error {
	if a == nil || a.operations == nil || len(raw) == 0 || len(raw) > 16<<10 {
		return ErrAccountOperationsInvalid
	}
	var snapshot AdmissionSnapshot
	decoder := json.NewDecoder(bytes.NewReader(raw))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(&snapshot); err != nil {
		return ErrAccountOperationsInvalid
	}
	if err := decoder.Decode(new(any)); err != io.EOF {
		return ErrAccountOperationsInvalid
	}
	return a.operations.BindAdmission(ctx, orderID, snapshot)
}

func (a *ProcurementOperationsAdapter) AdmitProcurementDelivery(ctx context.Context, delivery ProcurementAdmission) (*ProcurementAdmissionResult, error) {
	if a == nil || a.operations == nil {
		return nil, ErrAccountOperationsInvalid
	}
	var snapshot AdmissionSnapshot
	if len(delivery.Snapshot) == 0 || len(delivery.Snapshot) > 16<<10 || json.Unmarshal(delivery.Snapshot, &snapshot) != nil || snapshot.ID == "" || snapshot.Version != 1 || delivery.ChannelID <= 0 || delivery.SupplierOrderID == "" || delivery.Identity == "" {
		return nil, ErrAccountOperationsInvalid
	}
	// The engine verifies the remote task against the persisted order before
	// invoking this internal interface. Operations reloads the stored snapshot
	// by ID; the embedded copy cannot overwrite groups/proxy/defaults on import.
	out, err := a.operations.AdmitDelivery(ctx, DeliveryAdmission{
		SnapshotID: snapshot.ID, OrderID: delivery.OrderID, SupplierID: strconv.FormatInt(delivery.ChannelID, 10),
		SupplierOrderID: delivery.SupplierOrderID, Identity: delivery.Identity, Version: delivery.DeliveryVersion,
		Credentials: delivery.Credentials, LeaseUntil: delivery.LeaseExpiresAt, IdentityVerified: true, OrderVerified: true,
	})
	if errors.Is(err, ErrAdmissionReview) || out.State == "review" {
		return &ProcurementAdmissionResult{AccountID: out.AccountID, State: "manual_review", Reason: out.Reason}, nil
	}
	if err != nil {
		return nil, err
	}
	switch out.State {
	case "pending_admission":
		return &ProcurementAdmissionResult{AccountID: out.AccountID, State: out.State, Reason: out.Reason}, nil
	case "admitted", "updated", "duplicate":
		return &ProcurementAdmissionResult{AccountID: out.AccountID, State: "admitted"}, nil
	default:
		return nil, ErrAccountOperationsInvalid
	}
}
