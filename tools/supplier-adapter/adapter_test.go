package main

import (
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

func TestNormalizeCatalogFiltersRecharge(t *testing.T) {
	raw := []byte(`{
		"available": 3255,
		"items": [
			{"service":"refill","plan":"pro5x","price":60,"price_version":1382,"enabled":false,"terms":"t1","reason":"closed"},
			{"service":"refill","plan":"pro20x","price":75.5,"price_version":1356,"enabled":true,"terms":"t2"},
			{"service":"recharge","plan":"pro5x","price":10,"price_version":9,"enabled":true}
		]
	}`)
	out, err := normalizeCatalog(raw, "0")
	if err != nil {
		t.Fatalf("normalizeCatalog: %v", err)
	}
	var doc catalogOut
	if err := json.Unmarshal(out, &doc); err != nil {
		t.Fatalf("decode: %v", err)
	}
	if doc.Available != "3255" || doc.Reserved != "0" {
		t.Fatalf("available/reserved = %q/%q", doc.Available, doc.Reserved)
	}
	if len(doc.Items) != 2 {
		t.Fatalf("items = %d, want 2", len(doc.Items))
	}
	if doc.Items[0].Price != "60" || doc.Items[1].Price != "75.5" {
		t.Fatalf("prices = %q/%q", doc.Items[0].Price, doc.Items[1].Price)
	}
	for _, item := range doc.Items {
		if item.Service != "refill" {
			t.Fatalf("service leaked: %q", item.Service)
		}
	}
}

func TestNormalizeCatalogRejectsMissingAvailable(t *testing.T) {
	if _, err := normalizeCatalog([]byte(`{"items":[{"service":"refill","plan":"p","price":1,"price_version":1,"enabled":true}]}`), "0"); err == nil {
		t.Fatal("expected an error for a catalog without available")
	}
}

func TestNormalizeJobFillsSupplierV1Fields(t *testing.T) {
	raw := []byte(`{
		"id":"o1","status":"succeeded","plan":"pro5x","price":60,"price_version":1382,
		"result_ready":true,"delivery_version":2,"expires_at":1893456000
	}`)
	job, err := normalizeJob(raw)
	if err != nil {
		t.Fatalf("normalizeJob: %v", err)
	}
	if job.Service != "refill" || job.Format != "sub2api" || job.Quantity != 1 {
		t.Fatalf("fixed fields = %q/%q/%d", job.Service, job.Format, job.Quantity)
	}
	if job.Price != "60" || job.PriceVersion != 1382 {
		t.Fatalf("price = %q/%d", job.Price, job.PriceVersion)
	}
	if job.BillingStatus != "consumed" {
		t.Fatalf("billing = %q", job.BillingStatus)
	}
	if job.EntitlementStatus != "pending" {
		t.Fatalf("entitlement = %q", job.EntitlementStatus)
	}
	if job.ExpiresAt == nil || *job.ExpiresAt != 1893456000 {
		t.Fatalf("expires_at = %v", job.ExpiresAt)
	}
}

func TestNormalizeJobRejectsReadyWithoutVersion(t *testing.T) {
	raw := []byte(`{"id":"o1","status":"processing","plan":"p","price":1,"price_version":1,"result_ready":true}`)
	job, err := normalizeJob(raw)
	if err != nil {
		t.Fatalf("normalizeJob: %v", err)
	}
	if job.DeliveryVersion != 1 {
		t.Fatalf("delivery_version = %d, want 1", job.DeliveryVersion)
	}
}

func TestNormalizeDeliveryBindsOrder(t *testing.T) {
	raw := []byte(`{
		"type":"sub2api-data","version":1,"proxies":[],
		"accounts":[{"name":"a@example.com","platform":"openai","type":"oauth",
			"credentials":{"email":"A@Example.com","access_token":"at"},
			"extra":{},"expires_at":1893456000}]
	}`)
	out, identity, err := normalizeDelivery(raw, "o1", 3, time.Unix(0, 0))
	if err != nil {
		t.Fatalf("normalizeDelivery: %v", err)
	}
	if identity != "a@example.com" {
		t.Fatalf("identity = %q", identity)
	}
	var doc map[string]any
	if err := json.Unmarshal(out, &doc); err != nil {
		t.Fatalf("decode: %v", err)
	}
	if doc["order_id"] != "o1" || doc["delivery_version"].(float64) != 3 || doc["type"] != "sub2api-data" {
		t.Fatalf("doc = %v", doc)
	}
}

func TestNormalizeDeliveryWrapsCPA(t *testing.T) {
	raw := []byte(`{"type":"codex","email":"b@example.com","access_token":"at","refresh_token":"rt","expired":"2030-01-01T00:00:00Z"}`)
	out, identity, err := normalizeDelivery(raw, "o2", 1, time.Unix(0, 0))
	if err != nil {
		t.Fatalf("normalizeDelivery: %v", err)
	}
	if identity != "b@example.com" {
		t.Fatalf("identity = %q", identity)
	}
	var doc sub2apiData
	if err := json.Unmarshal(out, &doc); err != nil {
		t.Fatalf("decode: %v", err)
	}
	if len(doc.Accounts) != 1 || doc.Accounts[0].Platform != "openai" || doc.Accounts[0].Type != "oauth" {
		t.Fatalf("account = %+v", doc.Accounts)
	}
	if doc.Accounts[0].Credentials["refresh_token"] != "rt" {
		t.Fatalf("credentials = %v", doc.Accounts[0].Credentials)
	}
}

func TestHandlerTranslatesAVendor(t *testing.T) {
	var submittedKey string
	vendor := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.URL.Path == "/v1/catalog":
			io.WriteString(w, `{"available":100,"items":[{"service":"refill","plan":"pro5x","price":60,"price_version":1382,"enabled":true,"terms":"t"}]}`)
		case r.URL.Path == "/v1/refills" && r.Method == http.MethodPost:
			submittedKey = r.Header.Get("Idempotency-Key")
			w.WriteHeader(http.StatusAccepted)
			io.WriteString(w, `{"id":"o1","status":"succeeded","plan":"pro5x","price":60,"price_version":1382,"result_ready":true,"delivery_version":1,"duplicate":false}`)
		case r.URL.Path == "/v1/refills/o1":
			io.WriteString(w, `{"id":"o1","status":"succeeded","plan":"pro5x","price":60,"price_version":1382,"result_ready":true,"delivery_version":1}`)
		case r.URL.Path == "/v1/refills/o1/delivery":
			io.WriteString(w, `{"type":"sub2api-data","version":1,"proxies":[],"accounts":[{"name":"a@example.com","platform":"openai","type":"oauth","credentials":{"email":"a@example.com","access_token":"at"},"expires_at":1893456000}]}`)
		default:
			http.NotFound(w, r)
		}
	}))
	defer vendor.Close()

	cfg := &config{Listens: []string{"127.0.0.1:0"}, Token: "adapter-token", Vendors: map[string]*vendorConfig{
		"1208": {Name: "1208", Base: vendor.URL + "/v1", Key: "vendor-key"},
	}}
	server := httptest.NewServer(newHandler(cfg))
	defer server.Close()

	do := func(method, path, body string) (*http.Response, []byte) {
		t.Helper()
		req, _ := http.NewRequest(method, server.URL+path, strings.NewReader(body))
		req.Header.Set("Authorization", "Bearer adapter-token")
		if method == http.MethodPost {
			req.Header.Set("Content-Type", "application/json")
			req.Header.Set("Idempotency-Key", "sub2-beta-order-1")
		}
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatalf("%s %s: %v", method, path, err)
		}
		defer resp.Body.Close()
		data, _ := io.ReadAll(resp.Body)
		return resp, data
	}

	resp, body := do(http.MethodGet, "/1208/catalog", "")
	if resp.StatusCode != http.StatusOK || !strings.Contains(string(body), `"reserved":"0"`) {
		t.Fatalf("catalog = %d %s", resp.StatusCode, body)
	}

	resp, body = do(http.MethodPost, "/1208/refills", `{"plan":"pro5x","format":"sub2api","price_version":1382}`)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("submit = %d %s", resp.StatusCode, body)
	}
	if submittedKey != "sub2-beta-order-1" {
		t.Fatalf("idempotency key = %q", submittedKey)
	}
	var job supplierJob
	if err := json.Unmarshal(body, &job); err != nil {
		t.Fatalf("job decode: %v", err)
	}
	if job.Email != "a@example.com" || !job.ResultReady || job.DeliveryVersion != 1 {
		t.Fatalf("job = %+v", job)
	}

	resp, body = do(http.MethodGet, "/1208/refills/o1/delivery", "")
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("delivery = %d %s", resp.StatusCode, body)
	}
	if !strings.Contains(string(body), `"order_id":"o1"`) || !strings.Contains(string(body), `"delivery_version":1`) {
		t.Fatalf("delivery body = %s", body)
	}
}

func TestHandlerRequiresTokenAndKnownVendor(t *testing.T) {
	cfg := &config{Token: "adapter-token", Vendors: map[string]*vendorConfig{
		"1208": {Name: "1208", Base: "https://vendor.test/v1", Key: "k"},
	}}
	server := httptest.NewServer(newHandler(cfg))
	defer server.Close()

	resp, err := http.Get(server.URL + "/1208/catalog")
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusUnauthorized {
		t.Fatalf("unauthenticated status = %d", resp.StatusCode)
	}

	req, _ := http.NewRequest(http.MethodGet, server.URL+"/nope/catalog", nil)
	req.Header.Set("Authorization", "Bearer adapter-token")
	resp, err = http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusNotFound {
		t.Fatalf("unknown vendor status = %d", resp.StatusCode)
	}
}

// The main site stores the vendor's own key, so with no key on the adapter the
// bearer the site presents must reach the vendor unchanged.
func TestHandlerForwardsPresentedBearer(t *testing.T) {
	var seen []string
	vendor := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		seen = append(seen, r.Header.Get("Authorization"))
		if r.URL.Path == "/v1/catalog" {
			io.WriteString(w, `{"available":1,"items":[{"service":"refill","plan":"p","price":1,"price_version":1,"enabled":true}]}`)
			return
		}
		io.WriteString(w, `{"id":"o1","status":"processing","plan":"p","price":1,"price_version":1}`)
	}))
	defer vendor.Close()

	cfg := &config{Vendors: map[string]*vendorConfig{
		"558669": {Name: "558669", Base: vendor.URL + "/v1"},
	}}
	server := httptest.NewServer(newHandler(cfg))
	defer server.Close()

	req, _ := http.NewRequest(http.MethodGet, server.URL+"/558669/catalog", nil)
	req.Header.Set("Authorization", "Bearer vendor-secret")
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("status = %d", resp.StatusCode)
	}
	if len(seen) != 1 || seen[0] != "Bearer vendor-secret" {
		t.Fatalf("upstream authorization = %v", seen)
	}

	// Without any bearer there is nothing to forward, so the vendor is closed
	// instead of being called anonymously.
	resp, err = http.Get(server.URL + "/558669/catalog")
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusServiceUnavailable {
		t.Fatalf("anonymous status = %d", resp.StatusCode)
	}
}

func TestLoadConfig(t *testing.T) {
	env := map[string]string{
		"ADAPTER_VENDORS":       "1208,558669",
		"VENDOR_1208_BASE":      "https://pro.llmrefund.com/api/customer/developer/v1",
		"VENDOR_1208_KEY":       "key-1208",
		"VENDOR_1208_HELD_PATH": "/api/customer/refund-studio/v1/me",
		"VENDOR_558669_BASE":    "https://gptpro.558669.xyz/api/customer/developer/v1/",
		"VENDOR_558669_KEY":     "key-558669",
	}
	cfg, err := loadConfig(func(key string) string { return env[key] })
	if err != nil {
		t.Fatalf("loadConfig: %v", err)
	}
	if len(cfg.Vendors) != 2 {
		t.Fatalf("vendors = %d", len(cfg.Vendors))
	}
	if cfg.Vendors["558669"].Base != "https://gptpro.558669.xyz/api/customer/developer/v1" {
		t.Fatalf("base = %q", cfg.Vendors["558669"].Base)
	}
	if cfg.Vendors["1208"].HeldPath == "" {
		t.Fatal("held path missing")
	}
}

func TestLoadConfigAllowsMissingKey(t *testing.T) {
	// The deployment must be able to start before the vendor keys exist; a
	// missing key fails that vendor closed instead of failing the process.
	env := map[string]string{
		"ADAPTER_VENDORS":  "1208",
		"VENDOR_1208_BASE": "https://vendor.test/v1",
	}
	cfg, err := loadConfig(func(key string) string { return env[key] })
	if err != nil {
		t.Fatalf("loadConfig: %v", err)
	}
	if cfg.Vendors["1208"].Key != "" {
		t.Fatalf("key = %q, want empty", cfg.Vendors["1208"].Key)
	}
}
