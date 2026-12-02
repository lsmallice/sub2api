package service

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/config"
	"github.com/shopspring/decimal"
	"github.com/stretchr/testify/require"
)

func supplierTestDriver(t *testing.T, preset string, handler http.HandlerFunc) *accountSupplierHTTPDriver {
	t.Helper()
	server := httptest.NewServer(handler)
	t.Cleanup(server.Close)
	protocol, _, err := supplierPreset(preset)
	require.NoError(t, err)
	cfg := &config.Config{}
	cfg.Security.URLAllowlist.AllowInsecureHTTP = true
	cfg.Security.URLAllowlist.UpstreamChannelAllowPrivateHosts = true
	return &accountSupplierHTTPDriver{channel: AccountSupplier{BaseURL: server.URL, Protocol: protocol}, token: "fixture-secret-key", cfg: cfg}
}

func TestAccountSupplierTwoProtocolContracts(t *testing.T) {
	for _, preset := range []string{"1208", "558669"} {
		t.Run(preset, func(t *testing.T) {
			identityCalls := 0
			driver := supplierTestDriver(t, preset, func(w http.ResponseWriter, r *http.Request) {
				require.Equal(t, "Bearer fixture-secret-key", r.Header.Get("Authorization"))
				w.Header().Set("Content-Type", "application/json")
				switch r.URL.Path {
				case "/catalog":
					fmt.Fprint(w, `{"available":100.12345678,"reserved":10,"items":[{"service":"refill","plan":"pro20x","price":12.12345678,"price_version":12,"enabled":true,"terms":"terms-v12"}]}`)
				case "/refills":
					require.Equal(t, http.MethodPost, r.Method)
					require.Equal(t, "sub2-test-key", r.Header.Get("Idempotency-Key"))
					expiry := `1893456000`
					if preset == "558669" {
						expiry = `"2030-01-01T00:00:00Z"`
					}
					fmt.Fprintf(w, `{"duplicate":true,"job":{"id":"task-1","status":"review","service":"refill","plan":"pro20x","format":"sub2api","quantity":1,"price":12.12345678,"price_version":12,"result_ready":true,"delivery_version":2,"billing_status":"consumed","entitlement_status":"pending","expires_at":%s}}`, expiry)
				case "/refills/task-1/delivery":
					fmt.Fprint(w, `{"type":"sub2api-data","version":1,"proxies":[{"password":"must-not-import"}],"accounts":[{"platform":"openai","type":"oauth","expires_at":null,"credentials":{"access_token":"fixture-access","email":"user@example.test","expires_at":1999999999,"client_id":"client","chatgpt_user_id":"user-1"},"extra":{"evil":true},"groups":[999]}]}`)
				case "/api/customer/refund-studio/v1/me":
					identityCalls++
					fmt.Fprint(w, `{"id":"customer-1","available":10025,"held":1000,"balance":11025}`)
				case "/api/customer/refund-studio/v1/keys":
					identityCalls++
					fmt.Fprint(w, `{"items":[{"prefix":"fixture-","scope":"read_write","revoked":false}],"total":1}`)
				default:
					t.Errorf("unexpected path %s", r.URL.Path)
					w.WriteHeader(404)
				}
			})
			catalog, err := driver.Catalog(context.Background())
			require.NoError(t, err)
			require.Equal(t, "100.12345678", catalog.Available.String())
			require.Equal(t, "12.12345678", catalog.Items[0].Price.String())
			require.Len(t, catalog.Items[0].Digest, 64)
			job, err := driver.Submit(context.Background(), `{"plan":"pro20x","format":"sub2api","price_version":12}`, "sub2-test-key")
			require.NoError(t, err)
			require.Equal(t, "review", job.Status)
			require.Equal(t, "2030-01-01T00:00:00Z", job.ExpiresAt.Format(time.RFC3339))
			order := &AccountProcurementOrder{TemplateVersion: driver.channel.Protocol.Version, SupplierStatus: job.Status, ResultReady: job.ResultReady}
			require.Equal(t, preset == "558669", procurementDeliveryReady(order))
			delivery, err := driver.Delivery(context.Background(), "task-1")
			require.NoError(t, err)
			require.Nil(t, delivery.LeaseExpiresAt, "token expiry never stands in for lease")
			require.Equal(t, "client", delivery.Credentials["client_id"])
			require.Equal(t, json.Number("1999999999"), delivery.Credentials["expires_at"])
			require.NotContains(t, delivery.Credentials, "groups")
			identity, err := driver.Identity(context.Background())
			require.NoError(t, err)
			if preset == "1208" {
				require.Equal(t, "100.25", identity.Available.String())
				require.Equal(t, 2, identityCalls)
			} else {
				require.Equal(t, "100.12345678", identity.Available.String())
				require.Zero(t, identityCalls)
			}
		})
	}
}

func TestAccountSupplierHTTPBoundaries(t *testing.T) {
	for _, tc := range []struct {
		name        string
		status      int
		body, retry string
		code        string
	}{
		{"redirect", 302, "fixture-secret-key", "", "http_302"},
		{"rate", 429, "fixture-secret-key", "60", "http_429"},
		{"truncated", 200, `{"available":`, "", "invalid_response"},
		{"large", 200, `{"padding":"` + strings.Repeat("x", supplierResponseLimit) + `"}`, "", "invalid_response"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			calls := 0
			driver := supplierTestDriver(t, "558669", func(w http.ResponseWriter, r *http.Request) {
				calls++
				w.Header().Set("Location", "/leak")
				w.Header().Set("Retry-After", tc.retry)
				w.WriteHeader(tc.status)
				fmt.Fprint(w, tc.body)
			})
			_, err := driver.Catalog(context.Background())
			var protocol *SupplierProtocolError
			require.ErrorAs(t, err, &protocol)
			require.Equal(t, tc.code, protocol.Code)
			require.NotContains(t, err.Error(), "fixture-secret-key")
			require.Equal(t, 1, calls)
			if tc.retry != "" {
				require.Equal(t, time.Minute, supplierNextDelay(err))
			}
		})
	}
	protocol, _, _ := supplierPreset("558669")
	for _, path := range []string{"https://other.test/catalog", "//other.test", "/../secrets", "/%2e%2e/secret", "/catalog?token=secret", "/catalog#fragment", "/x\\y"} {
		copy := protocol
		copy.CatalogPath = path
		require.Error(t, validateSupplierProtocol(copy), path)
	}
	protocol.JobFields = map[string]string{"schedulable": "any"}
	require.Error(t, validateSupplierProtocol(protocol))
	driver := supplierTestDriver(t, "558669", func(w http.ResponseWriter, r *http.Request) { t.Error("blocked private target must not be dialed") })
	driver.cfg = nil
	_, err := driver.Catalog(context.Background())
	require.Error(t, err)
}

func TestAccountSupplierControlledMappings(t *testing.T) {
	driver := supplierTestDriver(t, "558669", func(w http.ResponseWriter, r *http.Request) {
		fmt.Fprint(w, `{"wallet":{"credit":"20","held":"1"},"quotes":[{"sku":"pro","cost":"2.5","rev":8,"service":"refill","enabled":true,"terms":"terms"}]}`)
	})
	driver.channel.Protocol.CatalogFields = map[string]string{"available": "wallet.credit", "reserved": "wallet.held", "items": "quotes"}
	driver.channel.Protocol.QuoteFields = map[string]string{"plan": "sku", "price": "cost", "price_version": "rev"}
	require.NoError(t, validateSupplierProtocol(driver.channel.Protocol))
	catalog, err := driver.Catalog(context.Background())
	require.NoError(t, err)
	require.Equal(t, "2.5", catalog.Items[0].Price.String())
}

func TestAccountSupplierHTTPProxyTunnel(t *testing.T) {
	driver := supplierTestDriver(t, "558669", func(w http.ResponseWriter, r *http.Request) {
		require.Equal(t, "Bearer fixture-secret-key", r.Header.Get("Authorization"))
		require.Empty(t, r.Header.Get("Proxy-Authorization"))
		fmt.Fprint(w, `{"available":20,"reserved":0,"items":[{"service":"refill","plan":"pro","price":2,"price_version":1,"enabled":true}]}`)
	})
	proxy := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		require.Equal(t, http.MethodConnect, r.Method)
		require.Empty(t, r.Header.Get("Authorization"))
		require.Equal(t, "Basic dXNlcjpwYXNz", r.Header.Get("Proxy-Authorization"))
		upstream, err := net.DialTimeout("tcp", r.Host, time.Second)
		if err != nil {
			w.WriteHeader(502)
			return
		}
		connection, buffer, err := w.(http.Hijacker).Hijack()
		if err != nil {
			_ = upstream.Close()
			return
		}
		_, _ = buffer.WriteString("HTTP/1.1 200 Connection Established\r\n\r\n")
		_ = buffer.Flush()
		go func() { _, _ = io.Copy(upstream, connection); _ = upstream.Close(); _ = connection.Close() }()
		go func() { _, _ = io.Copy(connection, upstream); _ = upstream.Close(); _ = connection.Close() }()
	}))
	defer proxy.Close()
	driver.proxy = strings.Replace(proxy.URL, "http://", "http://user:pass@", 1)
	catalog, err := driver.Catalog(context.Background())
	require.NoError(t, err)
	require.Len(t, catalog.Items, 1)
}

func TestAccountProcurementBillingVersionOne(t *testing.T) {
	price := decimal.RequireFromString("12.5")
	quantity := 1
	for _, preset := range []string{"1208-v1", "558669-v1"} {
		order := &AccountProcurementOrder{TemplateVersion: preset, Plan: "pro", Price: price, QuoteVersion: 7}
		for _, tc := range []struct{ raw, state string }{{"consumed", "spent"}, {"charged", "spent"}, {"reserved", "reserved"}, {"held", "reserved"}, {"released", "released"}, {"refunded", "released"}, {"not_charged", "released"}, {"future_status", "unknown"}} {
			job := &SupplierJob{Status: "failed", BillingStatus: tc.raw}
			require.Equal(t, tc.state, procurementBillingState(job, order), preset+tc.raw)
		}
		job := &SupplierJob{Status: "failed"}
		require.Equal(t, "unknown", procurementBillingState(job, order))
		job.Service, job.Plan, job.Format, job.Quantity, job.Price, job.PriceVersion = "refill", "pro", "sub2api", &quantity, &price, 7
		want := "unknown"
		if preset == "1208-v1" {
			want = "released"
		}
		require.Equal(t, want, procurementBillingState(job, order))
	}
}

func TestAccountSupplierDecimalBounds(t *testing.T) {
	for _, value := range []string{"1e100000000", "1e-100000000", "-1", "1000000000000", "0.000000001"} {
		amount, err := decimal.NewFromString(value)
		require.NoError(t, err)
		require.False(t, supplierAmountValid(amount), value)
	}
	require.True(t, supplierAmountValid(decimal.RequireFromString("999999999999.12345678")))
}

func TestAccountProcurementForecastFreshnessAndLease(t *testing.T) {
	now := time.Now().UTC()
	soon := now.Add(time.Hour)
	later := now.Add(48 * time.Hour)
	rule := AccountProcurementRule{ID: 1, ReserveTarget: 3, ForecastHours: 24, MaxInFlight: 2}
	snapshot := &ProcurementHealthSnapshot{Version: "v1", Complete: true, ObservedAt: now, ValidUntil: now.Add(time.Minute), Accounts: []ProcurementAccountCapacity{{AccountID: 1, HealthyOAuth: true, Capacity: 100, LeaseExpiresAt: &later}, {AccountID: 2, HealthyOAuth: true, Capacity: 10, LeaseExpiresAt: &soon}, {AccountID: 3, HealthyOAuth: false, Capacity: 100, LeaseExpiresAt: &later}}}
	forecast := forecastProcurement(rule, snapshot, &ProcurementRuleState{InFlight: 1}, now)
	require.True(t, forecast.Known)
	require.Equal(t, 1, forecast.FutureReserve)
	require.Equal(t, 1, forecast.Deficit)
	snapshot.ValidUntil = now.Add(-time.Second)
	require.False(t, forecastProcurement(rule, snapshot, nil, now).Known)
	snapshot.ValidUntil = now.Add(time.Minute)
	snapshot.Accounts[0].LeaseExpiresAt = nil
	require.False(t, forecastProcurement(rule, snapshot, nil, now).Known)
}
