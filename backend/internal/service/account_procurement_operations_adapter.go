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
	loads      *ConcurrencyService
}

func NewProcurementOperationsAdapter(operations *AccountOperationsService, loads *ConcurrencyService) AccountProcurementOperations {
	return &ProcurementOperationsAdapter{operations: operations, loads: loads}
}

func (a *ProcurementOperationsAdapter) ProcurementHealthSnapshot(ctx context.Context, groupID int64) (*ProcurementHealthSnapshot, error) {
	if a == nil || a.operations == nil || groupID <= 0 {
		return nil, ErrAccountOperationsInvalid
	}
	snapshot, err := a.operations.Snapshot(ctx, []int64{groupID})
	if err != nil {
		return nil, err
	}
	result := procurementSnapshotFromOperations(snapshot)
	a.fillLoads(ctx, result)
	return result, nil
}

// fillLoads attaches in-flight concurrency so the forecast can compare group
// usage against capacity. A missing reading stays zero: a cache blip must not
// stop purchasing, and under-reporting usage only delays a purchase by one
// evaluation instead of buying early.
func (a *ProcurementOperationsAdapter) fillLoads(ctx context.Context, out *ProcurementHealthSnapshot) {
	if a == nil || a.loads == nil || out == nil || len(out.Accounts) == 0 {
		return
	}
	accounts := make([]AccountWithConcurrency, 0, len(out.Accounts))
	for _, item := range out.Accounts {
		if item.Capacity > 0 {
			accounts = append(accounts, AccountWithConcurrency{ID: item.AccountID, MaxConcurrency: item.Capacity})
		}
	}
	if len(accounts) == 0 {
		return
	}
	loads, err := a.loads.GetAccountsLoadBatch(ctx, accounts)
	if err != nil {
		return
	}
	for i := range out.Accounts {
		if load := loads[out.Accounts[i].AccountID]; load != nil {
			out.Accounts[i].InUse = load.CurrentConcurrency
		}
	}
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
		if account.QuotaHeadroomPercent != nil {
			pct := *account.QuotaHeadroomPercent
			capacity.QuotaHeadroomPercent = &pct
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
	// Every supplier-v1 connection delivers OpenAI OAuth credentials, and the
	// admin purchase form carries no platform field. Treat an omitted platform
	// as openai instead of failing the admission snapshot: resolving with an
	// empty platform always rejects, which surfaced as "operations admission
	// settings unavailable" on every manual purchase.
	if overrides.Platform == "" {
		overrides.Platform = PlatformOpenAI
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
