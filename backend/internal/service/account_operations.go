package service

import (
	"context"
	"encoding/json"
	"math"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/google/uuid"
)

// AccountOperationsService has no procurement or notification dependency.
// Start on each gateway/worker process; SQL serializes shared transitions.
type AccountOperationsService struct {
	repo                AccountOperationsRepository
	settings            SettingRepository
	groups              GroupRepository
	proxies             ProxyRepository
	admission           *AccountOperationsAdmissionWorker
	outcomes            chan AccountOperationsOutcome
	degraded            atomic.Bool
	degradedPersisting  atomic.Bool
	enabled             atomic.Bool
	evidenceEpoch       atomic.Int64
	mu                  sync.Mutex
	ctx                 context.Context
	cancel              context.CancelFunc
	wg                  sync.WaitGroup
	gatewayStarted      bool
	maintenanceStarted  bool
	maintenanceInterval time.Duration
}

func NewAccountOperationsService(repo AccountOperationsRepository, settings SettingRepository, groups GroupRepository, proxies ProxyRepository) *AccountOperationsService {
	return &AccountOperationsService{repo: repo, settings: settings, groups: groups, proxies: proxies, outcomes: make(chan AccountOperationsOutcome, 1024), maintenanceInterval: 5 * time.Second}
}

func (s *AccountOperationsService) GetConfig(ctx context.Context) (AccountOperationsConfig, error) {
	return s.repo.GetConfig(ctx)
}
func (s *AccountOperationsService) SaveConfig(ctx context.Context, c AccountOperationsConfig) (AccountOperationsConfig, error) {
	if err := ValidateAccountOperationsConfig(c); err != nil {
		return c, err
	}
	out, err := s.repo.SaveConfig(ctx, c)
	if err == nil {
		s.enabled.Store(out.ObservationEnabled || out.HealthEnabled || out.RequestFallback.Enabled)
		s.updateEvidenceEpoch(out.EvidenceEpoch)
	}
	return out, err
}
func (s *AccountOperationsService) Snapshot(ctx context.Context, groups []int64) (AccountOperationsSnapshot, error) {
	if len(groups) > 100 || validateAutomationGroups(groups, false) != nil {
		return AccountOperationsSnapshot{}, ErrAccountOperationsInvalid
	}
	v, err := s.repo.Snapshot(ctx, groups)
	if s.degraded.Load() || s.degradedPersisting.Load() {
		v.Degraded = true
		v.Known = false
	}
	return v, err
}
func (s *AccountOperationsService) Events(ctx context.Context, beforeID int64, limit int) ([]AccountOperationsEvent, error) {
	if beforeID < 0 || limit < 1 || limit > 200 {
		return nil, ErrAccountOperationsInvalid
	}
	return s.repo.Events(ctx, beforeID, limit)
}
func (s *AccountOperationsService) Recover(ctx context.Context, id int64, r AccountOperationsRecovery) error {
	if id <= 0 || !r.Confirm || r.PauseToken == "" || len(r.PauseToken) > 80 {
		return ErrAccountOperationsInvalid
	}
	return s.repo.Recover(ctx, id, r)
}
func (s *AccountOperationsService) ObserveOutcome(e AccountOperationsOutcome) {
	if s == nil || !s.enabled.Load() || e.AccountID <= 0 || e.AttemptID == "" || len(e.AttemptID) > 160 || !e.Terminal {
		return
	}
	if e.CompletedAt.IsZero() {
		e.CompletedAt = time.Now().UTC()
	}
	e.ErrorCode = AccountHealthErrorCode(e.ErrorCode)
	if e.EvidenceEpoch == nil {
		// Async completion without a start fence cannot prove it followed the
		// last lost observation. Never attach the current epoch retroactively.
		s.degraded.Store(true)
		return
	}
	select {
	case s.outcomes <- e:
	default:
		s.degraded.Store(true)
	}
}
func (s *AccountOperationsService) RecordOutcome(ctx context.Context, e AccountOperationsOutcome) error {
	if e.AccountID <= 0 || e.AttemptID == "" || len(e.AttemptID) > 160 || !e.Terminal {
		return ErrAccountOperationsInvalid
	}
	if e.CompletedAt.IsZero() {
		e.CompletedAt = time.Now().UTC()
	}
	if e.StartedAt.IsZero() {
		e.StartedAt = e.CompletedAt
	}
	return s.repo.RecordOutcome(ctx, e)
}

func (s *AccountOperationsService) ObservationEnabled() bool { return s != nil && s.enabled.Load() }

type accountOperationsEvidenceEpochKey struct{}

// BeginObservation captures a generation before any upstream execution. The
// request context also carries it through native SmartWS completion callbacks.
func (s *AccountOperationsService) BeginObservation(ctx context.Context) (context.Context, int64) {
	epoch := s.evidenceEpoch.Load()
	return context.WithValue(ctx, accountOperationsEvidenceEpochKey{}, epoch), epoch
}

func accountOperationsEvidenceEpochFrom(ctx context.Context) *int64 {
	epoch, ok := ctx.Value(accountOperationsEvidenceEpochKey{}).(int64)
	if !ok {
		return nil
	}
	return &epoch
}

func (s *AccountOperationsService) updateEvidenceEpoch(epoch int64) {
	for old := s.evidenceEpoch.Load(); epoch > old; old = s.evidenceEpoch.Load() {
		if s.evidenceEpoch.CompareAndSwap(old, epoch) {
			return
		}
	}
}

func (s *AccountOperationsService) refreshConfig(ctx context.Context) {
	c, err := s.repo.GetConfig(ctx)
	if err != nil {
		s.degraded.Store(true)
		return
	}
	s.enabled.Store(c.ObservationEnabled || c.HealthEnabled || c.RequestFallback.Enabled)
	s.updateEvidenceEpoch(c.EvidenceEpoch)
}

func (s *AccountOperationsService) persistDegraded(ctx context.Context) error {
	s.degradedPersisting.Store(true)
	defer s.degradedPersisting.Store(false)
	if !s.degraded.Swap(false) {
		return nil
	}
	if err := s.repo.MarkDegraded(ctx); err != nil {
		s.degraded.Store(true)
		return err
	}
	c, err := s.repo.GetConfig(ctx)
	if err != nil {
		s.degraded.Store(true)
		return err
	}
	s.updateEvidenceEpoch(c.EvidenceEpoch)
	// An overflow concurrent with persistence leaves degraded=true for the
	// next pass; never erase a newer loss while acknowledging the old epoch.
	return nil
}

// Start runs the per-process observer and the shared maintenance loop.
func (s *AccountOperationsService) Start() {
	s.StartGateway()
	s.StartMaintenance()
}

// StartGateway records only outcomes observed by this process. Shared
// maintenance is hosted by whichever instance the background-jobs gate selects,
// so a blue/green standby never reconciles the fleet or advances the evidence
// generation on its own.
func (s *AccountOperationsService) StartGateway() {
	ctx, ok := s.begin(false)
	if !ok {
		return
	}
	s.wg.Add(1)
	go func() {
		defer s.wg.Done()
		s.observe(ctx)
	}()
}

// StartMaintenance hosts the fleet-wide reconcile loop. The background-jobs
// gate controls this half only; observation must run on every replica.
func (s *AccountOperationsService) StartMaintenance() {
	ctx, ok := s.begin(true)
	if !ok {
		return
	}
	s.wg.Add(1)
	go func() {
		defer s.wg.Done()
		s.maintain(ctx)
	}()
}

// begin creates the shared lifecycle context once and reports whether this half
// still needs starting.
func (s *AccountOperationsService) begin(maintenance bool) (context.Context, bool) {
	if s == nil || s.repo == nil {
		return nil, false
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.cancel == nil {
		s.ctx, s.cancel = context.WithCancel(context.Background())
	}
	started := &s.gatewayStarted
	if maintenance {
		started = &s.maintenanceStarted
	}
	if *started {
		return nil, false
	}
	*started = true
	return s.ctx, true
}

// persistLoss acknowledges pending losses. Evidence is only ever lost on the
// observer path, so the observer must persist it even when maintenance is
// hosted elsewhere.
func (s *AccountOperationsService) persistLoss() {
	if !s.degraded.Load() {
		return
	}
	q, done := context.WithTimeout(context.Background(), 3*time.Second)
	defer done()
	_ = s.persistDegraded(q)
}

func (s *AccountOperationsService) observe(ctx context.Context) {
	s.refreshConfig(ctx)
	process := func(e AccountOperationsOutcome) {
		q, done := context.WithTimeout(context.Background(), 3*time.Second)
		defer done()
		if s.degraded.Load() {
			if s.persistDegraded(q) != nil {
				return
			}
		}
		if s.RecordOutcome(q, e) != nil {
			s.degraded.Store(true)
			_ = s.persistDegraded(q)
		}
	}
	for {
		select {
		case e := <-s.outcomes:
			process(e)
		case <-ctx.Done():
			deadline := time.Now().Add(5 * time.Second)
			for {
				if time.Now().After(deadline) {
					if len(s.outcomes) > 0 {
						s.degraded.Store(true)
					}
					s.persistLoss()
					return
				}
				select {
				case e := <-s.outcomes:
					process(e)
				default:
					s.persistLoss()
					return
				}
			}
		}
	}
}

func (s *AccountOperationsService) maintain(ctx context.Context) {
	s.refreshConfig(ctx)
	interval := s.maintenanceInterval
	if interval <= 0 {
		interval = 5 * time.Second
	}
	ticker := time.NewTicker(interval)
	defer ticker.Stop()
	for {
		select {
		case <-ticker.C:
			q, done := context.WithTimeout(ctx, 4*time.Second)
			s.refreshConfig(q)
			if s.degraded.Load() {
				_ = s.persistDegraded(q)
			}
			if s.repo.Reconcile(q) != nil {
				s.degraded.Store(true)
			}
			done()
		case <-ctx.Done():
			return
		}
	}
}

func (s *AccountOperationsService) Stop() {
	if s == nil {
		return
	}
	s.admission.Stop()
	s.mu.Lock()
	cancel := s.cancel
	s.mu.Unlock()
	if cancel != nil {
		cancel()
		s.wg.Wait()
	}
}

func (s *AccountOperationsService) ResolveAdmission(ctx context.Context, o AdmissionOverrides) (AdmissionSnapshot, error) {
	c, err := loadOpsAutomation(ctx, s.settings)
	if err != nil {
		return AdmissionSnapshot{}, err
	}
	v, err := ResolveAccountAdmission(c, o, time.Now().UTC())
	if err != nil {
		return v, err
	}
	if err = s.validateAdmissionReferences(ctx, v); err != nil {
		return v, err
	}
	if err = s.freezeAdmissionEgress(ctx, &v); err != nil {
		return v, err
	}
	return v, nil
}

// ValidateAdmission has no persistence/allocation effects. Rule editing must
// use it; ResolveAdmission belongs exclusively to actual order preparation.
func (s *AccountOperationsService) ValidateAdmission(ctx context.Context, o AdmissionOverrides) error {
	c, err := loadOpsAutomation(ctx, s.settings)
	if err != nil {
		return err
	}
	v, err := ResolveAccountAdmission(c, o, time.Now().UTC())
	if err != nil {
		return err
	}
	if err = s.validateAdmissionReferences(ctx, v); err != nil {
		return err
	}
	return s.freezeAdmissionEgress(ctx, &v)
}

func (s *AccountOperationsService) validateAdmissionReferences(ctx context.Context, v AdmissionSnapshot) error {
	for _, id := range v.GroupIDs {
		if s.groups == nil {
			return ErrAccountOperationsInvalid
		}
		g, err := s.groups.GetByID(ctx, id)
		if err != nil {
			return err
		}
		if g == nil || g.Status != StatusActive || g.Platform != v.Platform {
			return ErrAccountOperationsInvalid
		}
	}
	if v.ProxyID != nil && *v.ProxyID > 0 {
		if s.proxies == nil {
			return ErrAccountOperationsInvalid
		}
		p, err := s.proxies.GetByID(ctx, *v.ProxyID)
		if err != nil {
			return err
		}
		if p == nil || p.Status != StatusActive {
			return ErrAccountOperationsInvalid
		}
	}
	return nil
}

func ResolveAccountAdmission(c OpsAutomationConfig, o AdmissionOverrides, now time.Time) (AdmissionSnapshot, error) {
	v := AdmissionSnapshot{ID: uuid.NewString(), Version: 1, CreatedAt: now, DefaultsRevision: c.Revision, Platform: o.Platform, Concurrency: 3, Priority: 50, LoadFactor: 1, GroupIDs: []int64{}, WSMode: "off"}
	v.RequireVerification = c.Admission.Enabled && slices.Contains(c.Admission.Platforms, o.Platform)
	if v.RequireVerification {
		v.AdmissionModel = c.Admission.Model
	}
	// Both supplier protocols currently deliver OpenAI OAuth credentials.
	if o.Platform != PlatformOpenAI {
		return v, ErrAccountOperationsInvalid
	}
	for _, d := range c.OAuth {
		if d.Enabled && d.Platform == o.Platform {
			v.Concurrency = d.Concurrency
			v.Priority = d.Priority
			v.LoadFactor = d.LoadFactor
			v.GroupIDs = slices.Clone(d.GroupIDs)
			v.ProxyID = d.ProxyID
			if d.WSMode != "" {
				v.WSMode = d.WSMode
			}
		}
	}
	if o.GroupIDs != nil {
		v.GroupIDs = slices.Clone(*o.GroupIDs)
	}
	if o.Concurrency != nil {
		v.Concurrency = *o.Concurrency
	}
	if o.Priority != nil {
		v.Priority = *o.Priority
	}
	if o.LoadFactor != nil {
		v.LoadFactor = *o.LoadFactor
	}
	if o.ProxyID != nil {
		id := *o.ProxyID
		v.ProxyID = &id
	}
	if o.WSMode != nil {
		v.WSMode = *o.WSMode
	}
	if v.ProxyID != nil {
		id := *v.ProxyID
		v.ProxyID = &id
	}
	if validateAutomationGroups(v.GroupIDs, true) != nil || v.Concurrency < 1 || v.Concurrency > 10000 || v.Priority < 0 || v.Priority > 10000 || v.LoadFactor < 1 || v.LoadFactor > 10000 || !slices.Contains([]string{"off", "ctx_pool", "passthrough", "http_bridge"}, v.WSMode) || v.ProxyID != nil && *v.ProxyID < AutoIPv6ProxyID {
		return v, ErrAccountOperationsInvalid
	}
	return v, nil
}

func (s *AccountOperationsService) AdmitDelivery(ctx context.Context, d DeliveryAdmission) (DeliveryAdmissionResult, error) {
	if d.SnapshotID == "" || d.OrderID == "" || len(d.OrderID) > 160 || d.SupplierID == "" || len(d.SupplierID) > 160 || d.SupplierOrderID == "" || len(d.SupplierOrderID) > 160 || d.Identity == "" || len(d.Identity) > 512 || d.Version < 1 || !d.IdentityVerified || !d.OrderVerified {
		return DeliveryAdmissionResult{State: "review", Reason: "unverified_identity_or_order"}, ErrAdmissionReview
	}
	// Supplier data is not an account configuration map. Only credential fields
	// needed by OpenAI OAuth are accepted, never URLs/proxies/models/WS settings.
	allowed := map[string]bool{"access_token": true, "refresh_token": true, "id_token": true, "expires_at": true, "email": true, "account_id": true, "chatgpt_account_id": true, "chatgpt_user_id": true, "client_id": true, "organization_id": true, "plan_type": true, "token_type": true}
	clean := map[string]any{}
	for key, value := range d.Credentials {
		if !allowed[key] {
			return DeliveryAdmissionResult{State: "review", Reason: "unsupported_credential_field"}, ErrAdmissionReview
		}
		text, ok := value.(string)
		if !ok && (key == "expires_at" || key == "account_id" || key == "chatgpt_account_id" || key == "chatgpt_user_id" || key == "client_id" || key == "organization_id") {
			switch n := value.(type) {
			case json.Number:
				if _, err := n.Int64(); err == nil {
					text = n.String()
					ok = true
				}
			case float64:
				if n >= 0 && n <= 9007199254740991 && n == math.Trunc(n) {
					text = strconv.FormatInt(int64(n), 10)
					ok = true
				}
			case int64:
				if n >= 0 {
					text = strconv.FormatInt(n, 10)
					ok = true
				}
			case int:
				if n >= 0 {
					text = strconv.Itoa(n)
					ok = true
				}
			}
		}
		if !ok || len(text) > 128<<10 || strings.ContainsAny(text, "\r\n\x00") {
			return DeliveryAdmissionResult{State: "review", Reason: "invalid_credentials"}, ErrAdmissionReview
		}
		clean[key] = text
	}
	if token, ok := clean["access_token"].(string); !ok || strings.TrimSpace(token) == "" {
		return DeliveryAdmissionResult{State: "review", Reason: "missing_access_token"}, ErrAdmissionReview
	}
	d.Credentials = clean
	out, err := s.repo.AdmitDelivery(ctx, d)
	if err != nil || out.AccountID <= 0 || out.State != "pending_admission" {
		return out, err
	}
	return s.finishDeliveryEgress(ctx, d, out)
}
