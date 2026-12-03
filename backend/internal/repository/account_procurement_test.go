package repository

import (
	"context"
	"database/sql"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/config"
	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/google/uuid"
	_ "github.com/lib/pq"
	"github.com/shopspring/decimal"
	"github.com/stretchr/testify/require"
)

// Explicit opt-in; the caller supplies a disposable local database. Each test
// owns one fresh schema and only migration 401, independent of production data.
func procurementTestDB(t *testing.T) *sql.DB {
	t.Helper()
	dsn := os.Getenv("ACCOUNT_PROCUREMENT_TEST_DSN")
	if dsn == "" {
		t.Skip("ACCOUNT_PROCUREMENT_TEST_DSN not set")
	}
	parsed, err := url.Parse(dsn)
	require.NoError(t, err)
	if parsed.Hostname() != "127.0.0.1" && parsed.Hostname() != "localhost" {
		t.Fatal("procurement tests require disposable loopback PostgreSQL")
	}
	admin, err := sql.Open("postgres", dsn)
	require.NoError(t, err)
	schema := "procurement_test_" + strings.ReplaceAll(uuid.NewString(), "-", "")
	_, err = admin.Exec(`CREATE SCHEMA ` + schema)
	require.NoError(t, err)
	query := parsed.Query()
	query.Set("search_path", schema)
	parsed.RawQuery = query.Encode()
	db, err := sql.Open("postgres", parsed.String())
	require.NoError(t, err)
	db.SetMaxOpenConns(8)
	t.Cleanup(func() { _ = db.Close(); _, _ = admin.Exec(`DROP SCHEMA ` + schema + ` CASCADE`); _ = admin.Close() })
	migration, err := os.ReadFile("../../migrations/401_account_procurement_beta.sql")
	require.NoError(t, err)
	_, err = db.Exec(string(migration))
	require.NoError(t, err)
	return db
}

type procurementTestEncryptor struct{}

func (procurementTestEncryptor) Encrypt(s string) (string, error) {
	return "test-cipher:" + base64.StdEncoding.EncodeToString([]byte(s)), nil
}
func (procurementTestEncryptor) Decrypt(s string) (string, error) {
	data, err := base64.StdEncoding.DecodeString(strings.TrimPrefix(s, "test-cipher:"))
	return string(data), err
}

type procurementTestOperations struct {
	mu           sync.Mutex
	state        string
	reason       string
	accountID    int64
	calls        int
	resolutions  int
	deliveries   map[string]service.ProcurementAdmission
	snapshotFn   func() *service.ProcurementHealthSnapshot
	bindings     map[string]json.RawMessage
	bindCalls    int
	bindFailures int
	bindLostAck  bool
	onBind       func(context.Context, string, json.RawMessage) error
	onResolve    func()
}

func (o *procurementTestOperations) ProcurementHealthSnapshot(context.Context, int64) (*service.ProcurementHealthSnapshot, error) {
	if o.snapshotFn != nil {
		return o.snapshotFn(), nil
	}
	now := time.Now()
	return &service.ProcurementHealthSnapshot{Version: "fixture", Complete: true, ObservedAt: now, ValidUntil: now.Add(time.Minute)}, nil
}
func (o *procurementTestOperations) ValidateProcurementAdmission(context.Context, json.RawMessage) error {
	return nil
}
func (o *procurementTestOperations) ResolveProcurementAdmission(context.Context, json.RawMessage) (json.RawMessage, error) {
	o.mu.Lock()
	o.resolutions++
	o.mu.Unlock()
	if o.onResolve != nil {
		o.onResolve()
	}
	// Resolving has no retained snapshot/resource; only a durable winner binds.
	return json.RawMessage(fmt.Sprintf(`{"id":%q,"version":1,"group_ids":[1],"concurrency":8,"priority":3}`, uuid.NewString())), nil
}
func (o *procurementTestOperations) BindProcurementAdmission(ctx context.Context, orderID string, snapshot json.RawMessage) error {
	if o.onBind != nil {
		if err := o.onBind(ctx, orderID, snapshot); err != nil {
			return err
		}
	}
	o.mu.Lock()
	defer o.mu.Unlock()
	o.bindCalls++
	if o.bindFailures > 0 {
		o.bindFailures--
		return errors.New("fixture binding unavailable")
	}
	var document any
	if err := json.Unmarshal(snapshot, &document); err != nil {
		return err
	}
	canonical, err := json.Marshal(document)
	if err != nil {
		return err
	}
	if old, ok := o.bindings[orderID]; ok && string(old) != string(canonical) {
		return errors.New("fixture binding conflict")
	}
	o.bindings[orderID] = canonical
	if o.bindLostAck {
		o.bindLostAck = false
		return errors.New("fixture binding acknowledgement lost")
	}
	return nil
}
func (o *procurementTestOperations) AdmitProcurementDelivery(_ context.Context, in service.ProcurementAdmission) (*service.ProcurementAdmissionResult, error) {
	o.mu.Lock()
	defer o.mu.Unlock()
	o.calls++
	if _, bound := o.bindings[in.OrderID]; !bound {
		return nil, errors.New("fixture admission not bound")
	}
	if old, ok := o.deliveries[in.OrderID]; ok && (old.Identity != in.Identity || old.SupplierOrderID != in.SupplierOrderID) {
		return nil, errors.New("identity mismatch")
	}
	o.deliveries[in.OrderID] = in
	return &service.ProcurementAdmissionResult{AccountID: o.accountID, State: o.state, Reason: o.reason}, nil
}

type procurementTestSupplier struct {
	mu                      sync.Mutex
	status, billing         string
	version, quoteVersion   int64
	deliveryVersionOverride int64
	ready, lostFirst        bool
	lease                   *time.Time
	posts                   int
	keys, bodies            []string
	verify                  func(*http.Request)
	catalogDisabled         bool
	catalogHTTPStatus       int
	catalogPrice            string
	catalogDelay            time.Duration
	catalogRequests         int
	onCatalog               func()
}

func (p *procurementTestSupplier) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	p.mu.Lock()
	defer p.mu.Unlock()
	w.Header().Set("Content-Type", "application/json")
	switch {
	case r.URL.Path == "/catalog":
		p.catalogRequests++
		if p.onCatalog != nil {
			p.onCatalog()
		}
		if p.catalogDelay > 0 {
			timer := time.NewTimer(p.catalogDelay)
			defer timer.Stop()
			select {
			case <-timer.C:
			case <-r.Context().Done():
				return
			}
		}
		if p.catalogHTTPStatus > 0 {
			w.WriteHeader(p.catalogHTTPStatus)
			fmt.Fprint(w, `{"error":"fixture"}`)
			return
		}
		price := p.catalogPrice
		if price == "" {
			price = "12.12345678"
		}
		fmt.Fprintf(w, `{"available":1000,"reserved":0,"items":[{"service":"refill","plan":"pro","price":%s,"price_version":%d,"enabled":%t,"terms":"terms-%d","reason":"out_of_stock"}]}`, price, p.quoteVersion, !p.catalogDisabled, p.quoteVersion)
	case r.Method == http.MethodPost && r.URL.Path == "/refills":
		body, _ := io.ReadAll(r.Body)
		p.posts++
		p.keys = append(p.keys, r.Header.Get("Idempotency-Key"))
		p.bodies = append(p.bodies, string(body))
		if p.verify != nil {
			p.verify(r)
		}
		if p.lostFirst && p.posts == 1 {
			conn, _, err := w.(http.Hijacker).Hijack()
			if err == nil {
				_ = conn.Close()
			}
			return
		}
		p.writeJob(w, false)
	case r.URL.Path == "/refills/task-1":
		p.writeJob(w, false)
	case r.URL.Path == "/refills/task-1/delivery":
		version := p.version
		if p.deliveryVersionOverride > 0 {
			version = p.deliveryVersionOverride
		}
		var lease any
		if p.lease != nil {
			lease = p.lease.Unix()
		}
		_ = json.NewEncoder(w).Encode(map[string]any{"order_id": "task-1", "delivery_version": version, "type": "sub2api-data", "version": 1, "accounts": []any{map[string]any{"platform": "openai", "type": "oauth", "expires_at": lease, "credentials": map[string]any{"email": "fixture@example.test", "access_token": fmt.Sprintf("fixture-token-v%d", p.version), "expires_at": 1999999999}}}})
	default:
		w.WriteHeader(404)
	}
}
func (p *procurementTestSupplier) writeJob(w http.ResponseWriter, wrap bool) {
	var expiry any
	if p.lease != nil {
		expiry = p.lease.Unix()
	}
	job := map[string]any{"id": "task-1", "status": p.status, "billing_status": p.billing, "entitlement_status": "pending", "service": "refill", "plan": "pro", "format": "sub2api", "quantity": 1, "price": "12.12345678", "price_version": p.quoteVersion, "result_ready": p.ready, "delivery_version": p.version, "email": "fixture@example.test", "expires_at": expiry}
	if wrap {
		_ = json.NewEncoder(w).Encode(map[string]any{"job": job, "duplicate": true})
	} else {
		_ = json.NewEncoder(w).Encode(job)
	}
}

type procurementFixture struct {
	db        *sql.DB
	repo      service.AccountProcurementRepository
	suppliers *service.AccountSupplierService
	engine    *service.AccountProcurementService
	ops       *procurementTestOperations
	remote    *procurementTestSupplier
	channel   *service.AccountSupplier
	quote     service.SupplierQuote
}

func newProcurementFixture(t *testing.T) *procurementFixture {
	t.Helper()
	db := procurementTestDB(t)
	remote := &procurementTestSupplier{status: "processing", billing: "reserved", version: 1, quoteVersion: 7}
	server := httptest.NewServer(remote)
	t.Cleanup(server.Close)
	cfg := &config.Config{}
	cfg.Security.URLAllowlist.AllowInsecureHTTP = true
	cfg.Security.URLAllowlist.UpstreamChannelAllowPrivateHosts = true
	suppliers := service.NewAccountSupplierService(NewAccountSupplierRepository(db), procurementTestEncryptor{}, cfg)
	channel, err := suppliers.Save(context.Background(), 0, service.AccountSupplierInput{Name: "fixture", Enabled: true, BaseURL: server.URL, APIKey: "fixture-secret-key", MaxConcurrency: 1, BudgetLimit: decimal.NewFromInt(1000)})
	require.NoError(t, err)
	repo := NewAccountProcurementRepository(db)
	ops := &procurementTestOperations{state: "admitted", accountID: 81, deliveries: map[string]service.ProcurementAdmission{}, bindings: map[string]json.RawMessage{}}
	engine := service.NewAccountProcurementService(repo, suppliers, ops)
	_, err = engine.SaveConfig(context.Background(), service.AccountProcurementConfig{PurchasingEnabled: true, Revision: 1})
	require.NoError(t, err)
	catalog, err := suppliers.Catalog(context.Background(), channel.ID)
	require.NoError(t, err)
	return &procurementFixture{db: db, repo: repo, suppliers: suppliers, engine: engine, ops: ops, remote: remote, channel: channel, quote: catalog.Items[0]}
}
func (f *procurementFixture) purchase(t *testing.T) *service.AccountProcurementOrder {
	t.Helper()
	order, err := f.engine.Purchase(context.Background(), f.purchaseInput())
	require.NoError(t, err)
	return order
}
func (f *procurementFixture) purchaseInput() service.AccountProcurementPurchase {
	return service.AccountProcurementPurchase{RequestID: uuid.NewString(), ChannelID: f.channel.ID, Plan: f.quote.Plan, QuoteVersion: f.quote.PriceVersion, QuoteDigest: f.quote.Digest, MaxUnitPrice: f.quote.Price, Confirm: true, AdmissionOverrides: json.RawMessage(`{}`)}
}
func (f *procurementFixture) run(t *testing.T, id string) *service.AccountProcurementOrder {
	t.Helper()
	_, err := f.db.Exec(`UPDATE account_procurement_orders SET next_poll_at=NOW()-INTERVAL '1 second' WHERE id=$1`, id)
	require.NoError(t, err)
	require.NoError(t, f.engine.RunOnce(context.Background()))
	order, err := f.repo.Order(context.Background(), id)
	require.NoError(t, err)
	return order
}

func TestAccountProcurementSQLLostAcknowledgementDisabledAndLateDelivery(t *testing.T) {
	f := newProcurementFixture(t)
	f.remote.lostFirst = true
	f.remote.ready = true
	f.remote.status = "review"
	order := f.purchase(t)
	f.remote.verify = func(r *http.Request) {
		var body string
		var cipher string
		var budget string
		err := f.db.QueryRow(`SELECT snapshot->>'submission_body',connection_cipher,budget_state FROM account_procurement_orders WHERE id=$1`, order.ID).Scan(&body, &cipher, &budget)
		require.NoError(t, err)
		require.Equal(t, order.SubmissionBody, body)
		require.Equal(t, "reserved", budget)
		require.NotContains(t, cipher, "fixture-secret-key")
		var bound bool
		require.NoError(t, f.db.QueryRow(`SELECT admission_bound_at IS NOT NULL FROM account_procurement_orders WHERE id=$1`, order.ID).Scan(&bound))
		require.True(t, bound, "fenced admission binding must be durable before any POST")
		f.ops.mu.Lock()
		_, bound = f.ops.bindings[order.ID]
		f.ops.mu.Unlock()
		require.True(t, bound, "operations must have accepted the durable intent before payment")
		tx, err := f.db.BeginTx(r.Context(), nil)
		require.NoError(t, err)
		var held string
		err = tx.QueryRowContext(r.Context(), `SELECT wallet_key FROM account_procurement_wallets WHERE wallet_key=$1 FOR UPDATE NOWAIT`, order.WalletKey).Scan(&held)
		require.NoError(t, err, "no wallet transaction may remain open during supplier network calls")
		require.NoError(t, tx.Rollback())
	}
	order = f.run(t, order.ID)
	require.Equal(t, "connection_uncertain", order.ErrorCode)
	require.Empty(t, order.SupplierOrderID)
	require.NotNil(t, order.SubmissionStartedAt)
	cfg, err := f.engine.Config(context.Background())
	require.NoError(t, err)
	cfg.PurchasingEnabled = false
	_, err = f.engine.SaveConfig(context.Background(), *cfg)
	require.NoError(t, err)
	order = f.run(t, order.ID)
	require.Equal(t, 2, f.remote.posts)
	require.Equal(t, f.remote.keys[0], f.remote.keys[1])
	require.Equal(t, f.remote.bodies[0], f.remote.bodies[1])
	require.Equal(t, "manual_review", order.AdmissionStatus)
	require.Equal(t, "real_lease_unknown", order.ErrorCode)
	require.Nil(t, order.LeaseExpiresAt)
	require.Zero(t, f.ops.calls)
	require.NoError(t, f.engine.Unblock(context.Background(), order.ID))
	order, err = f.repo.Order(context.Background(), order.ID)
	require.NoError(t, err)
	require.False(t, order.DemandBlocking)
	require.Equal(t, "reserved", order.BudgetState)
	require.False(t, order.PollStopped)
	lease := time.Now().UTC().Add(48 * time.Hour)
	f.remote.lease = &lease
	order = f.run(t, order.ID)
	require.Equal(t, "admitted", order.AdmissionStatus)
	require.EqualValues(t, 81, order.AccountID)
	require.Equal(t, "reserved", order.BudgetState)
	f.remote.version = 2
	f.remote.billing = "consumed"
	order = f.run(t, order.ID)
	require.EqualValues(t, 2, order.AppliedVersion)
	require.Equal(t, 2, f.ops.calls)
	require.Len(t, f.ops.deliveries, 1)
	require.Equal(t, "consumed", order.BillingStatus)
	require.Equal(t, "spent", order.BudgetState)
	budgets, err := f.repo.Budgets(context.Background())
	require.NoError(t, err)
	require.True(t, budgets[0].Reserved.IsZero())
	require.Equal(t, "12.12345678", budgets[0].Spent.String())
	require.Greater(t, time.Until(order.NextPollAt), 19*time.Second)
	_, err = f.engine.Purchase(context.Background(), f.purchaseInput())
	require.ErrorIs(t, err, service.ErrProcurementDisabled)
	encoded, err := json.Marshal(order)
	require.NoError(t, err)
	require.NotContains(t, string(encoded), "fixture-token")
	require.NotContains(t, string(encoded), "test-cipher")
}

func TestAccountProcurementSQLPendingAdmissionAndVersionEvidence(t *testing.T) {
	f := newProcurementFixture(t)
	f.remote.ready = true
	f.remote.status = "processing"
	f.remote.version = 0
	lease := time.Now().Add(48 * time.Hour)
	f.remote.lease = &lease
	order := f.purchase(t)
	order = f.run(t, order.ID)
	require.Equal(t, "invalid_job", order.ErrorCode)
	require.Zero(t, f.ops.calls)
	f.remote.version = 1
	f.ops.state = "pending_admission"
	order = f.run(t, order.ID)
	require.Equal(t, "pending_admission", order.AdmissionStatus)
	require.EqualValues(t, 81, order.AccountID)
	require.True(t, order.DemandBlocking)
	f.ops.state = "admitted"
	order = f.run(t, order.ID)
	require.Equal(t, "admitted", order.AdmissionStatus)
	require.False(t, order.DemandBlocking)
	require.Equal(t, 2, f.ops.calls)
}

func TestAccountProcurementSQLStandardDeliveryVersionRace(t *testing.T) {
	f := newProcurementFixture(t)
	f.remote.ready, f.remote.status = true, "review"
	lease := time.Now().Add(48 * time.Hour)
	f.remote.lease = &lease
	f.remote.deliveryVersionOverride = 2
	order := f.purchase(t)
	order = f.run(t, order.ID)
	require.Equal(t, "delivery_version_mismatch", order.ErrorCode)
	require.Zero(t, f.ops.calls)
	require.True(t, order.DemandBlocking)
	f.remote.version = 2
	order = f.run(t, order.ID)
	require.Equal(t, "admitted", order.AdmissionStatus)
	require.EqualValues(t, 2, order.AppliedVersion)
	require.Equal(t, 1, f.remote.posts, "version race must poll the original order")
}

func TestAccountProcurementSQLPersistentDeliveryVersionMismatchEscalates(t *testing.T) {
	f := newProcurementFixture(t)
	f.remote.ready, f.remote.status = true, "review"
	lease := time.Now().Add(48 * time.Hour)
	f.remote.lease = &lease
	// The status document stays at version 1 while delivery already serves
	// version 2. Nothing the worker does can make these two agree, so the
	// order must not retry forever with its wallet reservation held.
	f.remote.deliveryVersionOverride = 2
	order := f.purchase(t)
	var last *service.AccountProcurementOrder
	for i := 0; i < 20; i++ {
		last = f.run(t, order.ID)
		if last.AdmissionStatus == "manual_review" {
			break
		}
	}
	require.Equal(t, "manual_review", last.AdmissionStatus)
	require.Equal(t, "delivery_version_mismatch", last.ErrorCode)
	require.Zero(t, f.ops.calls, "a persistent mismatch must never admit")
	require.Equal(t, "reserved", last.BudgetState, "escalation retains the reservation for reconciliation")
	require.Equal(t, 1, f.remote.posts, "escalation must never submit a replacement purchase")
}

func TestAccountProcurementSQLDeliveryMismatchRecoversBeforeEscalation(t *testing.T) {
	f := newProcurementFixture(t)
	f.remote.ready, f.remote.status = true, "review"
	lease := time.Now().Add(48 * time.Hour)
	f.remote.lease = &lease
	f.remote.deliveryVersionOverride = 2
	order := f.purchase(t)
	for i := 0; i < 5; i++ {
		order = f.run(t, order.ID)
		require.Equal(t, "delivery_version_mismatch", order.ErrorCode)
	}
	// The supplier catches up before the escalation threshold: the counter has
	// to reset, otherwise a slow supplier accumulates toward manual review.
	f.remote.version = 2
	order = f.run(t, order.ID)
	require.Equal(t, "admitted", order.AdmissionStatus)
	require.Zero(t, order.DeliveryMismatchPolls)
}

func TestAccountProcurementSQLQuoteChangeAndStandardVersionGate(t *testing.T) {
	f := newProcurementFixture(t)
	f.remote.quoteVersion++
	_, err := f.engine.Purchase(context.Background(), f.purchaseInput())
	require.ErrorIs(t, err, service.ErrProcurementConflict)
	require.Zero(t, f.ops.resolutions)
	f.remote.quoteVersion--
	f.remote.ready = true
	f.remote.status = "review"
	f.remote.version = 0
	lease := time.Now().Add(24 * time.Hour)
	f.remote.lease = &lease
	order := f.purchase(t)
	order = f.run(t, order.ID)
	require.Zero(t, f.ops.calls)
	require.Equal(t, "pending", order.DownloadStatus)
	f.remote.status = "succeeded"
	f.remote.billing = "consumed"
	f.remote.version = 1
	order = f.run(t, order.ID)
	require.Equal(t, "admitted", order.AdmissionStatus)
	require.EqualValues(t, 1, order.AppliedVersion)
	require.Equal(t, "spent", order.BudgetState)
}

func TestAccountProcurementSQLUnknownBillingNeverReleases(t *testing.T) {
	for _, billing := range []string{"future_status", "", "reserved", "consumed", "released"} {
		t.Run(billing, func(t *testing.T) {
			f := newProcurementFixture(t)
			f.remote.status = "failed"
			f.remote.billing = billing
			order := f.purchase(t)
			order = f.run(t, order.ID)
			want := "reserved"
			if billing == "consumed" {
				want = "spent"
			}
			if billing == "released" {
				want = "released"
			}
			require.Equal(t, want, order.BudgetState)
			require.Equal(t, billing == "released", order.PollStopped)
		})
	}
}

func TestAccountProcurementSQLSharedReservationAndWorkerFencing(t *testing.T) {
	f := newProcurementFixture(t)
	_, err := f.db.Exec(`UPDATE account_procurement_wallets SET budget_limit=20`)
	require.NoError(t, err)
	var wg sync.WaitGroup
	orders := make(chan *service.AccountProcurementOrder, 2)
	failures := make(chan error, 2)
	for i := 0; i < 2; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			order, err := f.engine.Purchase(context.Background(), f.purchaseInput())
			if err != nil {
				failures <- err
			} else {
				orders <- order
			}
		}()
	}
	wg.Wait()
	close(orders)
	close(failures)
	require.Len(t, orders, 1)
	require.Len(t, failures, 1)
	require.ErrorIs(t, <-failures, service.ErrProcurementBudget)
	order := <-orders
	require.Empty(t, f.ops.bindings, "failed budget reservation and unclaimed winner retain no operations snapshot")
	first, err := f.repo.ClaimOrder(context.Background(), "worker-a", 90*time.Second)
	require.NoError(t, err)
	require.Equal(t, order.ID, first.ID)
	second, err := f.repo.ClaimOrder(context.Background(), "worker-b", 90*time.Second)
	require.NoError(t, err)
	require.Nil(t, second)
	_, err = f.db.Exec(`UPDATE account_procurement_orders SET lease_until=NOW()-INTERVAL '1 second' WHERE id=$1`, order.ID)
	require.NoError(t, err)
	second, err = f.repo.ClaimOrder(context.Background(), "worker-b", 90*time.Second)
	require.NoError(t, err)
	require.NotNil(t, second)
	require.Greater(t, second.LeaseFence, first.LeaseFence)
	require.Equal(t, first.IdempotencyKey, second.IdempotencyKey)
	require.Equal(t, first.SubmissionBody, second.SubmissionBody)
	require.ErrorIs(t, f.repo.SaveClaim(context.Background(), first), service.ErrProcurementLease)
	require.NoError(t, f.repo.SaveClaim(context.Background(), second))
	budgets, err := f.repo.Budgets(context.Background())
	require.NoError(t, err)
	require.Equal(t, "12.12345678", budgets[0].Reserved.String())
}

func TestAccountProcurementSQLRulesFailoverAndPureValidation(t *testing.T) {
	f := newProcurementFixture(t)
	backup, err := f.suppliers.Save(context.Background(), 0, service.AccountSupplierInput{Name: "backup alias", Enabled: true, BaseURL: f.channel.BaseURL, APIKey: "another-fixture-key", MaxConcurrency: 1, BudgetLimit: decimal.NewFromInt(1000)})
	require.NoError(t, err)
	require.Equal(t, f.channel.WalletKey, backup.WalletKey, "aliases and API keys at the same origin share the conservative wallet budget")
	rule, err := f.engine.SaveRule(context.Background(), service.AccountProcurementRule{Name: "one future account", Enabled: true, GroupID: 1, ReserveTarget: 1, ForecastHours: 24, MaxInFlight: 2, UnblockAfterMinutes: 1, ChannelID: f.channel.ID, BackupChannelID: backup.ID, ProcurementFailover: true, Plan: "pro", BackupPlan: "pro", MaxUnitPrice: decimal.NewFromInt(20), AdmissionOverrides: json.RawMessage(`{}`)})
	require.NoError(t, err)
	require.Zero(t, f.ops.resolutions, "saving rules must not allocate admission snapshots")
	require.NoError(t, f.engine.EvaluateOnce(context.Background()))
	orders, err := f.repo.Orders(context.Background(), service.ProcurementOrderQuery{Limit: 100})
	require.NoError(t, err)
	require.Empty(t, orders, "automation remains off")
	cfg, err := f.engine.Config(context.Background())
	require.NoError(t, err)
	cfg.AutomationEnabled = true
	_, err = f.engine.SaveConfig(context.Background(), *cfg)
	require.NoError(t, err)
	second := service.NewAccountProcurementService(f.repo, f.suppliers, f.ops)
	var wg sync.WaitGroup
	for _, engine := range []*service.AccountProcurementService{f.engine, second} {
		wg.Add(1)
		go func(engine *service.AccountProcurementService) {
			defer wg.Done()
			require.NoError(t, engine.EvaluateOnce(context.Background()))
		}(engine)
	}
	wg.Wait()
	orders, err = f.repo.Orders(context.Background(), service.ProcurementOrderQuery{Limit: 100, RuleID: rule.ID})
	require.NoError(t, err)
	require.Len(t, orders, 1, "two forecasters serialize rule demand")
	primary := orders[0]
	f.remote.status = "failed"
	f.remote.billing = "unknown_value"
	primary = *f.run(t, primary.ID)
	require.NoError(t, f.engine.EvaluateOnce(context.Background()))
	orders, err = f.repo.Orders(context.Background(), service.ProcurementOrderQuery{Limit: 100, RuleID: rule.ID})
	require.NoError(t, err)
	require.Len(t, orders, 1, "unknown payment cannot authorize backup")
	f.remote.billing = "released"
	primary = *f.run(t, primary.ID)
	require.Equal(t, "released", primary.BudgetState)
	require.NoError(t, f.engine.EvaluateOnce(context.Background()))
	orders, err = f.repo.Orders(context.Background(), service.ProcurementOrderQuery{Limit: 100, RuleID: rule.ID})
	require.NoError(t, err)
	require.Len(t, orders, 2)
	require.Equal(t, backup.ID, orders[0].ChannelID)
	require.Equal(t, primary.ID, orders[0].ReplacementFor)
	require.NoError(t, second.EvaluateOnce(context.Background()))
	orders, err = f.repo.Orders(context.Background(), service.ProcurementOrderQuery{Limit: 100, RuleID: rule.ID})
	require.NoError(t, err)
	require.Len(t, orders, 2)
}

func TestAccountProcurementSQLRequestDedupAndStablePagination(t *testing.T) {
	f := newProcurementFixture(t)
	in := f.purchaseInput()
	ready := make(chan struct{}, 2)
	release := make(chan struct{})
	f.ops.onResolve = func() {
		ready <- struct{}{}
		<-release
	}
	var wg sync.WaitGroup
	results := make(chan *service.AccountProcurementOrder, 2)
	for i := 0; i < 2; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			order, err := f.engine.Purchase(context.Background(), in)
			require.NoError(t, err)
			results <- order
		}()
	}
	<-ready
	<-ready
	close(release)
	wg.Wait()
	f.ops.onResolve = nil
	close(results)
	first := <-results
	second := <-results
	require.Equal(t, first.ID, second.ID)
	require.Equal(t, 2, f.ops.resolutions, "both callers resolved an intent before the reservation race")
	require.Empty(t, f.ops.bindings)
	first = f.run(t, first.ID)
	require.Equal(t, "bound", first.AdmissionBindingState)
	require.Len(t, f.ops.bindings, 1, "only the durable winner binds a snapshot")
	require.JSONEq(t, string(first.AdmissionSnapshot), string(f.ops.bindings[first.ID]))
	f.purchase(t)
	_, err := f.db.Exec(`UPDATE account_procurement_orders SET created_at='2026-01-01T00:00:00Z'`)
	require.NoError(t, err)
	page, err := f.engine.Orders(context.Background(), service.ProcurementOrderQuery{Limit: 1})
	require.NoError(t, err)
	require.Len(t, page, 1)
	page2, err := f.engine.Orders(context.Background(), service.ProcurementOrderQuery{Limit: 1, Before: page[0].CreatedAt, BeforeID: page[0].ID})
	require.NoError(t, err)
	require.Len(t, page2, 1)
	require.NotEqual(t, page[0].ID, page2[0].ID)
	budgets, err := f.repo.Budgets(context.Background())
	require.NoError(t, err)
	require.Equal(t, "24.24691356", budgets[0].Reserved.String())
}

func TestAccountProcurementSQLUnblockTimeoutOnUncertainOrder(t *testing.T) {
	f := newProcurementFixture(t)
	rule, err := f.engine.SaveRule(context.Background(), service.AccountProcurementRule{Name: "timeout", Enabled: true, GroupID: 1, ReserveTarget: 1, ForecastHours: 24, MaxInFlight: 1, UnblockAfterMinutes: 1, ChannelID: f.channel.ID, Plan: "pro", MaxUnitPrice: decimal.NewFromInt(20), AdmissionOverrides: json.RawMessage(`{}`)})
	require.NoError(t, err)
	cfg, err := f.engine.Config(context.Background())
	require.NoError(t, err)
	cfg.AutomationEnabled = true
	_, err = f.engine.SaveConfig(context.Background(), *cfg)
	require.NoError(t, err)
	require.NoError(t, f.engine.EvaluateOnce(context.Background()))
	orders, err := f.repo.Orders(context.Background(), service.ProcurementOrderQuery{Limit: 10, RuleID: rule.ID})
	require.NoError(t, err)
	require.Len(t, orders, 1)
	claim, err := f.repo.ClaimOrder(context.Background(), "before-dispatch-crash", 90*time.Second)
	require.NoError(t, err)
	require.NotNil(t, claim)
	require.NoError(t, f.ops.BindProcurementAdmission(context.Background(), claim.ID, claim.AdmissionSnapshot))
	require.NoError(t, f.repo.MarkAdmissionBound(context.Background(), claim))
	require.NoError(t, f.repo.BeginSupplierAttempt(context.Background(), claim))
	_, err = f.db.Exec(`UPDATE account_procurement_orders SET submission_started_at=NOW()-INTERVAL '2 minutes',lease_until=NOW()-INTERVAL '1 second' WHERE id=$1`, orders[0].ID)
	require.NoError(t, err)
	f.remote.lostFirst = true
	order := f.run(t, orders[0].ID)
	require.False(t, order.DemandBlocking)
	require.NotNil(t, order.UnblockedAt)
	require.Equal(t, "reserved", order.BudgetState)
	require.False(t, order.PollStopped)
	require.NoError(t, f.engine.EvaluateOnce(context.Background()))
	orders, err = f.repo.Orders(context.Background(), service.ProcurementOrderQuery{Limit: 10, RuleID: rule.ID})
	require.NoError(t, err)
	require.Len(t, orders, 2)
	require.Equal(t, f.channel.ID, orders[0].ChannelID, "uncertainty never switches to a backup")
}

func TestAccountProcurementSQLRequestIntentConflict(t *testing.T) {
	f := newProcurementFixture(t)
	in := f.purchaseInput()
	in.AdmissionOverrides = json.RawMessage(`{"group_ids":[1],"priority":3,"extra":{"a":1,"b":2}}`)
	first, err := f.engine.Purchase(context.Background(), in)
	require.NoError(t, err)
	require.Len(t, first.RequestFingerprint, 64)
	require.Equal(t, in.QuoteDigest, first.QuoteDigest)
	same := in
	same.AdmissionOverrides = json.RawMessage(`{ "extra": {"b":2,"a":1}, "priority":3, "group_ids":[1] }`)
	second, err := f.engine.Purchase(context.Background(), same)
	require.NoError(t, err)
	require.Equal(t, first.ID, second.ID)
	for name, change := range map[string]func(*service.AccountProcurementPurchase){
		"price": func(v *service.AccountProcurementPurchase) {
			v.MaxUnitPrice = v.MaxUnitPrice.Add(decimal.NewFromInt(1))
		},
		"version": func(v *service.AccountProcurementPurchase) { v.QuoteVersion++ },
		"digest":  func(v *service.AccountProcurementPurchase) { v.QuoteDigest = strings.Repeat("0", 64) },
		"admission": func(v *service.AccountProcurementPurchase) {
			v.AdmissionOverrides = json.RawMessage(`{"group_ids":[2],"priority":3}`)
		},
		"channel": func(v *service.AccountProcurementPurchase) { v.ChannelID++ },
		"plan":    func(v *service.AccountProcurementPurchase) { v.Plan = "other" },
	} {
		t.Run(name, func(t *testing.T) {
			changed := in
			change(&changed)
			_, err := f.engine.Purchase(context.Background(), changed)
			require.ErrorIs(t, err, service.ErrProcurementConflict)
		})
	}
	// The transactional duplicate path also rejects a different intent after a
	// concurrent request has already won, without touching its reservation.
	conflict := *first
	conflict.RequestFingerprint = strings.Repeat("f", 64)
	require.ErrorIs(t, f.repo.ReserveOrder(context.Background(), &conflict, nil, 0), service.ErrProcurementConflict)
	f.remote.quoteVersion++
	second, err = f.engine.Purchase(context.Background(), same)
	require.NoError(t, err, "an existing intent is compared to its persisted input, not mutable supplier quotes")
	require.Equal(t, first.ID, second.ID)
	require.Equal(t, 1, f.ops.resolutions)
	budgets, err := f.repo.Budgets(context.Background())
	require.NoError(t, err)
	require.Equal(t, first.Price.String(), budgets[0].Reserved.String())
}

func (f *procurementFixture) enableRule(t *testing.T, backupID int64) *service.AccountProcurementRule {
	t.Helper()
	rule, err := f.engine.SaveRule(context.Background(), service.AccountProcurementRule{Name: "fresh demand", Enabled: true, GroupID: 1, ReserveTarget: 1, ForecastHours: 24, MaxInFlight: 1, ChannelID: f.channel.ID, Plan: "pro", ProcurementFailover: backupID > 0, BackupChannelID: backupID, BackupPlan: "pro", MaxUnitPrice: decimal.NewFromInt(20), AdmissionOverrides: json.RawMessage(`{}`)})
	require.NoError(t, err)
	cfg, err := f.engine.Config(context.Background())
	require.NoError(t, err)
	cfg.AutomationEnabled = true
	_, err = f.engine.SaveConfig(context.Background(), *cfg)
	require.NoError(t, err)
	return rule
}

func TestAccountProcurementSQLCatalogUnavailableRouting(t *testing.T) {
	for _, scenario := range []string{"disabled", "http_503", "price_conflict"} {
		t.Run(scenario, func(t *testing.T) {
			f := newProcurementFixture(t)
			backupRemote := &procurementTestSupplier{quoteVersion: 7}
			backupServer := httptest.NewServer(backupRemote)
			t.Cleanup(backupServer.Close)
			backup, err := f.suppliers.Save(context.Background(), 0, service.AccountSupplierInput{Name: "558669 backup", Enabled: true, BaseURL: backupServer.URL, APIKey: "backup-fixture-key", MaxConcurrency: 1, BudgetLimit: decimal.NewFromInt(1000)})
			require.NoError(t, err)
			rule := f.enableRule(t, backup.ID)
			switch scenario {
			case "disabled":
				f.remote.catalogDisabled = true
			case "http_503":
				f.remote.catalogHTTPStatus = http.StatusServiceUnavailable
			case "price_conflict":
				f.remote.catalogPrice = "21"
			}
			_, manualErr := f.engine.Purchase(context.Background(), f.purchaseInput())
			require.Error(t, manualErr)
			require.Zero(t, backupRemote.catalogRequests, "manual purchase never selects backup")
			require.NoError(t, f.engine.EvaluateOnce(context.Background()))
			orders, err := f.repo.Orders(context.Background(), service.ProcurementOrderQuery{Limit: 10, RuleID: rule.ID})
			require.NoError(t, err)
			var decisions int
			require.NoError(t, f.db.QueryRow(`SELECT COUNT(*) FROM account_procurement_routing_events`).Scan(&decisions))
			if scenario != "disabled" {
				require.Empty(t, orders)
				require.Zero(t, decisions)
				require.Zero(t, backupRemote.catalogRequests)
				return
			}
			var unavailable *service.SupplierUnavailableError
			require.ErrorAs(t, manualErr, &unavailable)
			require.Len(t, orders, 1)
			require.Equal(t, backup.ID, orders[0].ChannelID)
			require.Empty(t, orders[0].ReplacementFor, "no original paid order exists for a disabled catalog quote")
			require.NotEmpty(t, orders[0].RoutingDecisionID)
			require.Equal(t, 1, decisions)
			var raw []byte
			require.NoError(t, f.db.QueryRow(`SELECT detail FROM account_procurement_routing_events WHERE id=$1`, orders[0].RoutingDecisionID).Scan(&raw))
			var decision service.ProcurementRoutingDecision
			require.NoError(t, json.Unmarshal(raw, &decision))
			require.Equal(t, f.channel.ID, decision.PrimaryChannelID)
			require.Equal(t, f.channel.Revision, decision.PrimaryChannelRevision)
			require.Equal(t, "catalog_explicitly_disabled", decision.Reason)
			require.Len(t, decision.QuoteDigest, 64)
			require.Zero(t, f.remote.posts)
			require.Zero(t, backupRemote.posts, "forecast only prepares durable orders")
		})
	}
}

func TestAccountProcurementSQLRefreshAfterSlowCatalog(t *testing.T) {
	f := newProcurementFixture(t)
	rule := f.enableRule(t, 0)
	var first, fresh *service.ProcurementHealthSnapshot
	reads := 0
	f.ops.snapshotFn = func() *service.ProcurementHealthSnapshot {
		reads++
		now := time.Now()
		value := &service.ProcurementHealthSnapshot{Version: fmt.Sprintf("snapshot-%d", reads), Complete: true, ObservedAt: now, ValidUntil: now.Add(5 * time.Second)}
		if reads == 1 {
			value.ValidUntil = now.Add(250 * time.Millisecond)
			first = value
		} else {
			fresh = value
		}
		return value
	}
	f.remote.catalogDelay = 300 * time.Millisecond
	require.NoError(t, f.engine.EvaluateOnce(context.Background()))
	require.Equal(t, 2, reads, "prepare must refresh health after catalog and admission resolution")
	require.True(t, first.ValidUntil.Before(time.Now()), "the original snapshot expired while fetching the quote")
	orders, err := f.repo.Orders(context.Background(), service.ProcurementOrderQuery{Limit: 10, RuleID: rule.ID})
	require.NoError(t, err)
	require.Len(t, orders, 1)
	require.WithinDuration(t, fresh.ObservedAt, orders[0].HealthObservedAt, time.Microsecond)
	require.WithinDuration(t, fresh.ValidUntil, orders[0].HealthValidUntil, time.Microsecond)
	require.True(t, orders[0].HealthObservedAt.After(first.ValidUntil))
}

func TestAccountProcurementSQLRefreshSeesPendingOrder(t *testing.T) {
	f := newProcurementFixture(t)
	seed := f.purchase(t)
	rule := f.enableRule(t, 0)
	// Model a second worker reserving the rule while the first is waiting for
	// the catalog. It already has an immutable quote/admission snapshot.
	pending := *seed
	pending.ID, pending.RequestID = uuid.NewString(), uuid.NewString()
	pending.RuleID, pending.RuleRevision, pending.Manual = rule.ID, rule.Revision, false
	pending.IdempotencyKey = "sub2-beta-" + pending.ID
	pending.RequestFingerprint = strings.Repeat("a", 64)
	pending.HealthObservedAt = time.Now()
	pending.HealthValidUntil = time.Now().Add(5 * time.Second)
	hookResult := make(chan error, 1)
	f.remote.onCatalog = func() {
		hookResult <- f.repo.ReserveOrder(context.Background(), &pending, &service.SupplierCatalog{Available: decimal.NewFromInt(1000), FetchedAt: time.Now()}, 1)
	}
	reads := 0
	f.ops.snapshotFn = func() *service.ProcurementHealthSnapshot {
		reads++
		now := time.Now()
		return &service.ProcurementHealthSnapshot{Version: "fresh", Complete: true, ObservedAt: now, ValidUntil: now.Add(5 * time.Second)}
	}
	require.NoError(t, f.engine.EvaluateOnce(context.Background()))
	require.NoError(t, <-hookResult)
	require.Equal(t, 2, reads)
	orders, err := f.repo.Orders(context.Background(), service.ProcurementOrderQuery{Limit: 10, RuleID: rule.ID})
	require.NoError(t, err)
	require.Len(t, orders, 1)
	require.Equal(t, pending.ID, orders[0].ID)
	require.True(t, orders[0].DemandBlocking)
	forecast, err := f.engine.Forecast(context.Background(), *rule)
	require.NoError(t, err)
	require.True(t, forecast.Known)
	require.Equal(t, 1, forecast.InFlight)
	require.Zero(t, forecast.Deficit)
}

func TestAccountProcurementSQLRefreshRecomputesHealth(t *testing.T) {
	for _, state := range []string{"healthy_reserve", "unknown"} {
		t.Run(state, func(t *testing.T) {
			f := newProcurementFixture(t)
			rule := f.enableRule(t, 0)
			reads := 0
			f.ops.snapshotFn = func() *service.ProcurementHealthSnapshot {
				reads++
				now := time.Now()
				value := &service.ProcurementHealthSnapshot{Version: "fixture", Complete: true, ObservedAt: now, ValidUntil: now.Add(5 * time.Second)}
				if reads == 2 {
					if state == "unknown" {
						value.Complete = false
					} else {
						lease := now.Add(48 * time.Hour)
						value.Accounts = []service.ProcurementAccountCapacity{{AccountID: 99, HealthyOAuth: true, Capacity: 1, LeaseExpiresAt: &lease}}
					}
				}
				return value
			}
			require.NoError(t, f.engine.EvaluateOnce(context.Background()))
			require.Equal(t, 2, reads)
			orders, err := f.repo.Orders(context.Background(), service.ProcurementOrderQuery{Limit: 10, RuleID: rule.ID})
			require.NoError(t, err)
			require.Empty(t, orders, "fresh unknown or sufficient health must not create a reservation")
			require.Empty(t, f.ops.bindings, "forecast changes retain no admission snapshot or allocation")
			budgets, err := f.repo.Budgets(context.Background())
			require.NoError(t, err)
			require.True(t, budgets[0].Reserved.IsZero())
		})
	}
}

func TestAccountProcurementSQLBindingLostAckAndPurchasingOff(t *testing.T) {
	f := newProcurementFixture(t)
	order := f.purchase(t)
	require.Empty(t, f.ops.bindings)
	require.Equal(t, "pending", order.AdmissionBindingState)
	f.ops.bindLostAck = true
	f.ops.onBind = func(ctx context.Context, id string, snapshot json.RawMessage) error {
		stored, err := f.repo.Order(ctx, id)
		if err != nil {
			return err
		}
		if stored.BudgetState != "reserved" || !json.Valid(snapshot) {
			return errors.New("intent was not durably reserved")
		}
		return nil
	}
	order = f.run(t, order.ID)
	require.Equal(t, "admission_binding_unavailable", order.ErrorCode)
	require.Nil(t, order.SubmissionStartedAt)
	require.Nil(t, order.AdmissionBoundAt)
	require.Zero(t, order.Attempts)
	require.Zero(t, f.remote.posts)
	require.Len(t, f.ops.bindings, 1, "lost bind acknowledgement may already have committed")
	cfg, err := f.engine.Config(context.Background())
	require.NoError(t, err)
	cfg.PurchasingEnabled = false
	_, err = f.engine.SaveConfig(context.Background(), *cfg)
	require.NoError(t, err)
	order = f.run(t, order.ID)
	require.Equal(t, "bound", order.AdmissionBindingState)
	require.NotNil(t, order.AdmissionBoundAt)
	require.Nil(t, order.SubmissionStartedAt)
	require.Equal(t, "purchasing_disabled", order.ErrorCode)
	require.Equal(t, 2, f.ops.bindCalls)
	require.Len(t, f.ops.bindings, 1)
	require.Zero(t, f.remote.posts)
	order = f.run(t, order.ID)
	require.Nil(t, order.SubmissionStartedAt, "bound orders cannot purchase while the gate is off")
	cfg, err = f.engine.Config(context.Background())
	require.NoError(t, err)
	cfg.PurchasingEnabled = true
	_, err = f.engine.SaveConfig(context.Background(), *cfg)
	require.NoError(t, err)
	order = f.run(t, order.ID)
	require.NotNil(t, order.SubmissionStartedAt)
	require.Equal(t, 1, f.remote.posts)
	require.Equal(t, 2, f.ops.bindCalls, "bound reconciliation does not create another operations snapshot")
}

func TestAccountProcurementSQLBindingCrashFencing(t *testing.T) {
	f := newProcurementFixture(t)
	order := f.purchase(t)
	first, err := f.repo.ClaimOrder(context.Background(), "binding-worker-a", 90*time.Second)
	require.NoError(t, err)
	require.Equal(t, order.ID, first.ID)
	require.Nil(t, first.SubmissionStartedAt)
	require.ErrorIs(t, f.repo.BeginSupplierAttempt(context.Background(), first), service.ErrProcurementConflict)
	require.NoError(t, f.ops.BindProcurementAdmission(context.Background(), first.ID, first.AdmissionSnapshot))
	// The first process dies after operations commits but before its fenced
	// marker. Another process repeats the same binding, not a new intent.
	_, err = f.db.Exec(`UPDATE account_procurement_orders SET lease_until=NOW()-INTERVAL '1 second' WHERE id=$1`, order.ID)
	require.NoError(t, err)
	second, err := f.repo.ClaimOrder(context.Background(), "binding-worker-b", 90*time.Second)
	require.NoError(t, err)
	require.NotNil(t, second)
	require.ErrorIs(t, f.repo.MarkAdmissionBound(context.Background(), first), service.ErrProcurementLease)
	require.ErrorIs(t, f.repo.BeginSupplierAttempt(context.Background(), first), service.ErrProcurementLease)
	require.NoError(t, f.ops.BindProcurementAdmission(context.Background(), second.ID, second.AdmissionSnapshot))
	require.NoError(t, f.repo.MarkAdmissionBound(context.Background(), second))
	require.Len(t, f.ops.bindings, 1)
	require.NoError(t, f.repo.SaveClaim(context.Background(), second))
	order = f.run(t, order.ID)
	require.Equal(t, 1, f.remote.posts)
	require.Equal(t, 2, f.ops.bindCalls)
	require.Equal(t, first.IdempotencyKey, f.remote.keys[0])
	require.Equal(t, first.SubmissionBody, f.remote.bodies[0])
}

func TestAccountProcurementSQLBindingFailureHasNoDispatch(t *testing.T) {
	f := newProcurementFixture(t)
	f.ops.bindFailures = 1
	order := f.purchase(t)
	order = f.run(t, order.ID)
	require.Empty(t, f.ops.bindings)
	require.Equal(t, "prepared", order.SupplierStatus)
	require.Equal(t, "admission_binding_unavailable", order.ErrorCode)
	require.Nil(t, order.SubmissionStartedAt)
	require.Zero(t, f.remote.posts)
	require.True(t, order.DemandBlocking)
	require.Equal(t, "reserved", order.BudgetState)
	order = f.run(t, order.ID)
	require.Equal(t, "bound", order.AdmissionBindingState)
	require.Equal(t, 1, f.remote.posts)
	require.Len(t, f.ops.bindings, 1)
}

func TestAccountProcurementSQLPurchasingDisabledDuringBinding(t *testing.T) {
	f := newProcurementFixture(t)
	order := f.purchase(t)
	f.ops.onBind = func(ctx context.Context, _ string, _ json.RawMessage) error {
		cfg, err := f.engine.Config(ctx)
		if err != nil {
			return err
		}
		cfg.PurchasingEnabled = false
		_, err = f.engine.SaveConfig(ctx, *cfg)
		return err
	}
	order = f.run(t, order.ID)
	require.Equal(t, "bound", order.AdmissionBindingState)
	require.Equal(t, "purchasing_disabled", order.ErrorCode)
	require.Nil(t, order.SubmissionStartedAt)
	require.Zero(t, order.Attempts)
	require.Zero(t, f.remote.posts, "the gate must be checked after binding, not only while claiming")
	require.Len(t, f.ops.bindings, 1)
	require.True(t, order.DemandBlocking)
	require.Equal(t, "reserved", order.BudgetState)
}

func TestAccountProcurementSQLRejectedPreparationDoesNotBind(t *testing.T) {
	for _, change := range []string{"budget", "channel_revision", "rule_revision"} {
		t.Run(change, func(t *testing.T) {
			f := newProcurementFixture(t)
			rule := f.enableRule(t, 0)
			f.ops.onResolve = func() {
				var err error
				switch change {
				case "budget":
					_, err = f.db.Exec(`UPDATE account_procurement_wallets SET budget_limit=0`)
				case "channel_revision":
					_, err = f.db.Exec(`UPDATE account_suppliers SET revision=revision+1 WHERE id=$1`, f.channel.ID)
				case "rule_revision":
					_, err = f.db.Exec(`UPDATE account_procurement_rules SET revision=revision+1 WHERE id=$1`, rule.ID)
				}
				require.NoError(t, err)
			}
			require.NoError(t, f.engine.EvaluateOnce(context.Background()))
			require.Equal(t, 1, f.ops.resolutions)
			require.Zero(t, f.ops.bindCalls)
			require.Empty(t, f.ops.bindings)
			orders, err := f.repo.Orders(context.Background(), service.ProcurementOrderQuery{Limit: 10})
			require.NoError(t, err)
			require.Empty(t, orders)
			budgets, err := f.repo.Budgets(context.Background())
			require.NoError(t, err)
			require.True(t, budgets[0].Reserved.IsZero())
			require.Zero(t, f.remote.posts)
		})
	}
}

func TestAccountProcurementSQLPendingAdmissionReasons(t *testing.T) {
	for _, tc := range []struct {
		reason    string
		accountID int64
		want      string
	}{
		{"admission_egress_unavailable", 81, "admission_egress_unavailable"},
		{"admission_egress_pending", 81, "admission_egress_pending"},
		{"awaiting_verified_admission", 81, "awaiting_verified_admission"},
		{"admission_egress_unavailable", 0, "admission_egress_unavailable"},
		{"allocator failed at https://secret-token.example", 0, "operations_admission_pending"},
	} {
		t.Run(fmt.Sprintf("%s-%d", tc.want, tc.accountID), func(t *testing.T) {
			f := newProcurementFixture(t)
			lease := time.Now().Add(48 * time.Hour)
			f.remote.lease, f.remote.ready = &lease, true
			f.ops.state, f.ops.reason, f.ops.accountID = "pending_admission", tc.reason, tc.accountID
			order := f.purchase(t)
			order = f.run(t, order.ID)
			require.Equal(t, "pending_admission", order.AdmissionStatus)
			require.Equal(t, tc.want, order.ErrorCode)
			require.Equal(t, tc.accountID, order.AccountID)
			require.True(t, order.DemandBlocking)
			require.False(t, order.PollStopped)
			f.ops.state, f.ops.reason, f.ops.accountID = "admitted", "", 81
			order = f.run(t, order.ID)
			require.Equal(t, "admitted", order.AdmissionStatus)
			require.Empty(t, order.ErrorCode)
			require.False(t, order.DemandBlocking)
			require.Equal(t, 1, f.remote.posts)
		})
	}
}

func TestAccountProcurementSQLLegacyChannelRuleGate(t *testing.T) {
	f := newProcurementFixture(t)
	// A legacy connection only exists from before the supplier-v1 migration, so
	// it is inserted directly rather than through Save.
	_, err := f.db.Exec(`INSERT INTO account_procurement_wallets(wallet_key,budget_limit) VALUES('legacy-wallet',100)`)
	require.NoError(t, err)
	var legacyID int64
	err = f.db.QueryRow(`INSERT INTO account_suppliers(config,key_cipher,proxy_cipher,wallet_key,enabled,max_concurrency) VALUES($1,$2,'',$3,true,1) RETURNING id`,
		`{"name":"legacy vendor","enabled":true,"base_url":"https://legacy.example.test","protocol":{"preset":"558669","version":"558669-v1"},"max_concurrency":1,"budget_limit":"100"}`,
		"fixture:legacy-key", "legacy-wallet").Scan(&legacyID)
	require.NoError(t, err)
	rule := func(enabled bool) service.AccountProcurementRule {
		return service.AccountProcurementRule{Name: "legacy rule", Enabled: enabled, GroupID: 1, ReserveTarget: 1, ForecastHours: 24, MaxInFlight: 1, UnblockAfterMinutes: 1, ChannelID: legacyID, Plan: "pro", MaxUnitPrice: decimal.NewFromInt(20), AdmissionOverrides: json.RawMessage(`{}`)}
	}
	_, err = f.engine.SaveRule(context.Background(), rule(true))
	require.Error(t, err, "an enabled rule on a legacy channel would fail on every purchase")
	require.Contains(t, err.Error(), "supplier-v1")
	saved, err := f.engine.SaveRule(context.Background(), rule(false))
	require.NoError(t, err, "a disabled rule stays editable so the operator can turn it off")
	require.False(t, saved.Enabled)
}
