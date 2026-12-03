package service

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"log/slog"
	"strings"
	"sync"
	"time"

	"github.com/google/uuid"
)

// AccountProcurementService coordinates durable orders only. It has no access
// to account repositories or scheduling/health mutation methods.
type AccountProcurementService struct {
	repo       AccountProcurementRepository
	suppliers  *AccountSupplierService
	operations AccountProcurementOperations
	instance   string
	mu         sync.Mutex
	cancel     context.CancelFunc
	wg         sync.WaitGroup
}

func NewAccountProcurementService(repo AccountProcurementRepository, suppliers *AccountSupplierService, operations AccountProcurementOperations) *AccountProcurementService {
	return &AccountProcurementService{repo: repo, suppliers: suppliers, operations: operations, instance: uuid.NewString()}
}

func (s *AccountProcurementService) Config(ctx context.Context) (*AccountProcurementConfig, error) {
	return s.repo.Config(ctx)
}
func (s *AccountProcurementService) SaveConfig(ctx context.Context, cfg AccountProcurementConfig) (*AccountProcurementConfig, error) {
	return s.repo.SaveConfig(ctx, cfg)
}
func (s *AccountProcurementService) Rules(ctx context.Context) ([]AccountProcurementRule, error) {
	return s.repo.Rules(ctx)
}
func (s *AccountProcurementService) Budgets(ctx context.Context) ([]AccountProcurementBudget, error) {
	return s.repo.Budgets(ctx)
}
func (s *AccountProcurementService) Orders(ctx context.Context, q ProcurementOrderQuery) ([]AccountProcurementOrder, error) {
	if q.Limit <= 0 {
		q.Limit = 50
	}
	q.Limit = min(q.Limit, 200)
	return s.repo.Orders(ctx, q)
}
func (s *AccountProcurementService) Unblock(ctx context.Context, id string) error {
	if _, err := uuid.Parse(id); err != nil {
		return procurementInvalid("invalid order id")
	}
	return s.repo.Unblock(ctx, id)
}

func validateProcurementOverrides(raw json.RawMessage) error {
	if len(raw) == 0 {
		return nil
	}
	var object map[string]json.RawMessage
	if len(raw) > 16384 || json.Unmarshal(raw, &object) != nil || object == nil {
		return procurementInvalid("admission_overrides must be an object")
	}
	return nil
}

func procurementRequestFingerprint(in AccountProcurementPurchase) (string, error) {
	if !supplierAmountValid(in.MaxUnitPrice) {
		return "", procurementInvalid("invalid maximum price")
	}
	if err := validateProcurementOverrides(in.AdmissionOverrides); err != nil {
		return "", err
	}
	overrides := map[string]any{}
	if len(in.AdmissionOverrides) > 0 {
		decoder := json.NewDecoder(bytes.NewReader(in.AdmissionOverrides))
		decoder.UseNumber()
		if err := decoder.Decode(&overrides); err != nil {
			return "", procurementInvalid("invalid admission overrides")
		}
	}
	canonical, err := json.Marshal(struct {
		ChannelID          int64          `json:"channel_id"`
		Plan               string         `json:"plan"`
		QuoteVersion       int64          `json:"quote_version"`
		QuoteDigest        string         `json:"quote_digest"`
		MaxUnitPrice       string         `json:"max_unit_price"`
		AdmissionOverrides map[string]any `json:"admission_overrides"`
	}{in.ChannelID, in.Plan, in.QuoteVersion, in.QuoteDigest, in.MaxUnitPrice.String(), overrides})
	if err != nil {
		return "", err
	}
	digest := sha256.Sum256(canonical)
	return hex.EncodeToString(digest[:]), nil
}

func (s *AccountProcurementService) SaveRule(ctx context.Context, rule AccountProcurementRule) (*AccountProcurementRule, error) {
	rule.Name = strings.TrimSpace(rule.Name)
	if rule.Name == "" || len(rule.Name) > 120 || rule.GroupID <= 0 || rule.ReserveTarget < 1 || rule.ReserveTarget > 1000 || rule.ForecastHours < 1 || rule.ForecastHours > 720 || rule.MaxInFlight < 1 || rule.MaxInFlight > 100 || rule.UnblockAfterMinutes < 0 || rule.UnblockAfterMinutes > 43200 || !supplierIdentifier.MatchString(rule.Plan) || !supplierAmountValid(rule.MaxUnitPrice) || !rule.MaxUnitPrice.IsPositive() {
		return nil, procurementInvalid("invalid rule settings")
	}
	if err := validateProcurementOverrides(rule.AdmissionOverrides); err != nil {
		return nil, err
	}
	if len(rule.AdmissionOverrides) == 0 {
		rule.AdmissionOverrides = json.RawMessage(`{}`)
	}
	var overrides map[string]json.RawMessage
	_ = json.Unmarshal(rule.AdmissionOverrides, &overrides)
	if raw, explicit := overrides["group_ids"]; explicit {
		var groups []int64
		if json.Unmarshal(raw, &groups) != nil {
			return nil, procurementInvalid("invalid admission groups")
		}
		includesTarget := false
		for _, id := range groups {
			if id == rule.GroupID {
				includesTarget = true
			}
		}
		if !includesTarget {
			return nil, procurementInvalid("admission groups must include the rule target group")
		}
	} else {
		// The rule's target group is an explicit admission override. A global
		// default for another group must not create endless unsatisfied demand.
		overrides["group_ids"], _ = json.Marshal([]int64{rule.GroupID})
		rule.AdmissionOverrides, _ = json.Marshal(overrides)
	}
	channel, err := s.suppliers.Get(ctx, rule.ChannelID)
	if err != nil {
		return nil, err
	}
	// A legacy connection cannot place new orders, so an enabled rule bound to
	// one would fail on every purchase. Reject it here while the operator is
	// still looking at the rule; a disabled rule may still reference it so the
	// rule can be switched off before the channel is replaced.
	if rule.Enabled && channel.Protocol.Version != AccountSupplierStandardVersion {
		return nil, procurementInvalid("primary supplier must implement supplier-v1; legacy connections cannot place new orders")
	}
	if rule.ProcurementFailover {
		if rule.BackupChannelID == rule.ChannelID || rule.BackupChannelID <= 0 || !supplierIdentifier.MatchString(rule.BackupPlan) {
			return nil, procurementInvalid("backup supplier and plan required")
		}
		backup, err := s.suppliers.Get(ctx, rule.BackupChannelID)
		if err != nil {
			return nil, err
		}
		if rule.Enabled && backup.Protocol.Version != AccountSupplierStandardVersion {
			return nil, procurementInvalid("backup supplier must implement supplier-v1; legacy connections cannot place new orders")
		}
	}
	if s.operations == nil {
		return nil, procurementInvalid("operations admission unavailable")
	}
	if err := s.operations.ValidateProcurementAdmission(ctx, rule.AdmissionOverrides); err != nil {
		return nil, procurementInvalid("invalid operations admission settings")
	}
	if err := s.repo.SaveRule(ctx, &rule); err != nil {
		return nil, err
	}
	return &rule, nil
}

func (s *AccountProcurementService) Purchase(ctx context.Context, in AccountProcurementPurchase) (*AccountProcurementOrder, error) {
	if !in.Confirm {
		return nil, procurementInvalid("explicit purchase confirmation required")
	}
	if _, err := uuid.Parse(in.RequestID); err != nil {
		return nil, procurementInvalid("request_id must be a stable UUID")
	}
	fingerprint, err := procurementRequestFingerprint(in)
	if err != nil {
		return nil, err
	}
	if existing, err := s.repo.OrderByRequest(ctx, in.RequestID); err == nil {
		if !existing.Manual || existing.RequestFingerprint != fingerprint {
			return nil, ErrProcurementConflict
		}
		return existing, nil
	} else if !errors.Is(err, ErrProcurementNotFound) {
		return nil, err
	}
	if in.QuoteVersion <= 0 || len(in.QuoteDigest) != 64 || !supplierAmountValid(in.MaxUnitPrice) || !in.MaxUnitPrice.IsPositive() {
		return nil, procurementInvalid("review current quote digest, version and maximum price")
	}
	return s.prepare(ctx, in, nil, 0, time.Time{}, time.Time{}, "")
}

func (s *AccountProcurementService) prepare(ctx context.Context, in AccountProcurementPurchase, rule *AccountProcurementRule, maxBlocking int, observed, validUntil time.Time, replacement string) (*AccountProcurementOrder, error) {
	cfg, err := s.repo.Config(ctx)
	if err != nil {
		return nil, err
	}
	if !cfg.PurchasingEnabled || (rule != nil && !cfg.AutomationEnabled) {
		return nil, ErrProcurementDisabled
	}
	if err := validateProcurementOverrides(in.AdmissionOverrides); err != nil {
		return nil, err
	}
	if len(in.AdmissionOverrides) == 0 {
		in.AdmissionOverrides = json.RawMessage(`{}`)
	}
	if s.operations == nil {
		return nil, procurementInvalid("operations admission unavailable")
	}
	channel, err := s.suppliers.Get(ctx, in.ChannelID)
	if err != nil {
		return nil, err
	}
	if !channel.Enabled {
		return nil, procurementInvalid("supplier is disabled")
	}
	driver, err := s.suppliers.driver(*channel)
	if err != nil {
		return nil, err
	}
	catalog, err := driver.Catalog(ctx)
	if err != nil {
		return nil, err
	}
	var quote *SupplierQuote
	for i := range catalog.Items {
		q := &catalog.Items[i]
		if q.Service == "refill" && q.Plan == in.Plan {
			quote = q
			break
		}
	}
	if quote != nil && !quote.Enabled {
		return nil, &SupplierUnavailableError{ChannelID: channel.ID, ChannelRevision: channel.Revision, Plan: quote.Plan, QuoteDigest: quote.Digest}
	}
	if quote == nil || quote.Price.GreaterThan(in.MaxUnitPrice) {
		return nil, ErrProcurementConflict
	}
	if rule == nil && (quote.PriceVersion != in.QuoteVersion || quote.Digest != in.QuoteDigest) {
		return nil, ErrProcurementConflict
	}
	admission, err := s.operations.ResolveProcurementAdmission(ctx, in.AdmissionOverrides)
	if err != nil || !json.Valid(admission) {
		return nil, procurementInvalid("operations admission settings unavailable")
	}
	if rule != nil {
		// Catalog and admission resolution can outlive operations' short TTL.
		// Re-read authoritative health and in-flight demand after that work;
		// extending the earlier snapshot would fabricate fresh evidence.
		fresh, err := s.operations.ProcurementHealthSnapshot(ctx, rule.GroupID)
		if err != nil || fresh == nil {
			return nil, ErrProcurementConflict
		}
		state, err := s.repo.RuleState(ctx, rule.ID, fresh.ObservedAt)
		if err != nil {
			return nil, err
		}
		forecast := forecastProcurement(*rule, fresh, state, time.Now())
		if !forecast.Known || forecast.Deficit <= 0 {
			return nil, ErrProcurementConflict
		}
		observed, validUntil = fresh.ObservedAt, fresh.ValidUntil
		maxBlocking = min(rule.MaxInFlight, rule.ReserveTarget-forecast.FutureReserve)
	}
	body, err := json.Marshal(struct {
		Plan         string `json:"plan"`
		Format       string `json:"format"`
		PriceVersion int64  `json:"price_version"`
	}{in.Plan, "sub2api", quote.PriceVersion})
	if err != nil {
		return nil, err
	}
	cipher, err := s.suppliers.connectionSnapshot(*channel)
	if err != nil {
		return nil, procurementInvalid("order snapshot encryption failed")
	}
	id := uuid.NewString()
	fingerprint, err := procurementRequestFingerprint(in)
	if err != nil {
		return nil, err
	}
	order := &AccountProcurementOrder{ID: id, RequestID: in.RequestID, Manual: rule == nil, ChannelID: channel.ID, ChannelRevision: channel.Revision, ChannelName: channel.Name, TemplateVersion: channel.Protocol.Version, WalletKey: channel.WalletKey, Plan: quote.Plan, Price: quote.Price, QuoteVersion: quote.PriceVersion, QuoteDigest: quote.Digest, Terms: quote.Terms, IdempotencyKey: "sub2-beta-" + id, SubmissionBody: string(body), AdmissionSnapshot: admission, HealthObservedAt: observed, ChannelSnapshotCipher: cipher, BudgetState: "reserved", DemandBlocking: true, SupplierStatus: "prepared", DownloadStatus: "pending", AdmissionStatus: "pending", ReplacementFor: replacement}
	order.RequestFingerprint, order.RoutingDecisionID = fingerprint, in.routingDecisionID
	order.AdmissionBindingState = "pending"
	if rule != nil {
		order.RuleID, order.RuleRevision = rule.ID, rule.Revision
		order.HealthValidUntil = validUntil
	}
	if err = s.repo.ReserveOrder(ctx, order, catalog, maxBlocking); err != nil {
		return nil, err
	}
	return order, nil
}

func forecastProcurement(rule AccountProcurementRule, snapshot *ProcurementHealthSnapshot, state *ProcurementRuleState, now time.Time) AccountProcurementForecast {
	out := AccountProcurementForecast{RuleID: rule.ID}
	if snapshot == nil || !snapshot.Complete || snapshot.Version == "" || snapshot.ObservedAt.IsZero() || snapshot.ObservedAt.After(now.Add(5*time.Second)) || now.Sub(snapshot.ObservedAt) > time.Minute || !snapshot.ValidUntil.After(now) {
		out.Reason = "health_snapshot_unknown_or_stale"
		return out
	}
	out.Known, out.Snapshot = true, snapshot.Version
	deadline := now.Add(time.Duration(rule.ForecastHours) * time.Hour)
	seen := map[int64]bool{}
	for _, account := range snapshot.Accounts {
		if account.AccountID <= 0 || seen[account.AccountID] {
			continue
		}
		seen[account.AccountID] = true
		if account.HealthyOAuth && account.LeaseExpiresAt == nil {
			out.Known, out.Reason = false, "real_lease_unknown"
			return out
		}
		if account.HealthyOAuth && account.Capacity > 0 && account.LeaseExpiresAt != nil && !account.LeaseExpiresAt.Before(deadline) {
			// ReserveTarget is an account count. Busy slots do not change health.
			out.FutureReserve++
		}
	}
	if state != nil {
		out.InFlight = state.InFlight
	}
	out.Deficit = min(max(rule.ReserveTarget-out.FutureReserve-out.InFlight, 0), max(rule.MaxInFlight-out.InFlight, 0))
	return out
}

func (s *AccountProcurementService) Forecast(ctx context.Context, rule AccountProcurementRule) (*AccountProcurementForecast, error) {
	if s.operations == nil {
		return &AccountProcurementForecast{RuleID: rule.ID, Reason: "operations_unavailable"}, nil
	}
	snapshot, err := s.operations.ProcurementHealthSnapshot(ctx, rule.GroupID)
	if err != nil {
		return &AccountProcurementForecast{RuleID: rule.ID, Reason: "health_snapshot_unavailable"}, nil
	}
	if snapshot == nil {
		return &AccountProcurementForecast{RuleID: rule.ID, Reason: "health_snapshot_unavailable"}, nil
	}
	state, err := s.repo.RuleState(ctx, rule.ID, snapshot.ObservedAt)
	if err != nil {
		return nil, err
	}
	out := forecastProcurement(rule, snapshot, state, time.Now())
	return &out, nil
}

func (s *AccountProcurementService) evaluate(ctx context.Context) error {
	cfg, err := s.repo.Config(ctx)
	if err != nil {
		return err
	}
	if !cfg.PurchasingEnabled || !cfg.AutomationEnabled || s.operations == nil {
		return nil
	}
	rules, err := s.repo.Rules(ctx)
	if err != nil {
		return err
	}
	for _, rule := range rules {
		if !rule.Enabled {
			continue
		}
		snapshot, err := s.operations.ProcurementHealthSnapshot(ctx, rule.GroupID)
		if err != nil || snapshot == nil {
			continue
		}
		state, err := s.repo.RuleState(ctx, rule.ID, snapshot.ObservedAt)
		if err != nil {
			return err
		}
		forecast := forecastProcurement(rule, snapshot, state, time.Now())
		if !forecast.Known || forecast.Deficit <= 0 {
			continue
		}
		channel, plan, replacement := rule.ChannelID, rule.Plan, ""
		if last := state.LastOrder; rule.ProcurementFailover && last != nil && !last.Manual && last.ChannelID == rule.ChannelID && last.BudgetState == "released" && (last.SupplierStatus == "failed" || last.SupplierStatus == "unavailable") {
			channel, plan, replacement = rule.BackupChannelID, rule.BackupPlan, last.ID
		}
		_, err = s.prepare(ctx, AccountProcurementPurchase{RequestID: uuid.NewString(), ChannelID: channel, Plan: plan, MaxUnitPrice: rule.MaxUnitPrice, AdmissionOverrides: rule.AdmissionOverrides}, &rule, min(rule.MaxInFlight, rule.ReserveTarget-forecast.FutureReserve), snapshot.ObservedAt, snapshot.ValidUntil, replacement)
		var unavailable *SupplierUnavailableError
		if rule.ProcurementFailover && channel == rule.ChannelID && replacement == "" && errors.As(err, &unavailable) {
			decision := ProcurementRoutingDecision{ID: uuid.NewString(), RuleID: rule.ID, RuleRevision: rule.Revision, PrimaryChannelID: channel, PrimaryChannelRevision: unavailable.ChannelRevision, BackupChannelID: rule.BackupChannelID, Plan: plan, QuoteDigest: unavailable.QuoteDigest, Reason: "catalog_explicitly_disabled"}
			if err = s.repo.RecordRoutingDecision(ctx, decision); err != nil {
				return err
			}
			_, err = s.prepare(ctx, AccountProcurementPurchase{RequestID: uuid.NewString(), ChannelID: rule.BackupChannelID, Plan: rule.BackupPlan, MaxUnitPrice: rule.MaxUnitPrice, AdmissionOverrides: rule.AdmissionOverrides, routingDecisionID: decision.ID}, &rule, min(rule.MaxInFlight, rule.ReserveTarget-forecast.FutureReserve), snapshot.ObservedAt, snapshot.ValidUntil, "")
		}
		if err != nil && !errors.Is(err, ErrProcurementConflict) && !errors.Is(err, ErrProcurementBudget) && !errors.Is(err, ErrProcurementDisabled) {
			// No raw upstream error, credential, or delivery body enters logs.
			slog.Warn("account procurement rule evaluation deferred", "rule_id", rule.ID)
		}
	}
	return nil
}

// EvaluateOnce performs a forecast pass using the same default-off gates as the
// background loop. It creates local reservations, never inline paid requests.
func (s *AccountProcurementService) EvaluateOnce(ctx context.Context) error { return s.evaluate(ctx) }

// RunOnce is useful to command/test a bounded reconciliation pass. Polling is
// intentionally independent of both purchasing and automation enablement.
func (s *AccountProcurementService) RunOnce(ctx context.Context) error {
	order, err := s.repo.ClaimOrder(ctx, s.instance, 90*time.Second)
	if err != nil {
		return err
	}
	if order != nil {
		work, cancel := context.WithTimeout(ctx, 65*time.Second)
		s.advance(work, order)
		cancel()
		// Persist even when the network context was cancelled. A fencing failure
		// leaves the original order recoverable with its original key and body.
		save, stop := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
		err = s.repo.SaveClaim(save, order)
		stop()
		if err != nil {
			return err
		}
	}
	return nil
}

func (s *AccountProcurementService) Start() {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.cancel != nil {
		return
	}
	ctx, cancel := context.WithCancel(context.Background())
	s.cancel = cancel
	// Four bounded workers across all channels. SQL enforces per-channel limits
	// across blue/green processes; 90s leases outlive the 65s work deadline.
	for i := 0; i < 4; i++ {
		s.wg.Add(1)
		go func() {
			defer s.wg.Done()
			ticker := time.NewTicker(time.Second)
			defer ticker.Stop()
			for {
				select {
				case <-ctx.Done():
					return
				case <-ticker.C:
					if err := s.RunOnce(ctx); err != nil && ctx.Err() == nil {
						slog.Warn("account procurement reconciliation deferred")
					}
				}
			}
		}()
	}
	s.wg.Add(1)
	go func() {
		defer s.wg.Done()
		ticker := time.NewTicker(20 * time.Second)
		defer ticker.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-ticker.C:
				work, stop := context.WithTimeout(ctx, 55*time.Second)
				if err := s.evaluate(work); err != nil && ctx.Err() == nil {
					slog.Warn("account procurement forecast deferred")
				}
				stop()
			}
		}
	}()
}

func (s *AccountProcurementService) Stop() {
	s.mu.Lock()
	cancel := s.cancel
	s.mu.Unlock()
	if cancel == nil {
		return
	}
	cancel()
	s.wg.Wait()
	s.mu.Lock()
	s.cancel = nil
	s.mu.Unlock()
}
