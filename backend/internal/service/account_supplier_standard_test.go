package service

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/Wei-Shaw/sub2api/internal/config"
	"github.com/shopspring/decimal"
	"github.com/stretchr/testify/require"
)

func standardSupplierJob() map[string]any {
	return map[string]any{"id": "task-1", "status": "review", "service": "refill", "plan": "pro", "format": "sub2api", "quantity": 1, "price": "12.5", "price_version": 7, "result_ready": true, "delivery_version": 2, "billing_status": "consumed", "entitlement_status": "pending", "email": "user@example.test", "expires_at": "2030-01-01T00:00:00Z"}
}

func TestAccountSupplierStandardContract(t *testing.T) {
	var bodies, keys []string
	driver := supplierTestDriver(t, "standard", func(w http.ResponseWriter, r *http.Request) {
		require.Equal(t, "1", r.Header.Get("X-Account-Supplier-Protocol"))
		require.Equal(t, "Bearer fixture-secret-key", r.Header.Get("Authorization"))
		switch r.URL.Path {
		case "/catalog":
			fmt.Fprint(w, `{"available":"100.25","reserved":"12.5","items":[{"service":"refill","plan":"pro","price":"12.5","price_version":7,"enabled":true}]}`)
		case "/refills":
			var body json.RawMessage
			require.NoError(t, json.NewDecoder(r.Body).Decode(&body))
			bodies = append(bodies, string(body))
			keys = append(keys, r.Header.Get("Idempotency-Key"))
			_ = json.NewEncoder(w).Encode(standardSupplierJob())
		case "/refills/task-1":
			_ = json.NewEncoder(w).Encode(standardSupplierJob())
		case "/refills/task-1/delivery":
			fmt.Fprint(w, `{"order_id":"task-1","delivery_version":2,"type":"sub2api-data","version":1,"accounts":[{"platform":"openai","type":"oauth","expires_at":null,"credentials":{"email":"user@example.test","access_token":"fixture-token","expires_at":1999999999},"group_ids":[999]}]}`)
		default:
			t.Errorf("unexpected path %s", r.URL.Path)
			w.WriteHeader(404)
		}
	})
	catalog, err := driver.Catalog(context.Background())
	require.NoError(t, err)
	require.Equal(t, "100.25", catalog.Available.String())
	body := `{"plan":"pro","format":"sub2api","price_version":7}`
	job, err := driver.Submit(context.Background(), body, "stable-key")
	require.NoError(t, err)
	again, err := driver.Submit(context.Background(), body, "stable-key")
	require.NoError(t, err)
	require.Equal(t, job.ID, again.ID)
	require.Equal(t, bodies[0], bodies[1])
	require.Equal(t, keys[0], keys[1])
	status, err := driver.Status(context.Background(), job.ID)
	require.NoError(t, err)
	require.Equal(t, job, status)
	order := &AccountProcurementOrder{TemplateVersion: AccountSupplierStandardVersion, Plan: "pro", Price: decimal.RequireFromString("12.5"), QuoteVersion: 7, SupplierStatus: job.Status, ResultReady: job.ResultReady}
	require.NoError(t, validateProcurementJob(job, order))
	require.True(t, procurementDeliveryReady(order))
	require.Equal(t, "spent", procurementBillingState(job, order))
	delivery, err := driver.Delivery(context.Background(), job.ID)
	require.NoError(t, err)
	require.Equal(t, job.ID, delivery.OrderID)
	require.EqualValues(t, 2, delivery.Version)
	require.Nil(t, delivery.LeaseExpiresAt)
	require.NotContains(t, delivery.Credentials, "group_ids")
	identity, err := driver.Identity(context.Background())
	require.NoError(t, err)
	require.Equal(t, "100.25", identity.Available.String(), "no vendor-specific currency scaling")
}

func TestAccountSupplierStandardRejectsAmbiguousFields(t *testing.T) {
	driver := supplierTestDriver(t, "standard", func(http.ResponseWriter, *http.Request) { t.Fatal("decode must not make network calls") })
	for _, field := range []string{"service", "plan", "format", "quantity", "price", "price_version", "result_ready", "billing_status", "entitlement_status", "delivery_version", "email"} {
		t.Run(field, func(t *testing.T) {
			value := standardSupplierJob()
			delete(value, field)
			raw, _ := json.Marshal(value)
			_, err := driver.decodeJob(raw)
			require.Error(t, err)
		})
	}
	for _, billing := range []string{"held", "charged", "unknown"} {
		value := standardSupplierJob()
		value["billing_status"] = billing
		raw, _ := json.Marshal(value)
		_, err := driver.decodeJob(raw)
		require.Error(t, err)
	}
	wrapped, _ := json.Marshal(map[string]any{"job": standardSupplierJob()})
	_, err := driver.decodeJob(wrapped)
	require.Error(t, err)
	for _, id := range []string{"other-order", ""} {
		d := supplierTestDriver(t, "standard", func(w http.ResponseWriter, r *http.Request) {
			fmt.Fprintf(w, `{"order_id":%q,"delivery_version":2,"type":"sub2api-data","version":1,"accounts":[{"platform":"openai","type":"oauth","credentials":{"email":"user@example.test","access_token":"fixture"}}]}`, id)
		})
		_, err := d.Delivery(context.Background(), "task-1")
		require.Error(t, err)
	}
}

type standardSupplierRepo struct{ stored *AccountSupplier }

func (r *standardSupplierRepo) List(context.Context) ([]AccountSupplier, error) { return nil, nil }
func (r *standardSupplierRepo) Get(context.Context, int64) (*AccountSupplier, error) {
	copy := *r.stored
	return &copy, nil
}
func (r *standardSupplierRepo) Save(_ context.Context, c *AccountSupplier) error {
	copy := *c
	r.stored = &copy
	return nil
}

type standardSupplierCipher struct{}

func (standardSupplierCipher) Encrypt(s string) (string, error) { return "fixture:" + s, nil }
func (standardSupplierCipher) Decrypt(s string) (string, error) { return s[len("fixture:"):], nil }

func TestAccountSupplierStandardOnlyForNewConnections(t *testing.T) {
	repo := &standardSupplierRepo{}
	cfg := &config.Config{}
	cfg.Security.URLAllowlist.AllowInsecureHTTP = true
	cfg.Security.URLAllowlist.UpstreamChannelAllowPrivateHosts = true
	server := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) { t.Error("saving a supplier must not call it") }))
	t.Cleanup(server.Close)
	s := NewAccountSupplierService(repo, standardSupplierCipher{}, cfg)
	in := AccountSupplierInput{Name: "Generic supplier", BaseURL: server.URL, APIKey: "fixture-secret-key", BudgetLimit: decimal.NewFromInt(100)}
	channel, err := s.Save(context.Background(), 0, in)
	require.NoError(t, err)
	require.Equal(t, AccountSupplierStandardProtocol(), channel.Protocol)
	require.Equal(t, []AccountSupplierProtocol{AccountSupplierStandardProtocol()}, AccountSupplierPresets())
	for _, vendor := range []string{"1208", "558669"} {
		copy := in
		copy.Preset = vendor
		_, err = s.Save(context.Background(), 0, copy)
		require.Error(t, err)
		legacy, _, _ := supplierPreset(vendor)
		channel.Protocol = legacy
		_, err = s.driver(*channel)
		require.Error(t, err, "new orders must not use legacy driver")
		snapshot, err := s.connectionSnapshot(*channel)
		require.NoError(t, err)
		_, err = s.orderDriver(&AccountProcurementOrder{ChannelID: channel.ID, TemplateVersion: legacy.Version, ChannelSnapshotCipher: snapshot})
		require.NoError(t, err, "original orders retain their immutable protocol")
	}
	copy := in
	copy.BaseURL = ""
	_, err = s.Save(context.Background(), 0, copy)
	require.Error(t, err)
	p := AccountSupplierStandardProtocol()
	p.CatalogPath = "/custom"
	require.Error(t, validateSupplierProtocol(p))
	p = AccountSupplierStandardProtocol()
	p.CatalogFields = map[string]string{"available": "wallet.balance"}
	require.Error(t, validateSupplierProtocol(p))
}

func TestAccountSupplierLegacyConnectionCanOnlyBeDisabled(t *testing.T) {
	legacy, _, _ := supplierPreset("558669")
	stored := &AccountSupplier{ID: 7, Revision: 3, Name: "legacy vendor", BaseURL: "https://legacy.example.test", Protocol: legacy, Enabled: true, MaxConcurrency: 1, BudgetLimit: decimal.NewFromInt(100), WalletKey: "wallet", HasKey: true, KeyCipher: "fixture:legacy-key"}
	repo := &standardSupplierRepo{stored: stored}
	cfg := &config.Config{}
	cfg.Security.URLAllowlist.AllowInsecureHTTP = true
	cfg.Security.URLAllowlist.UpstreamChannelAllowPrivateHosts = true
	s := NewAccountSupplierService(repo, standardSupplierCipher{}, cfg)
	disable := AccountSupplierInput{Revision: 3, Name: "legacy vendor", BaseURL: "https://legacy.example.test", MaxConcurrency: 1, BudgetLimit: decimal.NewFromInt(100)}
	channel, err := s.Save(context.Background(), 7, disable)
	require.NoError(t, err, "an operator must be able to stop a legacy channel")
	require.False(t, channel.Enabled)
	require.Equal(t, legacy.Version, channel.Protocol.Version, "the legacy protocol stays frozen for original orders")
	require.Equal(t, "https://legacy.example.test", channel.BaseURL)
	require.Equal(t, "fixture:legacy-key", channel.KeyCipher, "a disable must not touch the stored credential")

	for name, mutate := range map[string]func(*AccountSupplierInput){
		"enable":      func(in *AccountSupplierInput) { in.Enabled = true },
		"new target":  func(in *AccountSupplierInput) { in.BaseURL = "https://attacker.example.test" },
		"new key":     func(in *AccountSupplierInput) { in.APIKey = "rotated-fixture-key" },
		"new proxy":   func(in *AccountSupplierInput) { in.ProxyURL = "http://127.0.0.1:3128" },
		"clear proxy": func(in *AccountSupplierInput) { in.ClearProxy = true },
		"new budget":  func(in *AccountSupplierInput) { in.BudgetLimit = decimal.NewFromInt(1000) },
		"concurrency": func(in *AccountSupplierInput) { in.MaxConcurrency = 3 },
		"rename":      func(in *AccountSupplierInput) { in.Name = "renamed" },
		"standard proto": func(in *AccountSupplierInput) {
			protocol := AccountSupplierStandardProtocol()
			in.Protocol = &protocol
		},
		"vendor preset": func(in *AccountSupplierInput) { in.Preset = "1208" },
	} {
		current := *stored
		repo.stored = &current
		in := disable
		in.Revision = current.Revision
		mutate(&in)
		_, err := s.Save(context.Background(), 7, in)
		require.Error(t, err, name)
		require.True(t, repo.stored.Enabled, name+": a rejected update must not disable the channel")
		require.Equal(t, "https://legacy.example.test", repo.stored.BaseURL, name)
	}
}
