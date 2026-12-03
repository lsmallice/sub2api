package service

import (
	"context"
	"encoding/json"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
)

func TestAccountOperationsThresholdAndIgnoredSuccess(t *testing.T) {
	now := time.Now().UTC()
	rule := AccountHealthRule{Mode: "consecutive", Threshold: 2, WindowSeconds: 60, ErrorClasses: []string{"account_auth"}}
	v := AccountHealthCounter{}
	e := AccountOperationsOutcome{Terminal: true, ErrorClass: "account_auth", CompletedAt: now}
	v, trigger := AdvanceAccountHealthCounter(v, rule, e)
	require.False(t, trigger)
	e.ErrorClass = "request_content"
	v, trigger = AdvanceAccountHealthCounter(v, rule, e)
	require.False(t, trigger)
	require.Equal(t, 1, v.Consecutive)
	e.Success = true
	e.Terminal = false
	v, _ = AdvanceAccountHealthCounter(v, rule, e)
	require.Equal(t, 1, v.Consecutive)
	e.Success = false
	e.Terminal = true
	e.ErrorClass = "account_auth"
	v, trigger = AdvanceAccountHealthCounter(v, rule, e)
	require.True(t, trigger)
	require.Equal(t, 2, v.Consecutive)
	e.Success = true
	v, _ = AdvanceAccountHealthCounter(v, rule, e)
	require.Zero(t, v.Consecutive)
	rule.Mode = "window"
	e.Success = false
	e.CompletedAt = now.Add(61 * time.Second)
	v, trigger = AdvanceAccountHealthCounter(v, rule, e)
	require.False(t, trigger)
	require.Len(t, v.Failures, 1)
	e.CompletedAt = now.Add(62 * time.Second)
	_, trigger = AdvanceAccountHealthCounter(v, rule, e)
	require.True(t, trigger)
}

func TestAccountOperationsDefaultOffAndClassification(t *testing.T) {
	c := DefaultAccountOperationsConfig()
	require.NoError(t, ValidateAccountOperationsConfig(c))
	require.False(t, c.HealthEnabled)
	require.False(t, c.ObservationEnabled)
	require.False(t, c.RequestFallback.Enabled)
	s := NewAccountOperationsService(nil, nil, nil, nil)
	s.ObserveOutcome(AccountOperationsOutcome{AccountID: 1, AttemptID: "attempt", Terminal: true, Success: true})
	require.Empty(t, s.outcomes)
	for _, status := range []int{400, 404, 413, 422, 499} {
		require.False(t, IsAccountHealthError(AccountHealthErrorClass(status, false, false, false)))
	}
	require.Equal(t, "local_capacity", AccountHealthErrorClass(503, false, true, false))
	require.Equal(t, "request_content", AccountHealthErrorClass(401, false, false, true))
}

type operationsEpochRepository struct {
	AccountOperationsRepository
	config     AccountOperationsConfig
	onLoss     func()
	seen       []AccountOperationsOutcome
	seenMu     sync.Mutex
	reconciled atomic.Int64
}

func (r *operationsEpochRepository) seenSnapshot() []AccountOperationsOutcome {
	r.seenMu.Lock()
	defer r.seenMu.Unlock()
	return append([]AccountOperationsOutcome(nil), r.seen...)
}

func (r *operationsEpochRepository) GetConfig(context.Context) (AccountOperationsConfig, error) {
	return r.config, nil
}
func (r *operationsEpochRepository) Reconcile(context.Context) error {
	r.reconciled.Add(1)
	return nil
}
func (r *operationsEpochRepository) MarkDegraded(context.Context) error {
	r.config.EvidenceEpoch++
	if r.onLoss != nil {
		r.onLoss()
	}
	return nil
}
func (r *operationsEpochRepository) RecordOutcome(_ context.Context, e AccountOperationsOutcome) error {
	r.seenMu.Lock()
	r.seen = append(r.seen, e)
	r.seenMu.Unlock()
	return nil
}

func TestAccountOperationsQueueRetainsLossEpochAndConcurrentOverflow(t *testing.T) {
	r := &operationsEpochRepository{config: DefaultAccountOperationsConfig()}
	r.config.ObservationEnabled = true
	s := NewAccountOperationsService(r, nil, nil, nil)
	s.refreshConfig(context.Background())
	_, firstEpoch := s.BeginObservation(context.Background())
	e := AccountOperationsOutcome{AccountID: 1, AttemptID: "before", Terminal: true, Success: true, EvidenceEpoch: &firstEpoch}
	s.ObserveOutcome(e)
	s.degraded.Store(true)
	r.onLoss = func() { s.degraded.Store(true) }
	require.NoError(t, s.persistDegraded(context.Background()))
	require.True(t, s.degraded.Load(), "a second overflow must remain pending")
	e.AttemptID = "after"
	_, nextEpoch := s.BeginObservation(context.Background())
	e.EvidenceEpoch = &nextEpoch
	s.ObserveOutcome(e)
	before, after := <-s.outcomes, <-s.outcomes
	require.EqualValues(t, 0, *before.EvidenceEpoch)
	require.EqualValues(t, 1, *after.EvidenceEpoch)
	r.onLoss = nil
	require.NoError(t, s.persistDegraded(context.Background()))
	require.False(t, s.degraded.Load())
	require.EqualValues(t, 2, s.evidenceEpoch.Load())
}

func TestAccountOperationsCompletionRetainsStartEpoch(t *testing.T) {
	r := &operationsEpochRepository{config: DefaultAccountOperationsConfig()}
	r.config.ObservationEnabled = true
	s := NewAccountOperationsService(r, nil, nil, nil)
	s.refreshConfig(context.Background())
	ctx, epoch := s.BeginObservation(context.Background())
	c, _ := gin.CreateTestContext(httptest.NewRecorder())
	c.Request = httptest.NewRequest("POST", "/test", nil)
	tester := &AccountTestService{accountOperations: s}
	finish := tester.beginAccountOperationsProbe(c, &Account{ID: 1, Platform: PlatformOpenAI}, "text")
	observeAccountOperationsProbeEvent(c, TestEvent{Type: "test_complete", Success: true})
	c.Set(localQualityTerminalKey, true)
	s.degraded.Store(true)
	require.NoError(t, s.persistDegraded(context.Background()))
	s.ObserveOutcome(AccountOperationsOutcome{AccountID: 1, AttemptID: "http", Terminal: true, Success: true, EvidenceEpoch: &epoch})
	s.ObserveNativeSmartWSOutcome(ctx, NativeSmartWSOutcome{AccountID: 1, AttemptID: "native", Dispatched: true, Completed: true, Success: true, Status: 200})
	finish(nil)
	require.Len(t, r.seen, 1)
	require.True(t, r.seen[0].VerifiedProbe)
	require.True(t, r.seen[0].Success)
	require.EqualValues(t, 0, *r.seen[0].EvidenceEpoch, "manual probe keeps its start generation")
	for range 2 {
		e := <-s.outcomes
		require.EqualValues(t, 0, *e.EvidenceEpoch, "HTTP and native completion cannot reattach the current generation")
	}
	s.ObserveOutcome(AccountOperationsOutcome{AccountID: 1, AttemptID: "missing-start", Terminal: true, Success: true})
	require.Empty(t, s.outcomes)
	require.True(t, s.degraded.Load(), "missing start evidence fails closed")
}

func TestAccountOperationsFallbackScopesAndManualAccount(t *testing.T) {
	a := &Account{Status: StatusActive, Schedulable: true, Extra: map[string]any{}}
	g1, g2 := int64(1), int64(2)
	require.True(t, AccountOperationsFallbackEligible(a, &g2, "unrelated", "messages"))
	var marker map[string]any
	require.NoError(t, json.Unmarshal([]byte(`{"scopes":[{"group_id":1,"models":["gpt-test"],"protocols":["responses"]}]}`), &marker))
	a.Extra[AccountOperationsFallbackKey] = marker
	require.True(t, AccountOperationsFallbackEligible(a, &g1, "gpt-test", "responses"))
	require.False(t, AccountOperationsFallbackEligible(a, &g2, "gpt-test", "responses"))
	require.False(t, AccountOperationsFallbackEligible(a, &g1, "other", "responses"))
	require.False(t, AccountOperationsFallbackEligible(a, &g1, "gpt-test", "chat_completions"))
	require.False(t, AccountOperationsRequestEligible(context.Background(), a, "gpt-test"))
	ctx := WithAccountOperationsProtocol(WithLocalQualityGroup(context.Background(), &g1), "responses")
	require.True(t, AccountOperationsRequestEligible(ctx, a, "gpt-test"))
	a.Extra[AccountOperationsPauseKey] = map[string]any{"token": "owned"}
	require.False(t, a.IsSchedulable())
	delete(a.Extra, AccountOperationsPauseKey)
	a.Schedulable = false
	require.False(t, a.IsSchedulable())
}

func TestAccountOperationsImmutableAdmissionDefaults(t *testing.T) {
	c := DefaultOpsAutomationConfig()
	c.Revision = "before"
	c.OAuth[0] = OAuthDefaults{Platform: PlatformOpenAI, Enabled: true, Concurrency: 3, Priority: 50, LoadFactor: 1, GroupIDs: []int64{1}, WSMode: "off"}
	c.Admission = OAuthAdmissionConfig{Enabled: true, Platforms: []string{PlatformOpenAI}, Model: "gpt-test"}
	concurrency := 9
	groups := []int64{2}
	proxy := int64(7)
	v, err := ResolveAccountAdmission(c, AdmissionOverrides{Platform: PlatformOpenAI, Concurrency: &concurrency, GroupIDs: &groups, ProxyID: &proxy}, time.Now())
	require.NoError(t, err)
	groups[0] = 100
	proxy = 100
	c.OAuth[0].Concurrency = 999
	require.Equal(t, 9, v.Concurrency)
	require.Equal(t, []int64{2}, v.GroupIDs)
	require.EqualValues(t, 7, *v.ProxyID)
	require.Equal(t, "before", v.DefaultsRevision)
	require.True(t, v.RequireVerification)
}

type operationsAdmissionCapture struct {
	AccountOperationsRepository
	delivery DeliveryAdmission
}

type operationsAdmissionGroups struct{ GroupRepository }

func (*operationsAdmissionGroups) GetByID(_ context.Context, id int64) (*Group, error) {
	return &Group{ID: id, Platform: PlatformOpenAI, Status: StatusActive}, nil
}

type operationsAdmissionProxy struct {
	ProxyRepository
	proxy *Proxy
}

func (p *operationsAdmissionProxy) GetByID(context.Context, int64) (*Proxy, error) {
	return p.proxy, nil
}

func TestAccountOperationsPrepareAdmissionHasNoPersistenceOrAllocation(t *testing.T) {
	groups := []int64{1}
	proxyID := int64(7)
	p := &operationsAdmissionProxy{proxy: &Proxy{ID: 7, Protocol: "http", Status: "disabled"}}
	s := NewAccountOperationsService(nil, nil, &operationsAdmissionGroups{}, p)
	_, err := s.ResolveAdmission(context.Background(), AdmissionOverrides{Platform: PlatformOpenAI, GroupIDs: &groups, ProxyID: &proxyID})
	require.ErrorIs(t, err, ErrAccountOperationsInvalid)
	p.proxy.Status = StatusActive
	first, err := s.ResolveAdmission(context.Background(), AdmissionOverrides{Platform: PlatformOpenAI, GroupIDs: &groups, ProxyID: &proxyID})
	require.NoError(t, err, "nil repository proves preparation did not save a snapshot")
	require.Equal(t, "fixed", first.ProxyMode)
	require.EqualValues(t, 7, *first.ProxyID)
	for i := 0; i < 20; i++ {
		_, err = s.ResolveAdmission(context.Background(), AdmissionOverrides{Platform: PlatformOpenAI, GroupIDs: &groups, ProxyID: &proxyID})
		require.NoError(t, err)
	}
	require.NoError(t, s.ValidateAdmission(context.Background(), AdmissionOverrides{Platform: PlatformOpenAI, GroupIDs: &groups, ProxyID: &proxyID}))
}

func TestAccountOperationsPendingEgressCannotRefreshDirect(t *testing.T) {
	a := &Account{Extra: map[string]any{AccountOperationsAdmissionKey: map[string]any{"phase": "awaiting_egress", "token": "owned"}}}
	require.Equal(t, "unavailable://delivery-egress", boundAccountProxyURL(a))
	_, err := loadBoundAccountProxyURL(context.Background(), nil, a)
	require.Error(t, err)
	delete(a.Extra, AccountOperationsAdmissionKey)
	require.Empty(t, boundAccountProxyURL(a))
}

func (r *operationsAdmissionCapture) AdmitDelivery(_ context.Context, d DeliveryAdmission) (DeliveryAdmissionResult, error) {
	r.delivery = d
	return DeliveryAdmissionResult{State: "admitted"}, nil
}

func TestAccountOperationsNormalizesCredentialExpiryNotLease(t *testing.T) {
	r := &operationsAdmissionCapture{}
	s := NewAccountOperationsService(r, nil, nil, nil)
	d := DeliveryAdmission{SnapshotID: "snapshot", OrderID: "order", SupplierID: "channel", SupplierOrderID: "upstream-order", Identity: "account", Version: 1, IdentityVerified: true, OrderVerified: true, Credentials: map[string]any{"access_token": "secret", "expires_at": json.Number("2000000000"), "chatgpt_user_id": float64(42), "client_id": "client"}}
	_, err := s.AdmitDelivery(context.Background(), d)
	require.NoError(t, err)
	require.Equal(t, "2000000000", r.delivery.Credentials["expires_at"])
	require.Equal(t, "42", r.delivery.Credentials["chatgpt_user_id"])
	require.Nil(t, r.delivery.LeaseUntil)
	d.Credentials["base_url"] = "http://127.0.0.1"
	_, err = s.AdmitDelivery(context.Background(), d)
	require.ErrorIs(t, err, ErrAdmissionReview)
}

func TestAccountOperationsNativeErrorClassification(t *testing.T) {
	for _, tc := range []struct {
		name    string
		outcome NativeSmartWSOutcome
		class   string
	}{
		{"invalid api key", NativeSmartWSOutcome{Completed: true, Status: 200, HandshakeStatus: 101, ErrorCode: "invalid_api_key"}, "account_auth"},
		{"invalid token", NativeSmartWSOutcome{Completed: true, Status: 200, ErrorCode: "invalid_token"}, "account_auth"},
		{"invalid key at 400", NativeSmartWSOutcome{Completed: true, Status: 400, ErrorCode: "invalid_api_key"}, "account_auth"},
		{"rate limit turn", NativeSmartWSOutcome{Completed: true, Status: 200, HandshakeStatus: 101, ErrorCode: "rate_limit_exceeded"}, "account_rate_limit"},
		{"rate limit handshake", NativeSmartWSOutcome{HandshakeStatus: 429}, "account_rate_limit"},
		{"max tokens", NativeSmartWSOutcome{Completed: true, Dispatched: true, Status: 200, TerminalEvent: "response.incomplete", ErrorCode: "max_output_tokens"}, "request_content"},
		{"incomplete unknown", NativeSmartWSOutcome{Completed: true, Dispatched: true, Status: 200, TerminalEvent: "response.incomplete"}, "request_content"},
		{"content overrides upstream status", NativeSmartWSOutcome{Completed: true, Dispatched: true, Status: 500, ErrorCode: "context_length_exceeded"}, "request_content"},
		{"cancel", NativeSmartWSOutcome{Cancelled: true, Dispatched: true, Uncertain: true}, "canceled"},
		{"uncertain dispatch", NativeSmartWSOutcome{Dispatched: true, Uncertain: true, HandshakeStatus: 101}, "account_transport"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s := NewAccountOperationsService(nil, nil, nil, nil)
			s.enabled.Store(true)
			o := tc.outcome
			o.AttemptID = "attempt"
			o.AccountID = 1
			ctx, _ := s.BeginObservation(context.Background())
			s.ObserveNativeSmartWSOutcome(ctx, o)
			select {
			case result := <-s.outcomes:
				require.Equal(t, tc.class, result.ErrorClass)
				require.Equal(t, AccountHealthErrorCode(o.ErrorCode), result.ErrorCode)
				require.False(t, result.Success)
			default:
				t.Fatal("missing terminal observation")
			}
		})
	}
}

func TestAccountOperationsNativeDiagnosticUsesAttemptIdentity(t *testing.T) {
	c, _ := gin.CreateTestContext(httptest.NewRecorder())
	a := &nativeSmartWSAttempt{outcome: NativeSmartWSOutcome{AccountID: 1, AttemptID: "native-private-attempt"}, observer: func(context.Context, NativeSmartWSOutcome) {}}
	c.Set(nativeSmartWSAttemptKey, a)
	appendOpsUpstreamError(c, OpsUpstreamErrorEvent{AccountID: 1, UpstreamStatusCode: 429})
	c.Set(nativeSmartWSAttemptKey, (*nativeSmartWSAttempt)(nil))
	appendOpsUpstreamError(c, OpsUpstreamErrorEvent{AccountID: 1, UpstreamStatusCode: 503})
	raw, _ := c.Get(OpsUpstreamErrorsKey)
	events := raw.([]*OpsUpstreamErrorEvent)
	require.Len(t, events, 2)
	require.Equal(t, "native-private-attempt", events[0].AccountOperationsAttemptID)
	require.Empty(t, events[1].AccountOperationsAttemptID)
	encoded, err := json.Marshal(events)
	require.NoError(t, err)
	require.NotContains(t, string(encoded), "native-private-attempt")
}

func TestAccountOperationsCustomMatchersAndExclusions(t *testing.T) {
	rule := AccountHealthRule{ID: "custom", Mode: "consecutive", Threshold: 2, WindowSeconds: 60, CooldownSeconds: 30, GroupIDs: []int64{1}, ErrorCodes: []string{"RESOURCE_UNAVAILABLE"}, HTTPStatuses: []int{503}}
	c := DefaultAccountOperationsConfig()
	c.Rules = []AccountHealthRule{rule}
	require.NoError(t, ValidateAccountOperationsConfig(c))
	for _, tc := range []struct {
		name string
		e    AccountOperationsOutcome
		want bool
	}{
		{"code only", AccountOperationsOutcome{Terminal: true, ErrorClass: "unknown", ErrorCode: "resource_unavailable", StatusCode: 200}, true},
		{"status only", AccountOperationsOutcome{Terminal: true, ErrorClass: "account_upstream", StatusCode: 503}, true},
		{"substring rejected", AccountOperationsOutcome{Terminal: true, ErrorClass: "unknown", ErrorCode: "resource_unavailable_here"}, false},
		{"content", AccountOperationsOutcome{Terminal: true, ErrorClass: "request_content", ErrorCode: "resource_unavailable", StatusCode: 503}, false},
		{"local", AccountOperationsOutcome{Terminal: true, ErrorClass: "local_capacity", ErrorCode: "resource_unavailable", StatusCode: 503}, false},
		{"cancel", AccountOperationsOutcome{Terminal: true, ErrorClass: "canceled", ErrorCode: "resource_unavailable", StatusCode: 503}, false},
		{"499", AccountOperationsOutcome{Terminal: true, ErrorClass: "account_upstream", ErrorCode: "resource_unavailable", StatusCode: 499}, false},
		{"not terminal", AccountOperationsOutcome{ErrorClass: "account_upstream", StatusCode: 503}, false},
		{"success", AccountOperationsOutcome{Terminal: true, Success: true, ErrorCode: "resource_unavailable", StatusCode: 503}, false},
	} {
		t.Run(tc.name, func(t *testing.T) { require.Equal(t, tc.want, AccountHealthRuleMatches(rule, tc.e)) })
	}
	e := AccountOperationsOutcome{Terminal: true, ErrorClass: "account_upstream", ErrorCode: "RESOURCE_UNAVAILABLE", StatusCode: 503, CompletedAt: time.Now()}
	v, hit := AdvanceAccountHealthCounter(AccountHealthCounter{}, rule, e)
	require.False(t, hit, "OR alternatives must count one attempt only")
	require.Equal(t, 1, v.Consecutive)
	_, hit = AdvanceAccountHealthCounter(v, rule, e)
	require.True(t, hit)
	for _, code := range []string{"", "space here", "token\nvalue", "bearer:secret", "code*", strings.Repeat("x", 81)} {
		c.Rules[0].ErrorCodes = []string{code}
		require.ErrorIs(t, ValidateAccountOperationsConfig(c), ErrAccountOperationsInvalid)
	}
	c.Rules[0].ErrorCodes = nil
	for _, status := range []int{200, 399, 499, 600} {
		c.Rules[0].HTTPStatuses = []int{status}
		require.ErrorIs(t, ValidateAccountOperationsConfig(c), ErrAccountOperationsInvalid)
	}
	c.Rules[0].HTTPStatuses = nil
	require.ErrorIs(t, ValidateAccountOperationsConfig(c), ErrAccountOperationsInvalid)
}

func TestAccountOperationsGatewaySkipsSharedMaintenance(t *testing.T) {
	r := &operationsEpochRepository{config: DefaultAccountOperationsConfig()}
	r.config.ObservationEnabled = true

	gateway := NewAccountOperationsService(r, nil, nil, nil)
	gateway.maintenanceInterval = 5 * time.Millisecond
	gateway.StartGateway()
	time.Sleep(50 * time.Millisecond)
	gateway.Stop()
	require.Zero(t, r.reconciled.Load(), "a gateway-only process must not reconcile the shared fleet state")

	owner := NewAccountOperationsService(r, nil, nil, nil)
	owner.maintenanceInterval = 5 * time.Millisecond
	owner.StartMaintenance()
	require.Eventually(t, func() bool { return r.reconciled.Load() > 0 }, time.Second, 5*time.Millisecond)
	owner.Stop()
}

func TestAccountOperationsStartRunsObserverAndMaintenance(t *testing.T) {
	r := &operationsEpochRepository{config: DefaultAccountOperationsConfig()}
	r.config.ObservationEnabled = true
	s := NewAccountOperationsService(r, nil, nil, nil)
	s.maintenanceInterval = 5 * time.Millisecond
	s.Start()
	require.Eventually(t, func() bool { return r.reconciled.Load() > 0 }, time.Second, 5*time.Millisecond)
	epoch := int64(0)
	s.ObserveOutcome(AccountOperationsOutcome{AccountID: 7, AttemptID: "combined", Terminal: true, Success: true, EvidenceEpoch: &epoch})
	require.Eventually(t, func() bool {
		seen := r.seenSnapshot()
		return len(seen) == 1 && seen[0].AccountID == 7
	}, time.Second, 5*time.Millisecond)
	s.Stop()
}
