//go:build integration

package repository

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/accounttimer"
	"github.com/Wei-Shaw/sub2api/internal/config"
	"github.com/Wei-Shaw/sub2api/internal/pkg/nativeipv6"
	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/google/uuid"
	"github.com/lib/pq"
	"github.com/shopspring/decimal"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// These tests use the integration harness's entire migration set, real services
// and SQL repositories. Supplier HTTP and IPv6 OS operations are simulated.
// Run serially against a disposable database: the policies are site singletons.
type betaOperationsFixture struct {
	t            *testing.T
	ctx          context.Context
	db           *sql.DB
	prefix       string
	accounts     service.AccountRepository
	settings     service.SettingRepository
	operations   *service.AccountOperationsService
	adapter      service.AccountProcurementOperations
	orders       service.AccountProcurementRepository
	suppliers    *service.AccountSupplierService
	worker       *service.AccountProcurementService
	defaults     service.OpsAutomationConfig
	group        int64
	otherGroup   int64
	extraGroups  []int64
	nativePrefix string
	proxy        int64
	otherProxy   int64
	channelIDs   []int64
	walletKeys   []string
	ruleIDs      []int64
	accountIDs   []int64
	configEvent  []int64
}

func newBetaOperationsFixture(t *testing.T) *betaOperationsFixture {
	t.Helper()
	configureRepositoryAtRest(t)
	ctx, cancel := context.WithTimeout(context.Background(), 90*time.Second)
	t.Cleanup(cancel)
	f := &betaOperationsFixture{t: t, ctx: ctx, db: integrationDB, prefix: "beta-integration-" + uuid.NewString()}
	f.accounts = NewAccountRepository(integrationEntClient, f.db, nil)
	f.settings = NewSettingRepository(integrationEntClient)
	f.operations = service.NewAccountOperationsService(NewAccountOperationsRepository(f.db, f.accounts), f.settings, NewGroupRepository(integrationEntClient, f.db), NewProxyRepository(integrationEntClient, f.db))
	f.adapter = service.NewProcurementOperationsAdapter(f.operations)
	f.orders = NewAccountProcurementRepository(f.db)
	cfg := &config.Config{}
	cfg.Totp.EncryptionKey = repositoryAtRestKeyHex
	cfg.Security.URLAllowlist.AllowInsecureHTTP = true
	cfg.Security.URLAllowlist.UpstreamChannelAllowPrivateHosts = true
	encryptor, err := NewAESEncryptor(cfg)
	require.NoError(t, err)
	f.suppliers = service.NewAccountSupplierService(NewAccountSupplierRepository(f.db), encryptor, cfg)
	f.worker = service.NewAccountProcurementService(f.orders, f.suppliers, f.adapter)

	var oldConfig []byte
	var oldRevision, oldEvidenceEpoch int64
	var oldUpdated time.Time
	var oldReconciled, oldDegraded sql.NullTime
	require.NoError(t, f.db.QueryRow(`SELECT config,revision,evidence_epoch,updated_at,reconciled_at,degraded_at FROM account_operations_config WHERE id`).Scan(&oldConfig, &oldRevision, &oldEvidenceEpoch, &oldUpdated, &oldReconciled, &oldDegraded))
	oldProcurement, err := f.orders.Config(ctx)
	require.NoError(t, err)
	var oldDefaults string
	err = f.db.QueryRow(`SELECT value FROM settings WHERE key=$1`, service.OpsAutomationSettingsKey).Scan(&oldDefaults)
	defaultsExisted := err == nil
	if !defaultsExisted {
		require.ErrorIs(t, err, sql.ErrNoRows)
	}
	t.Cleanup(func() {
		cleanup := func(query string, args ...any) {
			_, err := f.db.Exec(query, args...)
			assert.NoError(t, err, "clean beta fixture")
		}
		var imported pq.Int64Array
		err := f.db.QueryRow(`SELECT COALESCE(array_agg(account_id),'{}'::bigint[]) FROM account_operations_deliveries WHERE supplier_id=ANY($1) AND account_id IS NOT NULL`, pq.Array(betaChannelStrings(f.channelIDs))).Scan(&imported)
		assert.NoError(t, err)
		accountIDs := append(append([]int64{}, f.accountIDs...), imported...)
		groupIDs := append([]int64{f.group, f.otherGroup}, f.extraGroups...)
		cleanup(`DELETE FROM account_procurement_events WHERE order_id IN (SELECT id FROM account_procurement_orders WHERE channel_id=ANY($1))`, pq.Array(f.channelIDs))
		cleanup(`DELETE FROM account_procurement_orders WHERE channel_id=ANY($1)`, pq.Array(f.channelIDs))
		cleanup(`DELETE FROM account_operations_deliveries WHERE supplier_id=ANY($1)`, pq.Array(betaChannelStrings(f.channelIDs)))
		cleanup(`DELETE FROM account_operations_admission_snapshots WHERE snapshot->>'defaults_revision' LIKE $1`, f.prefix+"%")
		cleanup(`DELETE FROM account_procurement_rules WHERE id=ANY($1)`, pq.Array(f.ruleIDs))
		cleanup(`DELETE FROM account_suppliers WHERE id=ANY($1)`, pq.Array(f.channelIDs))
		cleanup(`DELETE FROM account_procurement_wallets WHERE wallet_key=ANY($1)`, pq.Array(f.walletKeys))
		cleanup(`DELETE FROM scheduler_outbox WHERE account_id=ANY($1) OR group_id=ANY($2)`, pq.Array(accountIDs), pq.Array(groupIDs))
		cleanup(`DELETE FROM account_operations_events WHERE account_id=ANY($1) OR group_id=ANY($2) OR id=ANY($3)`, pq.Array(accountIDs), pq.Array(groupIDs), pq.Array(f.configEvent))
		cleanup(`DELETE FROM accounts WHERE id=ANY($1)`, pq.Array(accountIDs))
		if f.nativePrefix != "" {
			f.cleanupNativeProxies()
		}
		cleanup(`DELETE FROM groups WHERE id=ANY($1)`, pq.Array(groupIDs))
		cleanup(`DELETE FROM proxies WHERE id=ANY($1)`, pq.Array([]int64{f.proxy, f.otherProxy}))
		cleanup(`UPDATE account_operations_config SET config=$1,revision=$2,updated_at=$3,reconciled_at=$4,degraded_at=$5,evidence_epoch=$6 WHERE id`, string(oldConfig), oldRevision, oldUpdated, oldReconciled, oldDegraded, oldEvidenceEpoch)
		cleanup(`UPDATE account_procurement_config SET purchasing_enabled=$1,automation_enabled=$2,revision=$3 WHERE singleton`, oldProcurement.PurchasingEnabled, oldProcurement.AutomationEnabled, oldProcurement.Revision)
		if defaultsExisted {
			cleanup(`UPDATE settings SET value=$2 WHERE key=$1`, service.OpsAutomationSettingsKey, oldDefaults)
		} else {
			cleanup(`DELETE FROM settings WHERE key=$1`, service.OpsAutomationSettingsKey)
		}
	})

	f.group = mustCreateGroup(t, integrationEntClient, &service.Group{Name: f.prefix + "-group", Platform: service.PlatformOpenAI}).ID
	f.otherGroup = mustCreateGroup(t, integrationEntClient, &service.Group{Name: f.prefix + "-other", Platform: service.PlatformOpenAI}).ID
	f.proxy = mustCreateProxy(t, integrationEntClient, &service.Proxy{Name: f.prefix + "-proxy", Host: "127.0.0.1", Port: 19991}).ID
	f.otherProxy = mustCreateProxy(t, integrationEntClient, &service.Proxy{Name: f.prefix + "-other-proxy", Host: "127.0.0.1", Port: 19992}).ID
	f.defaults = service.DefaultOpsAutomationConfig()
	f.defaults.Revision = f.prefix
	f.defaults.Admission = service.OAuthAdmissionConfig{Enabled: true, Platforms: []string{service.PlatformOpenAI}, Model: "gpt-beta"}
	f.defaults.OAuth = []service.OAuthDefaults{{Enabled: true, Platform: service.PlatformOpenAI, Concurrency: 3, Priority: 11, LoadFactor: 2, GroupIDs: []int64{f.otherGroup}, ProxyID: &f.proxy, WSMode: "ctx_pool"}}
	f.saveDefaults()
	return f
}

func (f *betaOperationsFixture) cleanupNativeProxies() {
	f.t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	tx, err := f.db.BeginTx(ctx, nil)
	if !assert.NoError(f.t, err) {
		return
	}
	defer tx.Rollback()
	// Migration 369 intentionally forbids deleting allocation history. Only
	// fixture teardown bypasses that guard; the table lock and transaction keep
	// the trigger enabled for every other connection and after any failure.
	if _, err = tx.ExecContext(ctx, `ALTER TABLE proxies DISABLE TRIGGER native_ipv6_proxy_protection`); !assert.NoError(f.t, err) {
		return
	}
	if _, err = tx.ExecContext(ctx, `DELETE FROM proxies WHERE protocol='ipv6' AND host LIKE $1`, f.nativePrefix+"%"); !assert.NoError(f.t, err) {
		return
	}
	if _, err = tx.ExecContext(ctx, `ALTER TABLE proxies ENABLE TRIGGER native_ipv6_proxy_protection`); !assert.NoError(f.t, err) {
		return
	}
	assert.NoError(f.t, tx.Commit())
}

func betaChannelStrings(ids []int64) []string {
	out := make([]string, len(ids))
	for i, id := range ids {
		out[i] = strconv.FormatInt(id, 10)
	}
	return out
}

func (f *betaOperationsFixture) saveDefaults() {
	f.t.Helper()
	require.NoError(f.t, service.ValidateOpsAutomationConfig(f.defaults))
	raw, err := json.Marshal(f.defaults)
	require.NoError(f.t, err)
	require.NoError(f.t, f.settings.Set(f.ctx, service.OpsAutomationSettingsKey, string(raw)))
}

func (f *betaOperationsFixture) purchasing(enabled bool) {
	f.t.Helper()
	cfg, err := f.worker.Config(f.ctx)
	require.NoError(f.t, err)
	cfg.PurchasingEnabled, cfg.AutomationEnabled = enabled, false
	_, err = f.worker.SaveConfig(f.ctx, *cfg)
	require.NoError(f.t, err)
}

func (f *betaOperationsFixture) overrides() json.RawMessage {
	return json.RawMessage(fmt.Sprintf(`{"platform":"openai","group_ids":[%d],"concurrency":7,"ws_mode":"off"}`, f.group))
}

func (f *betaOperationsFixture) channel(mock *betaSupplierHTTP) *service.AccountSupplier {
	f.t.Helper()
	channel, err := f.suppliers.Save(f.ctx, 0, service.AccountSupplierInput{Name: f.prefix + "-" + mock.preset, Enabled: true, BaseURL: mock.server.URL, Preset: mock.preset, APIKey: betaSupplierSecret, MaxConcurrency: 1, BudgetLimit: decimal.NewFromInt(100)})
	require.NoError(f.t, err)
	f.channelIDs = append(f.channelIDs, channel.ID)
	f.walletKeys = append(f.walletKeys, channel.WalletKey)
	return channel
}

func (f *betaOperationsFixture) purchaseInput(channel *service.AccountSupplier) service.AccountProcurementPurchase {
	f.t.Helper()
	catalog, err := f.suppliers.Catalog(f.ctx, channel.ID)
	require.NoError(f.t, err)
	require.Len(f.t, catalog.Items, 1)
	return service.AccountProcurementPurchase{RequestID: uuid.NewString(), ChannelID: channel.ID, Plan: "pro20x", QuoteVersion: catalog.Items[0].PriceVersion, QuoteDigest: catalog.Items[0].Digest, MaxUnitPrice: decimal.RequireFromString("12.12345678"), AdmissionOverrides: f.overrides(), Confirm: true}
}

func (f *betaOperationsFixture) purchase(channel *service.AccountSupplier) *service.AccountProcurementOrder {
	f.t.Helper()
	f.purchasing(true)
	order, err := f.worker.Purchase(f.ctx, f.purchaseInput(channel))
	require.NoError(f.t, err)
	return order
}

func (f *betaOperationsFixture) order(id string) *service.AccountProcurementOrder {
	f.t.Helper()
	order, err := f.orders.Order(f.ctx, id)
	require.NoError(f.t, err)
	return order
}

// Advance only the persisted next-poll clock; do not bypass claims, admission,
// fencing, network responses, or any production state transition.
func (f *betaOperationsFixture) due(id string) {
	f.t.Helper()
	_, err := f.db.Exec(`UPDATE account_procurement_orders SET next_poll_at=NOW()-INTERVAL '1 second' WHERE id=$1`, id)
	require.NoError(f.t, err)
}

func (f *betaOperationsFixture) poll(id string) *service.AccountProcurementOrder {
	f.t.Helper()
	f.due(id)
	require.NoError(f.t, f.worker.RunOnce(f.ctx))
	return f.order(id)
}

func (f *betaOperationsFixture) account(id int64) *service.Account {
	f.t.Helper()
	a, err := f.accounts.GetByID(f.ctx, id)
	require.NoError(f.t, err)
	return a
}

func (f *betaOperationsFixture) admit(id int64) {
	f.t.Helper()
	a := f.account(id)
	marker, ok := a.Extra[service.AccountOperationsAdmissionKey].(map[string]any)
	require.True(f.t, ok)
	token, ok := marker["token"].(string)
	require.True(f.t, ok)
	recovery := service.AccountOperationsRecovery{Confirm: true, PauseToken: token}
	require.ErrorIs(f.t, f.operations.Recover(f.ctx, id, recovery), service.ErrAccountOperationsInvalid, "headers/download alone cannot admit an account")
	now := time.Now().UTC()
	require.NoError(f.t, f.operations.RecordOutcome(f.ctx, service.AccountOperationsOutcome{AttemptID: uuid.NewString(), AccountID: id, GroupID: f.group, StartedAt: now, CompletedAt: now, Terminal: true, Success: true, VerifiedProbe: true, Protocol: "responses", Model: "gpt-beta"}))
	require.NoError(f.t, f.operations.Recover(f.ctx, id, recovery))
	require.True(f.t, f.account(id).IsSchedulable())
}

func (f *betaOperationsFixture) assertOneImport(order *service.AccountProcurementOrder) {
	f.t.Helper()
	var count int
	require.NoError(f.t, f.db.QueryRow(`SELECT count(*) FROM account_operations_deliveries d JOIN accounts a ON a.id=d.account_id WHERE d.order_id=$1 AND d.supplier_id=$2`, order.ID, strconv.FormatInt(order.ChannelID, 10)).Scan(&count))
	require.Equal(f.t, 1, count)
	var accountCount int
	require.NoError(f.t, f.db.QueryRow(`SELECT count(*) FROM accounts WHERE credentials->>'_id_access_token'=$1`, f.sealedAccessDigest(order.AccountID)).Scan(&accountCount))
	require.Equal(f.t, 1, accountCount, "a repeated delivery must not create a second account")
}

func (f *betaOperationsFixture) sealedAccessDigest(id int64) string {
	f.t.Helper()
	var digest string
	require.NoError(f.t, f.db.QueryRow(`SELECT credentials->>'_id_access_token' FROM accounts WHERE id=$1`, id).Scan(&digest))
	require.NotEmpty(f.t, digest)
	return digest
}

const betaSupplierSecret = "fixture-beta-supplier-secret"

type betaSupplierHTTP struct {
	t           *testing.T
	db          *sql.DB
	preset      string
	server      *httptest.Server
	mu          sync.Mutex
	ready       bool
	lease       *time.Time
	version     int64
	billing     string
	token       string
	posts       []betaSupplierPost
	tasks       map[string]string
	loseAck     bool
	catalogHook func(context.Context) error
	entered     chan struct{}
	release     chan struct{}
	releaseOne  sync.Once
}

type betaSupplierPost struct{ key, body string }

func newBetaSupplierHTTP(t *testing.T, db *sql.DB, preset string) *betaSupplierHTTP {
	t.Helper()
	lease := time.Now().UTC().Truncate(time.Second).Add(72 * time.Hour)
	m := &betaSupplierHTTP{t: t, db: db, preset: preset, ready: true, lease: &lease, version: 1, billing: "reserved", token: "fixture-access-" + uuid.NewString(), tasks: map[string]string{}, entered: make(chan struct{}), release: make(chan struct{})}
	m.server = httptest.NewServer(http.HandlerFunc(m.serveHTTP))
	t.Cleanup(func() {
		m.releaseOne.Do(func() { close(m.release) })
		m.server.Close()
	})
	return m
}

func (m *betaSupplierHTTP) serveHTTP(w http.ResponseWriter, r *http.Request) {
	if !assert.Equal(m.t, "Bearer "+betaSupplierSecret, r.Header.Get("Authorization")) {
		w.WriteHeader(http.StatusUnauthorized)
		return
	}
	w.Header().Set("Content-Type", "application/json")
	switch {
	case r.URL.Path == "/catalog":
		m.mu.Lock()
		hook := m.catalogHook
		m.mu.Unlock()
		if hook != nil {
			if err := hook(r.Context()); err != nil {
				m.t.Errorf("mock catalog hook: %v", err)
				w.WriteHeader(http.StatusInternalServerError)
				return
			}
		}
		_, _ = io.WriteString(w, `{"available":100.12345678,"reserved":2.5,"items":[{"service":"refill","plan":"pro20x","price":12.12345678,"price_version":12,"enabled":true,"terms":"fixture-terms-v12"}]}`)
		return
	case r.URL.Path == "/api/customer/refund-studio/v1/me" && m.preset == "1208":
		_, _ = io.WriteString(w, `{"id":"customer-fixture","available":10025,"held":1000,"balance":11025}`)
		return
	case r.URL.Path == "/api/customer/refund-studio/v1/keys" && m.preset == "1208":
		_, _ = io.WriteString(w, `{"items":[{"prefix":"fixture-beta-","scope":"read_write","revoked":false}],"total":1}`)
		return
	case r.URL.Path == "/refills":
		if !assert.Equal(m.t, http.MethodPost, r.Method) {
			w.WriteHeader(http.StatusMethodNotAllowed)
			return
		}
		raw, err := io.ReadAll(io.LimitReader(r.Body, 16385))
		if !assert.NoError(m.t, err) {
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		key := r.Header.Get("Idempotency-Key")
		// The supplier sees an already committed order, admission snapshot and
		// exact reservation. This query would time out if network I/O held locks.
		ctx, cancel := context.WithTimeout(r.Context(), 2*time.Second)
		var body, cipher, budget string
		var snapshotExists, bound, started bool
		err = m.db.QueryRowContext(ctx, `SELECT o.snapshot->>'submission_body',o.connection_cipher,o.budget_state,EXISTS(SELECT 1 FROM account_operations_admission_snapshots a WHERE a.id=o.snapshot->'admission_snapshot'->>'id' AND a.order_id=o.id::text),o.admission_bound_at IS NOT NULL,o.submission_started_at IS NOT NULL FROM account_procurement_orders o WHERE o.snapshot->>'idempotency_key'=$1`, key).Scan(&body, &cipher, &budget, &snapshotExists, &bound, &started)
		cancel()
		if !assert.NoError(m.t, err, "paid HTTP must follow durable local preparation") {
			w.WriteHeader(http.StatusInternalServerError)
			return
		}
		assert.Equal(m.t, body, string(raw))
		assert.NotEmpty(m.t, cipher)
		assert.NotContains(m.t, cipher, betaSupplierSecret)
		assert.Equal(m.t, "reserved", budget)
		assert.True(m.t, snapshotExists)
		assert.True(m.t, bound)
		assert.True(m.t, started)
		m.mu.Lock()
		m.posts = append(m.posts, betaSupplierPost{key, string(raw)})
		if m.tasks[key] == "" {
			m.tasks[key] = "task-1"
		}
		lose := m.loseAck && len(m.posts) == 1
		m.mu.Unlock()
		if lose {
			close(m.entered)
			select {
			case <-m.release:
			case <-r.Context().Done():
				return
			}
			conn, _, err := w.(http.Hijacker).Hijack()
			if assert.NoError(m.t, err) {
				_ = conn.Close()
			}
			return
		}
	case r.URL.Path != "/refills/task-1" && r.URL.Path != "/refills/task-1/delivery":
		m.t.Errorf("unexpected mock supplier endpoint: %s", r.URL.Path)
		w.WriteHeader(http.StatusNotFound)
		return
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	var lease any
	if m.lease != nil {
		lease = m.lease.Unix()
		if m.preset == "558669" {
			lease = m.lease.Format(time.RFC3339)
		}
	}
	if strings.HasSuffix(r.URL.Path, "/delivery") {
		assert.True(m.t, m.ready, "worker must honor result_ready")
		_ = json.NewEncoder(w).Encode(map[string]any{"type": "sub2api-data", "version": 1, "proxies": []any{map[string]any{"host": "supplier.invalid"}}, "accounts": []any{map[string]any{"platform": "openai", "type": "oauth", "expires_at": lease, "concurrency": 999, "priority": 999, "proxy_id": 999, "group_ids": []int64{999}, "extra": map[string]any{"supplier_owned": true}, "credentials": map[string]any{"access_token": m.token, "refresh_token": "fixture-refresh-secret", "email": "fixture@example.test", "expires_at": int64(1999999999), "chatgpt_account_id": "upstream-account-1"}}}})
		return
	}
	status := "queued"
	if m.ready {
		status = "review"
		if m.preset == "1208" {
			status = "succeeded"
		}
	}
	_ = json.NewEncoder(w).Encode(map[string]any{"job": map[string]any{"id": "task-1", "status": status, "service": "refill", "plan": "pro20x", "format": "sub2api", "quantity": 1, "price": json.Number("12.12345678"), "price_version": 12, "result_ready": m.ready, "delivery_version": m.version, "billing_status": m.billing, "entitlement_status": "pending", "email": "fixture@example.test", "expires_at": lease}})
}

func TestBetaOperationsIntegrationSuppliersAdmissionAndFallback(t *testing.T) {
	for _, preset := range []string{"1208", "558669"} {
		t.Run(preset, func(t *testing.T) {
			f := newBetaOperationsFixture(t)
			mock := newBetaSupplierHTTP(t, f.db, preset)
			channel := f.channel(mock)
			identity, err := f.suppliers.Identity(f.ctx, channel.ID)
			require.NoError(t, err)
			if preset == "1208" {
				require.Equal(t, "100.25", identity.Available.String())
			} else {
				require.Equal(t, "100.12345678", identity.Available.String())
				require.False(t, identity.Supported)
			}
			cfg, err := f.operations.GetConfig(f.ctx)
			require.NoError(t, err)
			require.False(t, cfg.ObservationEnabled)
			require.False(t, cfg.HealthEnabled)
			require.False(t, cfg.RequestFallback.Enabled)
			procurement, err := f.worker.Config(f.ctx)
			require.NoError(t, err)
			require.False(t, procurement.PurchasingEnabled)
			require.False(t, procurement.AutomationEnabled)
			input := f.purchaseInput(channel)
			_, err = f.worker.Purchase(f.ctx, input)
			require.ErrorIs(t, err, service.ErrProcurementDisabled)
			f.purchasing(true)
			order, err := f.worker.Purchase(f.ctx, input)
			require.NoError(t, err)
			again, err := f.worker.Purchase(f.ctx, input)
			require.NoError(t, err)
			require.Equal(t, order.ID, again.ID)
			var snapshot service.AdmissionSnapshot
			require.NoError(t, json.Unmarshal(order.AdmissionSnapshot, &snapshot))
			require.Equal(t, 7, snapshot.Concurrency)
			require.Equal(t, 11, snapshot.Priority)
			require.Equal(t, []int64{f.group}, snapshot.GroupIDs)
			require.Equal(t, &f.proxy, snapshot.ProxyID)
			require.True(t, snapshot.RequireVerification)
			f.defaults.Revision += "-changed"
			f.defaults.OAuth[0].Concurrency, f.defaults.OAuth[0].Priority = 99, 98
			f.defaults.OAuth[0].ProxyID, f.defaults.OAuth[0].WSMode = &f.otherProxy, "passthrough"
			f.saveDefaults()
			order = f.poll(order.ID)
			require.Equal(t, "pending_admission", order.AdmissionStatus)
			require.True(t, order.DemandBlocking)
			require.Positive(t, order.AccountID)
			a := f.account(order.AccountID)
			require.False(t, a.IsSchedulable(), "a downloaded account stays quarantined")
			require.Equal(t, 7, a.Concurrency)
			require.Equal(t, 11, a.Priority)
			require.Equal(t, &f.proxy, a.ProxyID)
			require.Equal(t, []int64{f.group}, a.GroupIDs)
			require.Equal(t, "off", a.Extra["openai_oauth_responses_websockets_v2_mode"])
			require.NotContains(t, a.Extra, "supplier_owned")
			require.Equal(t, "1999999999", a.Credentials["expires_at"], "numeric supplier token expiry survives the operations adapter")
			require.WithinDuration(t, *mock.lease, *a.ExpiresAt, time.Microsecond)
			require.NotEqual(t, time.Unix(1999999999, 0), *a.ExpiresAt)
			f.purchasing(false)
			order = f.poll(order.ID)
			require.Equal(t, "pending_admission", order.AdmissionStatus)
			require.True(t, order.DemandBlocking)
			f.assertOneImport(order)
			require.False(t, f.operations.ObservationEnabled())
			require.NoError(t, f.operations.RecordOutcome(f.ctx, service.AccountOperationsOutcome{AttemptID: "default-off-error", AccountID: order.AccountID, Terminal: true, ErrorClass: "account_auth"}))
			var disabledObservations int
			require.NoError(t, f.db.QueryRow(`SELECT count(*) FROM account_operations_outcomes WHERE account_id=$1`, order.AccountID).Scan(&disabledObservations))
			require.Zero(t, disabledObservations, "default-off operations must not record ordinary gateway outcomes")
			f.admit(order.AccountID)
			order = f.poll(order.ID)
			require.Equal(t, "admitted", order.AdmissionStatus)
			require.False(t, order.DemandBlocking)
			require.Equal(t, "reserved", order.BudgetState, "admission does not invent a charge")

			// A later credential version cannot reapply even the original template
			// over human edits, and cannot extend the original real lease.
			_, err = f.db.Exec(`UPDATE accounts SET concurrency=19,priority=83,proxy_id=$2,extra=extra||'{"operator_note":"retain-me","openai_oauth_responses_websockets_v2_mode":"http_bridge"}'::jsonb WHERE id=$1`, order.AccountID, f.otherProxy)
			require.NoError(t, err)
			mustBindAccountToGroup(t, integrationEntClient, order.AccountID, f.otherGroup, 83)
			originalLease := *a.ExpiresAt
			newLease := originalLease.Add(10 * 24 * time.Hour)
			mock.mu.Lock()
			mock.version, mock.lease, mock.billing, mock.token = 2, &newLease, "consumed", "fixture-new-access-"+uuid.NewString()
			newToken := mock.token
			mock.mu.Unlock()
			order = f.poll(order.ID)
			require.Equal(t, int64(2), order.AppliedVersion)
			require.Equal(t, "admitted", order.AdmissionStatus)
			require.Equal(t, "spent", order.BudgetState)
			a = f.account(order.AccountID)
			require.Equal(t, newToken, a.Credentials["access_token"])
			require.Equal(t, 19, a.Concurrency)
			require.Equal(t, 83, a.Priority)
			require.Equal(t, &f.otherProxy, a.ProxyID)
			require.ElementsMatch(t, []int64{f.group, f.otherGroup}, a.GroupIDs)
			require.Equal(t, "retain-me", a.Extra["operator_note"])
			require.Equal(t, "http_bridge", a.Extra["openai_oauth_responses_websockets_v2_mode"])
			require.WithinDuration(t, originalLease, *a.ExpiresAt, time.Microsecond)
			f.assertOneImport(f.poll(order.ID))
			f.assertNoSecretProjection(channel, order, newToken)
			f.assertHealthFallbackIndependent(order.AccountID)
		})
	}
}

func (f *betaOperationsFixture) assertNoSecretProjection(channel *service.AccountSupplier, order *service.AccountProcurementOrder, token string) {
	f.t.Helper()
	listed, err := f.suppliers.List(f.ctx)
	require.NoError(f.t, err)
	orders, err := f.worker.Orders(f.ctx, service.ProcurementOrderQuery{ChannelID: channel.ID})
	require.NoError(f.t, err)
	events, err := f.operations.Events(f.ctx, 0, 200)
	require.NoError(f.t, err)
	public, err := json.Marshal([]any{listed, orders, events})
	require.NoError(f.t, err)
	for _, secret := range []string{betaSupplierSecret, token, "fixture-refresh-secret", channel.KeyCipher, order.ChannelSnapshotCipher} {
		require.NotEmpty(f.t, secret)
		require.NotContains(f.t, string(public), secret)
	}
	var plain, cipher string
	require.NoError(f.t, f.db.QueryRow(`SELECT credentials::text,credentials_cipher FROM accounts WHERE id=$1`, order.AccountID).Scan(&plain, &cipher))
	require.NotContains(f.t, plain, token)
	require.NotContains(f.t, plain, "fixture-refresh-secret")
	require.NotEmpty(f.t, cipher)
	var audit string
	require.NoError(f.t, f.db.QueryRow(`SELECT COALESCE(jsonb_agg(detail),'[]')::text FROM account_procurement_events WHERE order_id=$1`, order.ID).Scan(&audit))
	require.NotContains(f.t, audit, token)
	require.NotContains(f.t, audit, betaSupplierSecret)
}

func (f *betaOperationsFixture) assertHealthFallbackIndependent(accountID int64) {
	f.t.Helper()
	fallback := mustCreateAccount(f.t, integrationEntClient, &service.Account{Name: f.prefix + "-fallback", Platform: service.PlatformOpenAI, Type: service.AccountTypeAPIKey, Credentials: map[string]any{"api_key": "fixture-fallback-key", "model_mapping": map[string]any{"gpt-beta": "gpt-beta"}}})
	f.accountIDs = append(f.accountIDs, fallback.ID)
	mustBindAccountToGroup(f.t, integrationEntClient, fallback.ID, f.group, 100)
	_, err := f.db.Exec(`UPDATE accounts SET schedulable=false WHERE id=$1`, fallback.ID)
	require.NoError(f.t, err)
	cfg, err := f.operations.GetConfig(f.ctx)
	require.NoError(f.t, err)
	cfg.HealthEnabled, cfg.ObservationEnabled = true, true
	cfg.Rules = []service.AccountHealthRule{{ID: "beta-auth", Mode: "consecutive", Threshold: 2, WindowSeconds: 60, CooldownSeconds: 30, GroupIDs: []int64{f.group}, ErrorClasses: []string{"account_auth"}}}
	cfg.RequestFallback = service.AccountRequestFallbackConfig{Enabled: true, Targets: []service.AccountRequestFallbackTarget{{GroupID: f.group, AccountID: fallback.ID, Models: []string{"gpt-beta"}, Protocols: []string{"responses"}}}}
	_, err = f.operations.SaveConfig(f.ctx, cfg)
	require.NoError(f.t, err)
	var eventID int64
	require.NoError(f.t, f.db.QueryRow(`SELECT max(id) FROM account_operations_events WHERE kind='configuration_changed'`).Scan(&eventID))
	f.configEvent = append(f.configEvent, eventID)
	record := func(attempt, protocol string, success bool) {
		now := time.Now().UTC()
		require.NoError(f.t, f.operations.RecordOutcome(f.ctx, service.AccountOperationsOutcome{AccountID: accountID, GroupID: f.group, AttemptID: attempt, StartedAt: now, CompletedAt: now, Terminal: true, Success: success, ErrorClass: "account_auth", Protocol: protocol, Model: "gpt-beta"}))
	}
	record("healthy-after-refresh", "http", true)
	rule, err := f.worker.SaveRule(f.ctx, service.AccountProcurementRule{Name: f.prefix + "-reserve", GroupID: f.group, ReserveTarget: 1, ForecastHours: 24, MaxInFlight: 1, ChannelID: f.channelIDs[0], Plan: "pro20x", MaxUnitPrice: decimal.NewFromInt(20), AdmissionOverrides: f.overrides()})
	require.NoError(f.t, err)
	f.ruleIDs = append(f.ruleIDs, rule.ID)
	forecast, err := f.worker.Forecast(f.ctx, *rule)
	require.NoError(f.t, err)
	require.True(f.t, forecast.Known)
	require.Equal(f.t, 1, forecast.FutureReserve)
	require.Zero(f.t, forecast.Deficit)
	require.False(f.t, f.account(fallback.ID).Schedulable)
	originalLease := f.account(accountID).ExpiresAt
	_, err = f.db.Exec(`UPDATE accounts SET expires_at=NOW()+INTERVAL '1 hour' WHERE id=$1`, accountID)
	require.NoError(f.t, err)
	require.True(f.t, f.account(accountID).IsSchedulable(), "near expiry can still serve the current request")
	forecast, err = f.worker.Forecast(f.ctx, *rule)
	require.NoError(f.t, err)
	require.True(f.t, forecast.Known)
	require.Zero(f.t, forecast.FutureReserve, "the future window belongs to procurement")
	require.Equal(f.t, 1, forecast.Deficit)
	_, err = f.db.Exec(`UPDATE accounts SET expires_at=$2 WHERE id=$1`, accountID, originalLease)
	require.NoError(f.t, err)
	record("same-terminal", "http", false)
	record("same-terminal", "sse", false)
	require.True(f.t, f.account(accountID).IsSchedulable(), "duplicate terminal reports count once")
	record("second-terminal", "ws", false)
	require.False(f.t, f.account(accountID).IsSchedulable())
	require.True(f.t, f.account(fallback.ID).Schedulable)
	snapshot, err := f.operations.Snapshot(f.ctx, []int64{f.group})
	require.NoError(f.t, err)
	require.True(f.t, snapshot.Known)
	require.Len(f.t, snapshot.Accounts, 1, "API fallback is not OAuth reserve")
	require.Equal(f.t, accountID, snapshot.Accounts[0].AccountID)
	require.Equal(f.t, "paused", snapshot.Accounts[0].Health)
	require.Len(f.t, snapshot.Fallback, 1)
	require.Equal(f.t, "active", snapshot.Fallback[0].State)
	forecast, err = f.worker.Forecast(f.ctx, *rule)
	require.NoError(f.t, err)
	require.True(f.t, forecast.Known)
	require.Zero(f.t, forecast.FutureReserve)
	require.Equal(f.t, 1, forecast.Deficit, "request fallback never removes procurement demand")
	procurement, err := f.worker.Config(f.ctx)
	require.NoError(f.t, err)
	require.False(f.t, procurement.PurchasingEnabled)
	require.False(f.t, procurement.AutomationEnabled)
}

func TestBetaOperationsIntegrationUnknownLeaseAndLateDelivery(t *testing.T) {
	f := newBetaOperationsFixture(t)
	native := newBetaNativeResources(t, f, false)
	mock := newBetaSupplierHTTP(t, f.db, "558669")
	mock.lease = nil
	channel := f.channel(mock)
	order := f.purchase(channel)
	order = f.poll(order.ID)
	require.Equal(t, "manual_review", order.AdmissionStatus)
	require.Equal(t, "real_lease_unknown", order.ErrorCode)
	require.Nil(t, order.LeaseExpiresAt, "a numeric token expiry is not the actual lease")
	require.Zero(t, order.AccountID)
	require.True(t, order.DemandBlocking)
	require.Equal(t, "reserved", order.BudgetState)
	require.Empty(t, native.leases(), "unknown lease cannot allocate an address before admission")
	require.NoError(t, f.worker.Unblock(f.ctx, order.ID))
	order = f.order(order.ID)
	require.False(t, order.DemandBlocking)
	require.NotNil(t, order.UnblockedAt)
	require.False(t, order.PollStopped)
	require.Equal(t, "reserved", order.BudgetState)
	f.purchasing(false)
	lease := time.Now().UTC().Truncate(time.Second).Add(48 * time.Hour)
	mock.mu.Lock()
	mock.lease = &lease
	mock.mu.Unlock()
	order = f.poll(order.ID)
	require.Equal(t, "pending_admission", order.AdmissionStatus)
	require.Positive(t, order.AccountID)
	require.False(t, order.DemandBlocking, "late delivery cannot reverse a manual unblock")
	require.False(t, f.account(order.AccountID).IsSchedulable())
	f.admit(order.AccountID)
	order = f.poll(order.ID)
	require.Equal(t, "admitted", order.AdmissionStatus)
	f.assertOneImport(f.poll(order.ID))
	require.Len(t, native.leases(), 1, "late delivery and its retries share one address")
	budgets, err := f.worker.Budgets(f.ctx)
	require.NoError(t, err)
	found := false
	for _, budget := range budgets {
		if budget.WalletKey == channel.WalletKey {
			found = true
			require.True(t, budget.Reserved.Equal(order.Price))
			require.True(t, budget.Spent.IsZero())
		}
	}
	require.True(t, found)
}

func TestBetaOperationsIntegrationTwoWorkersLostAcknowledgement(t *testing.T) {
	f := newBetaOperationsFixture(t)
	mock := newBetaSupplierHTTP(t, f.db, "558669")
	mock.loseAck, mock.ready = true, false
	channel := f.channel(mock)
	order := f.purchase(channel)
	worker2 := service.NewAccountProcurementService(NewAccountProcurementRepository(f.db), f.suppliers, f.adapter)
	first := make(chan error, 1)
	go func() { first <- f.worker.RunOnce(f.ctx) }()
	select {
	case <-mock.entered:
	case <-time.After(5 * time.Second):
		t.Fatal("first worker did not reach mock supplier")
	}
	second := make(chan error, 1)
	go func() { second <- worker2.RunOnce(f.ctx) }()
	select {
	case err := <-second:
		require.NoError(t, err)
	case <-time.After(3 * time.Second):
		t.Fatal("second worker blocked behind supplier I/O instead of respecting the durable lease")
	}
	// The wallet is independently writable while the supplier withholds its ack.
	ctx, cancel := context.WithTimeout(f.ctx, 2*time.Second)
	_, err := f.db.ExecContext(ctx, `UPDATE account_procurement_wallets SET observed_at=observed_at WHERE wallet_key=$1`, channel.WalletKey)
	cancel()
	require.NoError(t, err, "no wallet lock may span supplier HTTP")
	mock.releaseOne.Do(func() { close(mock.release) })
	select {
	case err := <-first:
		require.NoError(t, err)
	case <-time.After(5 * time.Second):
		t.Fatal("lost response was not persisted")
	}
	order = f.order(order.ID)
	require.Empty(t, order.SupplierOrderID)
	require.Equal(t, "connection_uncertain", order.ErrorCode)
	require.Equal(t, "reserved", order.BudgetState)
	require.True(t, order.DemandBlocking)
	require.True(t, order.NextPollAt.After(time.Now().Add(15*time.Second)), "retry delay is persisted after the response")
	f.purchasing(false)
	f.due(order.ID)
	stale, err := f.orders.ClaimOrder(f.ctx, "crashed-beta-worker", 90*time.Second)
	require.NoError(t, err)
	require.NotNil(t, stale)
	_, err = f.db.Exec(`UPDATE account_procurement_orders SET lease_until=NOW()-INTERVAL '1 second' WHERE id=$1`, order.ID)
	require.NoError(t, err)
	require.NoError(t, worker2.RunOnce(f.ctx))
	order = f.order(order.ID)
	require.Equal(t, "task-1", order.SupplierOrderID)
	require.Equal(t, "queued", order.SupplierStatus)
	require.Equal(t, "reserved", order.BudgetState)
	stale.SupplierOrderID, stale.BudgetState = "wrong-task", "released"
	require.ErrorIs(t, f.orders.SaveClaim(f.ctx, stale), service.ErrProcurementLease, "a crashed worker cannot overwrite its successor")
	mock.mu.Lock()
	posts := append([]betaSupplierPost(nil), mock.posts...)
	remoteTasks := len(mock.tasks)
	mock.ready = true
	mock.mu.Unlock()
	require.Len(t, posts, 2)
	require.Equal(t, posts[0], posts[1], "lost-ack retry uses the original body and idempotency key")
	require.Equal(t, 1, remoteTasks)
	var localOrders int
	require.NoError(t, f.db.QueryRow(`SELECT count(*) FROM account_procurement_orders WHERE channel_id=$1`, channel.ID).Scan(&localOrders))
	require.Equal(t, 1, localOrders)
	order = f.poll(order.ID)
	require.Equal(t, "pending_admission", order.AdmissionStatus)
	require.True(t, order.DemandBlocking)
	f.admit(order.AccountID)
	order = f.poll(order.ID)
	require.Equal(t, "admitted", order.AdmissionStatus)
	f.assertOneImport(order)
}

func TestBetaOperationsIntegrationAutomaticAdmission(t *testing.T) {
	f := newBetaOperationsFixture(t)
	mock := newBetaSupplierHTTP(t, f.db, "558669")
	channel := f.channel(mock)
	order := f.purchase(channel)
	f.defaults.Revision += "-new-model"
	f.defaults.Admission.Model = "different-default-model"
	f.saveDefaults()
	order = f.poll(order.ID)
	require.Equal(t, "pending_admission", order.AdmissionStatus)
	require.True(t, order.DemandBlocking)
	a := f.account(order.AccountID)
	require.False(t, a.IsSchedulable())
	// The admission model stays frozen, but an operator may change the account's
	// current exit before verification. That exit must stay stable during a job.
	a.ProxyID = &f.otherProxy
	require.NoError(t, f.accounts.Update(f.ctx, a))
	repo := NewAccountOperationsRepository(f.db, f.accounts)
	jobs := repo.(service.AccountAdmissionProbeRepository)
	replica := NewAccountOperationsRepository(f.db, f.accounts).(service.AccountAdmissionProbeRepository)
	require.NoError(t, repo.MarkDegraded(f.ctx))
	cfg, err := repo.GetConfig(f.ctx)
	require.NoError(t, err)
	require.Positive(t, cfg.EvidenceEpoch)
	require.False(t, cfg.ObservationEnabled)
	require.False(t, cfg.HealthEnabled)
	f.purchasing(false)
	first, err := jobs.ClaimAccountAdmissionProbe(f.ctx, "beta-admission-first")
	require.NoError(t, err)
	require.NotNil(t, first)
	require.Equal(t, order.AccountID, first.AccountID)
	require.Equal(t, "gpt-beta", first.Model)
	busy, err := replica.ClaimAccountAdmissionProbe(f.ctx, "beta-admission-second")
	require.NoError(t, err)
	require.Nil(t, busy)
	_, err = f.db.Exec(`UPDATE proxies SET port=port+1,updated_at=clock_timestamp() WHERE id=$1`, f.otherProxy)
	require.NoError(t, err)
	require.NoError(t, jobs.CompleteAccountAdmissionProbe(f.ctx, first, "passed"))
	var outcome string
	require.NoError(t, f.db.QueryRow(`SELECT outcome FROM account_operations_admission_probes WHERE account_id=$1`, order.AccountID).Scan(&outcome))
	require.Equal(t, "stale", outcome, "an answer from a changed exit cannot admit the account")
	require.False(t, f.account(order.AccountID).IsSchedulable())
	order = f.poll(order.ID)
	require.True(t, order.DemandBlocking)
	_, err = f.db.Exec(`UPDATE account_operations_admission_probes SET next_probe_at=clock_timestamp()-INTERVAL '1 second' WHERE account_id=$1`, order.AccountID)
	require.NoError(t, err)
	current, err := replica.ClaimAccountAdmissionProbe(f.ctx, "beta-admission-second")
	require.NoError(t, err)
	require.NotNil(t, current)
	require.Greater(t, current.Fence, first.Fence)
	require.NotEqual(t, current.Identity, first.Identity)
	require.Equal(t, "gpt-beta", current.Model)
	require.ErrorIs(t, jobs.CompleteAccountAdmissionProbe(f.ctx, first, "passed"), service.ErrAccountOperationsConflict)
	// A failure after observation loss is still authoritative negative evidence,
	// even while the health row awaits a successful baseline in the new epoch.
	now := time.Now().UTC()
	require.NoError(t, f.operations.RecordOutcome(f.ctx, service.AccountOperationsOutcome{AttemptID: uuid.NewString(), AccountID: order.AccountID, GroupID: f.group, StartedAt: now, CompletedAt: now, Terminal: true, VerifiedProbe: true, ErrorClass: "probe_failed"}))
	require.NoError(t, replica.CompleteAccountAdmissionProbe(f.ctx, current, "passed"))
	require.NoError(t, f.db.QueryRow(`SELECT outcome FROM account_operations_admission_probes WHERE account_id=$1`, order.AccountID).Scan(&outcome))
	require.Equal(t, "stale", outcome, "a newer failure must block admission even before health evidence is reestablished")
	require.False(t, f.account(order.AccountID).IsSchedulable())
	_, err = f.db.Exec(`UPDATE account_operations_admission_probes SET next_probe_at=clock_timestamp()-INTERVAL '1 second' WHERE account_id=$1`, order.AccountID)
	require.NoError(t, err)
	current, err = replica.ClaimAccountAdmissionProbe(f.ctx, "beta-admission-third")
	require.NoError(t, err)
	require.NotNil(t, current)
	// Worker-focused tests validate strict answers. This integration exercises
	// only the fenced SQL commit of that result, without calling any model.
	require.NoError(t, replica.CompleteAccountAdmissionProbe(f.ctx, current, "passed"))
	a = f.account(order.AccountID)
	require.True(t, a.IsSchedulable())
	require.Equal(t, &f.otherProxy, a.ProxyID)
	require.NotContains(t, a.Extra, service.AccountOperationsAdmissionKey)
	var evidenceEpoch, verifiedEpoch int64
	var baseline sql.NullTime
	require.NoError(t, f.db.QueryRow(`SELECT evidence_epoch,verified_epoch,counter_epoch_started_at FROM account_operations_health WHERE account_id=$1`, order.AccountID).Scan(&evidenceEpoch, &verifiedEpoch, &baseline))
	require.Equal(t, cfg.EvidenceEpoch, evidenceEpoch, "automatic admission must establish the current health evidence epoch")
	require.Equal(t, cfg.EvidenceEpoch, verifiedEpoch)
	require.True(t, baseline.Valid)
	order = f.poll(order.ID)
	require.Equal(t, "admitted", order.AdmissionStatus)
	require.False(t, order.DemandBlocking)
	f.assertOneImport(order)
	snapshot, err := f.operations.Snapshot(f.ctx, []int64{f.group})
	require.NoError(t, err)
	require.True(t, snapshot.Known)
	require.Len(t, snapshot.Accounts, 1)
	require.Equal(t, "healthy", snapshot.Accounts[0].Health)
	cfg.HealthEnabled, cfg.ObservationEnabled = true, true
	cfg.Rules = []service.AccountHealthRule{{ID: "post-admission", Mode: "consecutive", Threshold: 1, WindowSeconds: 60, CooldownSeconds: 30, GroupIDs: []int64{f.group}, ErrorClasses: []string{"account_auth"}}}
	_, err = f.operations.SaveConfig(f.ctx, cfg)
	require.NoError(t, err)
	var eventID int64
	require.NoError(t, f.db.QueryRow(`SELECT max(id) FROM account_operations_events WHERE kind='configuration_changed'`).Scan(&eventID))
	f.configEvent = append(f.configEvent, eventID)
	now = time.Now().UTC()
	require.NoError(t, f.operations.RecordOutcome(f.ctx, service.AccountOperationsOutcome{AttemptID: uuid.NewString(), AccountID: order.AccountID, GroupID: f.group, StartedAt: now, CompletedAt: now, Terminal: true, ErrorClass: "account_auth"}))
	require.False(t, f.account(order.AccountID).IsSchedulable(), "the first post-admission error must count against the restored baseline")
}

func betaOperationsReplica(t *testing.T, f *betaOperationsFixture, name string) *service.AccountOperationsService {
	t.Helper()
	u, err := url.Parse(integrationDSN)
	require.NoError(t, err)
	query := u.Query()
	query.Set("application_name", name)
	query.Set("statement_timeout", "8000")
	query.Set("lock_timeout", "5000")
	u.RawQuery = query.Encode()
	db, err := sql.Open("postgres", u.String())
	require.NoError(t, err)
	db.SetMaxOpenConns(2)
	t.Cleanup(func() { assert.NoError(t, db.Close()) })
	require.NoError(t, db.PingContext(f.ctx))
	return service.NewAccountOperationsService(NewAccountOperationsRepository(db, f.accounts), f.settings, nil, nil)
}

// Read all committed projections in one SQL snapshot. Each fixture group has
// freshly verified OAuth accounts and threshold=1, so an owned pause is the only
// changing availability condition during this test. No production health
// predicate is reimplemented here.
func betaCommittedFallbackInvariant(ctx context.Context, db *sql.DB, groups []int64, fallback int64) error {
	var invalid pq.Int64Array
	err := db.QueryRowContext(ctx, `WITH visible AS (
 SELECT g.id,
  EXISTS(SELECT 1 FROM account_groups ag JOIN accounts o ON o.id=ag.account_id
   WHERE ag.group_id=g.id AND o.type='oauth' AND o.schedulable
   AND NOT(o.extra ? 'account_operations_pause')) AS oauth_available,
  EXISTS(SELECT 1 FROM account_operations_fallback_demands d
   WHERE d.group_id=g.id AND d.account_id=a.id AND d.state='active') AS demanded,
  EXISTS(SELECT 1 FROM jsonb_array_elements(COALESCE(a.extra->'account_operations_fallback'->'scopes','[]'::jsonb)) s
   WHERE (s->>'group_id')::bigint=g.id) AS projected,
  a.schedulable AS fallback_enabled
 FROM groups g CROSS JOIN accounts a WHERE g.id=ANY($1) AND a.id=$2
 ) SELECT COALESCE(array_agg(id),'{}'::bigint[]) FROM visible
 WHERE oauth_available=demanded OR projected IS DISTINCT FROM demanded
 OR (demanded AND NOT fallback_enabled)
 OR (fallback_enabled AND NOT EXISTS(SELECT 1 FROM visible WHERE demanded))`, pq.Array(groups), fallback).Scan(&invalid)
	if err != nil {
		return err
	}
	if len(invalid) > 0 {
		return fmt.Errorf("non-atomic OAuth pause/fallback projection for groups %v", []int64(invalid))
	}
	return nil
}

func betaObserveFallbackInvariant(t *testing.T, f *betaOperationsFixture, groups []int64, fallback int64) func() (int, error) {
	t.Helper()
	ctx, cancel := context.WithCancel(f.ctx)
	done := make(chan struct{})
	ready := make(chan struct{})
	var samples int
	var observed error
	go func() {
		defer close(done)
		ticker := time.NewTicker(time.Millisecond)
		defer ticker.Stop()
		for {
			err := betaCommittedFallbackInvariant(ctx, f.db, groups, fallback)
			if err != nil && ctx.Err() == nil {
				observed = err
			}
			samples++
			if samples == 1 {
				close(ready)
			}
			if observed != nil {
				return
			}
			select {
			case <-ticker.C:
			case <-ctx.Done():
				return
			}
		}
	}()
	t.Cleanup(func() { cancel(); <-done })
	<-ready
	return func() (int, error) {
		cancel()
		<-done
		return samples, observed
	}
}

func TestBetaOperationsIntegrationConcurrentPauseSharedFallback(t *testing.T) {
	for _, fallbackFirst := range []bool{true, false} {
		name := "fallback_after_oauth"
		if fallbackFirst {
			name = "fallback_before_oauth"
		}
		t.Run(name, func(t *testing.T) {
			f := newBetaOperationsFixture(t)
			joint := mustCreateGroup(t, integrationEntClient, &service.Group{Name: f.prefix + "-joint", Platform: service.PlatformOpenAI}).ID
			unaffected := mustCreateGroup(t, integrationEntClient, &service.Group{Name: f.prefix + "-healthy", Platform: service.PlatformOpenAI}).ID
			f.extraGroups = append(f.extraGroups, joint, unaffected)
			groups := []int64{f.group, f.otherGroup, joint, unaffected}
			create := func(kind string, assigned []int64) int64 {
				credentials := map[string]any{"access_token": "fixture-stress-" + uuid.NewString()}
				if kind == service.AccountTypeAPIKey {
					credentials = map[string]any{"api_key": "fixture-shared-fallback", "model_mapping": map[string]any{"gpt-beta": "gpt-beta"}}
				}
				a := mustCreateAccount(t, integrationEntClient, &service.Account{Name: f.prefix + "-" + kind + uuid.NewString(), Platform: service.PlatformOpenAI, Type: kind, Credentials: credentials})
				f.accountIDs = append(f.accountIDs, a.ID)
				for _, group := range assigned {
					mustBindAccountToGroup(t, integrationEntClient, a.ID, group, 50)
				}
				if kind == service.AccountTypeAPIKey {
					_, err := f.db.Exec(`UPDATE accounts SET schedulable=false WHERE id=$1`, a.ID)
					require.NoError(t, err)
				}
				return a.ID
			}
			var fallback int64
			if fallbackFirst {
				fallback = create(service.AccountTypeAPIKey, groups)
			}
			oauth1 := create(service.AccountTypeOAuth, []int64{f.group, joint})
			oauth2 := create(service.AccountTypeOAuth, []int64{f.otherGroup, joint})
			healthy := create(service.AccountTypeOAuth, []int64{unaffected})
			if !fallbackFirst {
				fallback = create(service.AccountTypeAPIKey, groups)
			}
			app1, app2 := "beta-ops-"+uuid.NewString(), "beta-ops-"+uuid.NewString()
			replica1, replica2 := betaOperationsReplica(t, f, app1), betaOperationsReplica(t, f, app2)
			cfg, err := replica1.GetConfig(f.ctx)
			require.NoError(t, err)
			cfg.HealthEnabled, cfg.ObservationEnabled, cfg.RequestFallback.Enabled = true, true, true
			cfg.Rules = []service.AccountHealthRule{{ID: "parallel-last", Mode: "consecutive", Threshold: 1, WindowSeconds: 60, CooldownSeconds: 1, GroupIDs: groups, ErrorClasses: []string{"account_auth"}}}
			for _, group := range groups {
				cfg.RequestFallback.Targets = append(cfg.RequestFallback.Targets, service.AccountRequestFallbackTarget{GroupID: group, AccountID: fallback, Models: []string{"gpt-beta"}, Protocols: []string{"responses"}})
			}
			_, err = replica1.SaveConfig(f.ctx, cfg)
			require.NoError(t, err)
			var configEvent int64
			require.NoError(t, f.db.QueryRow(`SELECT max(id) FROM account_operations_events WHERE kind='configuration_changed'`).Scan(&configEvent))
			f.configEvent = append(f.configEvent, configEvent)
			record := func(ctx context.Context, replica *service.AccountOperationsService, id int64, success, verified bool) error {
				now := time.Now().UTC()
				return replica.RecordOutcome(ctx, service.AccountOperationsOutcome{AttemptID: uuid.NewString(), AccountID: id, StartedAt: now, CompletedAt: now, Terminal: true, Success: success, VerifiedProbe: verified, ErrorClass: "account_auth", Protocol: "responses", Model: "gpt-beta"})
			}
			for _, id := range []int64{oauth1, oauth2, healthy} {
				require.NoError(t, record(f.ctx, replica1, id, true, true))
			}
			require.NoError(t, betaCommittedFallbackInvariant(f.ctx, f.db, groups, fallback))
			stopObserver := betaObserveFallbackInvariant(t, f, groups, fallback)
			const rounds = 4
			for round := range rounds {
				// Read the disabled account before concurrent activation. The admin
				// settings path must preserve a newer scheduling value and markers.
				staleSettings := f.account(fallback)
				require.False(t, staleSettings.Schedulable)
				phase, cancel := context.WithTimeout(f.ctx, 10*time.Second)
				ordered := []int64{fallback, oauth1, oauth2}
				slices.Sort(ordered)
				bulk, err := f.db.BeginTx(phase, nil)
				require.NoError(t, err)
				_, err = bulk.ExecContext(phase, `SELECT id FROM accounts WHERE id=$1 FOR UPDATE`, ordered[0])
				require.NoError(t, err)
				t.Cleanup(func() { _ = bulk.Rollback(); cancel() })
				first, second := make(chan error, 1), make(chan error, 1)
				go func() { first <- record(phase, replica1, oauth1, false, false) }()
				// Deterministic reproduction of the former FK key-share inversion:
				// an ordered bulk edit owns the first account, operations waits for
				// it, then bulk asks for the later accounts before committing.
				require.Eventually(t, func() bool {
					var waiting bool
					err := f.db.QueryRowContext(phase, `SELECT EXISTS(SELECT 1 FROM pg_stat_activity WHERE application_name=$1 AND wait_event_type='Lock')`, app1).Scan(&waiting)
					return err == nil && waiting
				}, 2*time.Second, 5*time.Millisecond, "first replica must contend on the held account lock")
				go func() { second <- record(phase, replica2, oauth2, false, false) }()
				_, err = bulk.ExecContext(phase, `SELECT id FROM accounts WHERE id=ANY($1) ORDER BY id FOR UPDATE`, pq.Array(ordered[1:]))
				require.NoError(t, err, "ordered bulk locks and coordinated pause must not invert")
				_, err = bulk.ExecContext(phase, `UPDATE accounts SET notes='beta ordered bulk fixture' WHERE id=ANY($1)`, pq.Array(ordered))
				require.NoError(t, err)
				require.NoError(t, bulk.Commit())
				require.NoError(t, <-first, "first concurrent pause, round %d", round)
				require.NoError(t, <-second, "second concurrent pause, round %d", round)
				cancel()
				require.NoError(t, betaCommittedFallbackInvariant(f.ctx, f.db, groups, fallback))
				require.False(t, f.account(oauth1).IsSchedulable())
				require.False(t, f.account(oauth2).IsSchedulable())
				shared := f.account(fallback)
				require.True(t, shared.Schedulable)
				for _, group := range []int64{f.group, f.otherGroup, joint} {
					require.True(t, service.AccountOperationsFallbackEligible(shared, &group, "gpt-beta", "responses"))
				}
				require.False(t, service.AccountOperationsFallbackEligible(shared, &unaffected, "gpt-beta", "responses"))
				require.False(t, service.AccountOperationsFallbackEligible(shared, &f.group, "other-model", "responses"))
				require.False(t, service.AccountOperationsFallbackEligible(shared, &f.group, "gpt-beta", "chat_completions"))
				require.False(t, service.AccountOperationsFallbackEligible(shared, nil, "gpt-beta", "responses"))

				staleSettings.Name = fmt.Sprintf("%s-settings-%d", f.prefix, round)
				staleSettings.Extra["unrelated_setting"] = round
				require.NoError(t, f.accounts.Update(accounttimer.WithPreservedSchedulable(f.ctx), staleSettings))
				shared = f.account(fallback)
				require.True(t, shared.Schedulable)
				require.Equal(t, "account_operations", shared.Extra[service.AccountOperationsFallbackKey].(map[string]any)["owner"])
				// Also exercise the ordinary whole-row write of an already-enabled
				// account, which includes schedulable=true without manual intent.
				shared.Priority++
				require.NoError(t, f.accounts.Update(f.ctx, shared))
				var overrides int
				require.NoError(t, f.db.QueryRow(`SELECT count(*) FROM account_operations_fallback_overrides WHERE account_id=$1`, fallback).Scan(&overrides))
				require.Zero(t, overrides, "unrelated full updates must not transfer fallback ownership")
				require.NoError(t, betaCommittedFallbackInvariant(f.ctx, f.db, groups, fallback))

				// Advance cooldown only; all health evidence and recovery still go
				// through the real coordinator, including fresh verified probes.
				_, err = f.db.Exec(`UPDATE account_operations_health SET pause_until=NOW()-INTERVAL '1 second' WHERE account_id=ANY($1)`, pq.Array([]int64{oauth1, oauth2}))
				require.NoError(t, err)
				for i, id := range []int64{oauth1, oauth2} {
					var token string
					require.NoError(t, f.db.QueryRow(`SELECT pause_token FROM account_operations_health WHERE account_id=$1`, id).Scan(&token))
					recovery := service.AccountOperationsRecovery{Confirm: true, PauseToken: token}
					require.NoError(t, record(f.ctx, replica2, id, true, false))
					require.ErrorIs(t, replica1.Recover(f.ctx, id, recovery), service.ErrAccountOperationsInvalid, "ordinary in-flight completion cannot restore a paused account")
					require.NoError(t, record(f.ctx, replica2, id, true, true))
					require.NoError(t, replica1.Recover(f.ctx, id, recovery))
					require.True(t, f.account(id).IsSchedulable())
					shared = f.account(fallback)
					if i == 0 {
						require.True(t, shared.Schedulable, "other group still owns a fallback demand")
						require.True(t, service.AccountOperationsFallbackEligible(shared, &f.otherGroup, "gpt-beta", "responses"))
						require.False(t, service.AccountOperationsFallbackEligible(shared, &f.group, "gpt-beta", "responses"))
						require.False(t, service.AccountOperationsFallbackEligible(shared, &joint, "gpt-beta", "responses"))
					} else {
						require.False(t, shared.Schedulable, "final verified recovery releases the system-owned fallback")
						require.NotContains(t, shared.Extra, service.AccountOperationsFallbackKey)
					}
					require.NoError(t, betaCommittedFallbackInvariant(f.ctx, f.db, groups, fallback))
				}
			}
			samples, observed := stopObserver()
			require.NoError(t, observed)
			require.Greater(t, samples, rounds)
			var paused, recovered, ownershipReleased int
			require.NoError(t, f.db.QueryRow(`SELECT count(*) FILTER(WHERE kind='health_paused'),count(*) FILTER(WHERE kind='health_recovered'),count(*) FILTER(WHERE kind='fallback_ownership_released') FROM account_operations_events WHERE account_id=ANY($1)`, pq.Array([]int64{oauth1, oauth2, fallback})).Scan(&paused, &recovered, &ownershipReleased))
			require.Equal(t, rounds*2, paused)
			require.Equal(t, rounds*2, recovered)
			require.Zero(t, ownershipReleased)
			t.Logf("%d rounds, %d consistent SQL snapshots; two independent pools, no deadlocks or ownership transfers", rounds, samples)
		})
	}
}

// Allocation, stable operation keys, disk recovery and proxy persistence remain
// real. Only OS interface inspection/address installation are simulated.
type betaIPv6Network struct {
	mu        sync.Mutex
	addresses map[string]nativeipv6.AddressInfo
	adds      int
}

func (n *betaIPv6Network) List(context.Context) (map[string]nativeipv6.AddressInfo, error) {
	n.mu.Lock()
	defer n.mu.Unlock()
	out := make(map[string]nativeipv6.AddressInfo, len(n.addresses))
	for address, info := range n.addresses {
		out[address] = info
	}
	return out, nil
}

func (n *betaIPv6Network) Add(_ context.Context, address string) error {
	n.mu.Lock()
	defer n.mu.Unlock()
	n.adds++
	n.addresses[address] = nativeipv6.AddressInfo{Local: address, PrefixLen: 128}
	return nil
}

var errBetaResourceCrash = errors.New("fixture crash after resource side effect")

type betaProxyCreateCrash struct {
	service.ProxyRepository
	mu   sync.Mutex
	fail bool
}

func (r *betaProxyCreateCrash) Create(ctx context.Context, proxy *service.Proxy) error {
	r.mu.Lock()
	fail := r.fail && proxy.Protocol == nativeipv6.Scheme
	if fail {
		r.fail = false
	}
	r.mu.Unlock()
	if fail {
		return errBetaResourceCrash
	}
	return r.ProxyRepository.Create(ctx, proxy)
}

type betaAdmissionAckCrash struct {
	service.AccountProcurementRepository
	fail bool
}

func (r *betaAdmissionAckCrash) SaveClaim(ctx context.Context, order *service.AccountProcurementOrder) error {
	if r.fail && order.AccountID > 0 {
		r.fail = false
		return errBetaResourceCrash
	}
	return r.AccountProcurementRepository.SaveClaim(ctx, order)
}

type betaNativeResources struct {
	f          *betaOperationsFixture
	cfg        nativeipv6.Config
	network    *betaIPv6Network
	controller *service.NativeIPv6Controller
	stop       func()
}

func newBetaNativeResources(t *testing.T, f *betaOperationsFixture, failProxyCreate bool) *betaNativeResources {
	t.Helper()
	suffix := strings.TrimLeft(uuid.NewString()[:4], "0")
	if suffix == "" {
		suffix = "1"
	}
	f.nativePrefix = "2001:db8:feed:" + suffix + ":"
	n := &betaNativeResources{f: f, cfg: nativeipv6.Config{Prefix: f.nativePrefix + ":/80", Interface: "beta-test0", StateDir: t.TempDir()}, network: &betaIPv6Network{addresses: map[string]nativeipv6.AddressInfo{}}}
	require.NoError(t, nativeipv6.Initialize(n.cfg))
	n.install(failProxyCreate)
	auto := service.AutoIPv6ProxyID
	f.defaults.OAuth[0].ProxyID = &auto
	f.saveDefaults()
	t.Cleanup(func() {
		if n.stop != nil {
			n.stop()
		}
		addresses, _ := n.network.List(context.Background())
		for address := range addresses {
			nativeipv6.SetReady(address, false)
		}
	})
	return n
}

func (n *betaNativeResources) install(failProxyCreate bool) {
	f := n.f
	f.t.Helper()
	if n.stop != nil {
		n.stop()
	}
	manager, err := nativeipv6.Open(n.cfg, n.network)
	require.NoError(f.t, err)
	base := newProxyRepositoryWithSQL(integrationEntClient, f.db)
	proxy := &betaProxyCreateCrash{ProxyRepository: base, fail: failProxyCreate}
	wrapped := service.WrapNativeIPv6Repository(proxy, base, manager, nil, f.settings)
	n.stop = wrapped.(interface{ StopNativeIPv6() }).StopNativeIPv6
	n.controller = wrapped.(interface {
		NativeIPv6() *service.NativeIPv6Controller
	}).NativeIPv6()
	f.operations = service.NewAccountOperationsService(NewAccountOperationsRepository(f.db, f.accounts), f.settings, NewGroupRepository(integrationEntClient, f.db), wrapped)
	f.adapter = service.NewProcurementOperationsAdapter(f.operations)
	f.worker = service.NewAccountProcurementService(f.orders, f.suppliers, f.adapter)
}

func (n *betaNativeResources) leases() map[string]nativeipv6.Lease {
	n.f.t.Helper()
	raw, err := os.ReadFile(filepath.Join(n.cfg.StateDir, "state.json"))
	require.NoError(n.f.t, err)
	var state struct {
		Issued string                      `json:"issued"`
		Leases map[string]nativeipv6.Lease `json:"leases"`
	}
	require.NoError(n.f.t, json.Unmarshal(raw, &state))
	require.Equal(n.f.t, strconv.Itoa(len(state.Leases)), state.Issued, "fixture has no unrelated allocation; a consumed address cannot disappear from ownership")
	return state.Leases
}

func (f *betaOperationsFixture) assertAdmissionResources(snapshots, orders int) {
	f.t.Helper()
	var actual, orphan int
	require.NoError(f.t, f.db.QueryRow(`SELECT count(*),count(*) FILTER(WHERE NOT EXISTS(SELECT 1 FROM account_procurement_orders o WHERE o.snapshot->'admission_snapshot'->>'id'=s.id)) FROM account_operations_admission_snapshots s WHERE s.snapshot->>'defaults_revision' LIKE $1`, f.prefix+"%").Scan(&actual, &orphan))
	require.Equal(f.t, snapshots, actual)
	require.Zero(f.t, orphan, "rejected/duplicate preparation must not leave an unused operations snapshot")
	require.NoError(f.t, f.db.QueryRow(`SELECT count(*) FROM account_procurement_orders WHERE channel_id=ANY($1)`, pq.Array(f.channelIDs)).Scan(&actual))
	require.Equal(f.t, orders, actual)
}

func TestBetaOperationsIntegrationAdmissionResources(t *testing.T) {
	t.Run("rejected_budget", func(t *testing.T) {
		f := newBetaOperationsFixture(t)
		native := newBetaNativeResources(t, f, false)
		mock := newBetaSupplierHTTP(t, f.db, "558669")
		channel := f.channel(mock)
		f.purchasing(true)
		_, err := f.db.Exec(`UPDATE account_procurement_wallets SET budget_limit=0 WHERE wallet_key=$1`, channel.WalletKey)
		require.NoError(t, err)
		_, err = f.worker.Purchase(f.ctx, f.purchaseInput(channel))
		require.ErrorIs(t, err, service.ErrProcurementBudget)
		f.assertAdmissionResources(0, 0)
		require.Empty(t, native.leases())
		require.Empty(t, mock.posts)
	})

	t.Run("health_recovers_during_catalog", func(t *testing.T) {
		f := newBetaOperationsFixture(t)
		native := newBetaNativeResources(t, f, false)
		mock := newBetaSupplierHTTP(t, f.db, "558669")
		channel := f.channel(mock)
		cfg, err := f.operations.GetConfig(f.ctx)
		require.NoError(t, err)
		cfg.ObservationEnabled = true
		_, err = f.operations.SaveConfig(f.ctx, cfg)
		require.NoError(t, err)
		var event int64
		require.NoError(t, f.db.QueryRow(`SELECT max(id) FROM account_operations_events WHERE kind='configuration_changed'`).Scan(&event))
		f.configEvent = append(f.configEvent, event)
		a := mustCreateAccount(t, integrationEntClient, &service.Account{Name: f.prefix + "-recovering", Platform: service.PlatformOpenAI, Type: service.AccountTypeOAuth})
		f.accountIDs = append(f.accountIDs, a.ID)
		mustBindAccountToGroup(t, integrationEntClient, a.ID, f.group, 50)
		_, err = f.db.Exec(`UPDATE accounts SET expires_at=NOW()+INTERVAL '72 hours' WHERE id=$1`, a.ID)
		require.NoError(t, err)
		require.NoError(t, f.operations.RecordOutcome(f.ctx, service.AccountOperationsOutcome{AttemptID: uuid.NewString(), AccountID: a.ID, Terminal: true, ErrorClass: "account_auth"}))
		procurement, err := f.worker.Config(f.ctx)
		require.NoError(t, err)
		procurement.PurchasingEnabled, procurement.AutomationEnabled = true, true
		_, err = f.worker.SaveConfig(f.ctx, *procurement)
		require.NoError(t, err)
		rule, err := f.worker.SaveRule(f.ctx, service.AccountProcurementRule{Name: f.prefix + "-health-race", Enabled: true, GroupID: f.group, ReserveTarget: 1, ForecastHours: 24, MaxInFlight: 1, ChannelID: channel.ID, Plan: "pro20x", MaxUnitPrice: decimal.NewFromInt(20), AdmissionOverrides: f.overrides()})
		require.NoError(t, err)
		f.ruleIDs = append(f.ruleIDs, rule.ID)
		forecast, err := f.worker.Forecast(f.ctx, *rule)
		require.NoError(t, err)
		require.True(t, forecast.Known)
		require.Equal(t, 1, forecast.Deficit)
		var recovered atomic.Bool
		mock.catalogHook = func(ctx context.Context) error {
			err := f.operations.RecordOutcome(ctx, service.AccountOperationsOutcome{AttemptID: uuid.NewString(), AccountID: a.ID, Terminal: true, Success: true})
			recovered.Store(err == nil)
			return err
		}
		require.NoError(t, f.worker.EvaluateOnce(f.ctx))
		require.True(t, recovered.Load(), "the supplier round-trip must cross the real health change")
		f.assertAdmissionResources(0, 0)
		require.Empty(t, native.leases())
		forecast, err = f.worker.Forecast(f.ctx, *rule)
		require.NoError(t, err)
		require.True(t, forecast.Known)
		require.Zero(t, forecast.Deficit)
	})

	t.Run("duplicate_callers_and_disabled_binding", func(t *testing.T) {
		f := newBetaOperationsFixture(t)
		native := newBetaNativeResources(t, f, false)
		mock := newBetaSupplierHTTP(t, f.db, "558669")
		channel := f.channel(mock)
		input := f.purchaseInput(channel)
		f.purchasing(true)
		arrived, release := make(chan struct{}, 2), make(chan struct{})
		var releaseOnce sync.Once
		t.Cleanup(func() { releaseOnce.Do(func() { close(release) }) })
		mock.catalogHook = func(ctx context.Context) error {
			arrived <- struct{}{}
			select {
			case <-release:
				return nil
			case <-ctx.Done():
				return ctx.Err()
			}
		}
		type purchased struct {
			order *service.AccountProcurementOrder
			err   error
		}
		results := make(chan purchased, 2)
		for range 2 {
			worker := service.NewAccountProcurementService(NewAccountProcurementRepository(f.db), f.suppliers, f.adapter)
			go func() {
				order, err := worker.Purchase(f.ctx, input)
				results <- purchased{order, err}
			}()
		}
		for range 2 {
			select {
			case <-arrived:
			case <-time.After(5 * time.Second):
				t.Fatal("both duplicate callers must pass the initial lookup before reserving")
			}
		}
		releaseOnce.Do(func() { close(release) })
		first, second := <-results, <-results
		require.NoError(t, first.err)
		require.NoError(t, second.err)
		require.Equal(t, first.order.ID, second.order.ID)
		f.assertAdmissionResources(0, 1)
		require.Empty(t, native.leases(), "a reservation freezes intent without consuming an address")
		f.purchasing(false)
		require.NoError(t, f.worker.RunOnce(f.ctx))
		f.assertAdmissionResources(1, 1)
		order := f.order(first.order.ID)
		require.Nil(t, order.SubmissionStartedAt, "binding cannot authorize a paid request while purchasing is off")
		require.Empty(t, mock.posts)
		require.Empty(t, native.leases())
		again, err := f.worker.Purchase(f.ctx, input)
		require.NoError(t, err)
		require.Equal(t, order.ID, again.ID)
		f.assertAdmissionResources(1, 1)
	})

	for _, point := range []string{"after_address_before_proxy", "after_account_before_order_ack"} {
		t.Run(point, func(t *testing.T) {
			f := newBetaOperationsFixture(t)
			native := newBetaNativeResources(t, f, false)
			mock := newBetaSupplierHTTP(t, f.db, "558669")
			channel := f.channel(mock)
			order := f.purchase(channel)
			f.assertAdmissionResources(0, 1)
			require.Empty(t, native.leases())
			unrelated, err := native.controller.Allocate(f.ctx, "fixture-unrelated:"+uuid.NewString())
			require.NoError(t, err)
			unrelatedLease := native.leases()[unrelated.Host]
			if point == "after_address_before_proxy" {
				native.install(true)
			}
			if point == "after_account_before_order_ack" {
				f.worker = service.NewAccountProcurementService(&betaAdmissionAckCrash{AccountProcurementRepository: f.orders, fail: true}, f.suppliers, f.adapter)
			}
			err = f.worker.RunOnce(f.ctx)
			if point == "after_account_before_order_ack" {
				require.ErrorIs(t, err, errBetaResourceCrash)
			} else {
				require.NoError(t, err)
			}
			before := native.leases()
			require.Len(t, before, 2, "one order allocation and the unrelated allocation survive failed binding/acknowledgement")
			var accountID int64
			require.NoError(t, f.db.QueryRow(`SELECT account_id FROM account_operations_deliveries WHERE order_id=$1`, order.ID).Scan(&accountID))
			require.False(t, f.account(accountID).IsSchedulable())
			f.assertAdmissionResources(1, 1)
			if point == "after_address_before_proxy" {
				a := f.account(accountID)
				require.Nil(t, a.ProxyID)
				marker := a.Extra[service.AccountOperationsAdmissionKey].(map[string]any)
				require.Equal(t, "awaiting_egress", marker["phase"])
				jobs := NewAccountOperationsRepository(f.db, f.accounts).(service.AccountAdmissionProbeRepository)
				job, err := jobs.ClaimAccountAdmissionProbe(f.ctx, "beta-must-not-probe-egress")
				require.NoError(t, err)
				require.Nil(t, job, "automatic verification must wait for the frozen egress to be bound")
				now := time.Now().UTC()
				require.NoError(t, f.operations.RecordOutcome(f.ctx, service.AccountOperationsOutcome{AttemptID: uuid.NewString(), AccountID: accountID, GroupID: f.group, StartedAt: now, CompletedAt: now, Terminal: true, Success: true, VerifiedProbe: true, Protocol: "responses", Model: "gpt-beta"}))
				require.ErrorIs(t, f.operations.Recover(f.ctx, accountID, service.AccountOperationsRecovery{Confirm: true, PauseToken: marker["token"].(string)}), service.ErrAccountOperationsInvalid, "verification cannot admit an account before its frozen egress is bound")
			}
			// Rebuild the manager and services over the original disk state and DB.
			// Releasing this order's address here would corrupt recoverable work.
			native.install(false)
			_, err = f.db.Exec(`UPDATE account_procurement_orders SET lease_until=NOW()-INTERVAL '1 second',next_poll_at=NOW() WHERE id=$1`, order.ID)
			require.NoError(t, err)
			order = f.poll(order.ID)
			require.Equal(t, accountID, order.AccountID)
			require.Equal(t, "pending_admission", order.AdmissionStatus)
			a := f.account(accountID)
			require.NotNil(t, a.ProxyID)
			var address, protocol string
			require.NoError(t, f.db.QueryRow(`SELECT host,protocol FROM proxies WHERE id=$1`, *a.ProxyID).Scan(&address, &protocol))
			require.Equal(t, nativeipv6.Scheme, protocol)
			require.NotEqual(t, unrelated.Host, address)
			require.Contains(t, before, address)
			require.Equal(t, before[address].Operation, native.leases()[address].Operation)
			require.Len(t, native.leases(), 2)
			require.Equal(t, unrelatedLease, native.leases()[unrelated.Host])
			var untouched int
			require.NoError(t, f.db.QueryRow(`SELECT count(*) FROM proxies WHERE id=$1 AND host=$2`, unrelated.ID, unrelated.Host).Scan(&untouched))
			require.Equal(t, 1, untouched, "a failed order must not release another operation's proxy")
			native.network.mu.Lock()
			adds := native.network.adds
			native.network.mu.Unlock()
			require.Equal(t, 2, adds, "retry must reuse the installed address; only the unrelated operation adds another")
			f.admit(accountID)
			order = f.poll(order.ID)
			require.Equal(t, "admitted", order.AdmissionStatus)
			f.assertOneImport(order)
			// A credential version must not re-allocate or replace a manual proxy.
			_, err = f.db.Exec(`UPDATE accounts SET proxy_id=$2 WHERE id=$1`, accountID, f.otherProxy)
			require.NoError(t, err)
			mock.mu.Lock()
			mock.version, mock.token = 2, "fixture-version-two-"+uuid.NewString()
			mock.mu.Unlock()
			order = f.poll(order.ID)
			require.Equal(t, accountID, order.AccountID)
			require.Equal(t, &f.otherProxy, f.account(accountID).ProxyID)
			require.Len(t, native.leases(), 2, "credential refresh cannot allocate or release another resource")
			require.Equal(t, unrelatedLease, native.leases()[unrelated.Host])
			f.assertAdmissionResources(1, 1)
		})
	}
}
