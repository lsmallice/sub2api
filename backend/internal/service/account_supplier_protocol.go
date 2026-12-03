package service

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"reflect"
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/config"
	"github.com/Wei-Shaw/sub2api/internal/util/urlvalidator"
	"github.com/shopspring/decimal"
)

const supplierResponseLimit = 2 << 20
const AccountSupplierStandardVersion = "supplier-v1"

func AccountSupplierStandardProtocol() AccountSupplierProtocol {
	return AccountSupplierProtocol{Preset: "standard", Version: AccountSupplierStandardVersion, CatalogPath: "/catalog", SubmitPath: "/refills", StatusPath: "/refills/{id}", DeliveryPath: "/refills/{id}/delivery"}
}

var supplierIdentifier = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9_.-]{0,159}$`)
var supplierFieldPath = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_]*(\.[A-Za-z_][A-Za-z0-9_]*){0,7}$`)
var supplierState = regexp.MustCompile(`^[a-z][a-z0-9_]{0,63}$`)

func AccountSupplierPresets() []AccountSupplierProtocol {
	return []AccountSupplierProtocol{AccountSupplierStandardProtocol()}
}

// Legacy protocols are retained only for immutable, already-created orders.
func legacyAccountSupplierProtocols() []AccountSupplierProtocol {
	common := AccountSupplierProtocol{CatalogPath: "/catalog", SubmitPath: "/refills", StatusPath: "/refills/{id}", DeliveryPath: "/refills/{id}/delivery"}
	a, b := common, common
	a.Preset, a.Version = "1208", "1208-v1"
	a.IdentityPath, a.KeysPath = "/api/customer/refund-studio/v1/me", "/api/customer/refund-studio/v1/keys"
	b.Preset, b.Version = "558669", "558669-v1"
	return []AccountSupplierProtocol{a, b}
}

func supplierPreset(name string) (AccountSupplierProtocol, string, error) {
	if name == "standard" {
		return AccountSupplierStandardProtocol(), "", nil
	}
	for _, p := range legacyAccountSupplierProtocols() {
		if p.Preset == name {
			base := "https://pro.llmrefund.com/api/customer/developer/v1"
			if name == "558669" {
				base = "https://gptpro.558669.xyz/api/customer/developer/v1"
			}
			return p, base, nil
		}
	}
	return AccountSupplierProtocol{}, "", procurementInvalid("unsupported supplier preset")
}

func validateSupplierProtocol(p AccountSupplierProtocol) error {
	if p.Preset == "standard" {
		if !reflect.DeepEqual(p, AccountSupplierStandardProtocol()) {
			return procurementInvalid("supplier-v1 uses fixed endpoints and fields; use an external adapter for other protocols")
		}
		return nil
	}
	base, _, err := supplierPreset(p.Preset)
	if err != nil || p.Version != base.Version {
		return procurementInvalid("unknown protocol version")
	}
	for _, item := range []struct {
		value string
		order bool
	}{{p.CatalogPath, false}, {p.SubmitPath, false}, {p.StatusPath, true}, {p.DeliveryPath, true}, {p.IdentityPath, false}, {p.KeysPath, false}} {
		if item.value == "" && !item.order {
			continue
		}
		path := strings.ReplaceAll(item.value, "{id}", "order-id")
		if !strings.HasPrefix(path, "/") || strings.HasPrefix(path, "//") || len(path) > 300 || strings.ContainsAny(path, "%?#\\\r\n{}") || strings.Contains(path, "..") || strings.Contains(path, ":") {
			return procurementInvalid("invalid supplier endpoint path")
		}
		if item.order && strings.Count(item.value, "{id}") != 1 {
			return procurementInvalid("supplier order path must contain one {id}")
		}
	}
	if p.CatalogPath == "" || p.SubmitPath == "" || (p.Preset == "558669" && (p.IdentityPath != "" || p.KeysPath != "")) || (p.Preset == "1208" && (p.IdentityPath == "" || p.KeysPath == "")) {
		return procurementInvalid("unsupported supplier capability")
	}
	for _, group := range []struct {
		fields  map[string]string
		allowed string
	}{
		{p.CatalogFields, "available reserved items"},
		{p.QuoteFields, "service plan price price_version enabled terms reason"},
		{p.JobFields, "id status service plan format quantity price price_version result_ready entitlement_status billing_status delivery_version email expires_at"},
		{p.DeliveryFields, "type version accounts"},
	} {
		for field, path := range group.fields {
			if !strings.Contains(" "+group.allowed+" ", " "+field+" ") || !supplierFieldPath.MatchString(path) || len(path) > 128 {
				return procurementInvalid("unsupported supplier field mapping")
			}
		}
	}
	return nil
}

// SupplierProtocolError never includes provider error bodies, URLs or tokens.
// A transport/HTTP error is uncertain, including 409, 5xx and a lost response.
// Only a validated task status can authorize automatic replacement.
type SupplierProtocolError struct {
	Code       string
	HTTPStatus int
	RetryAfter time.Duration
}

func (e *SupplierProtocolError) Error() string { return "supplier " + e.Code }

type accountSupplierHTTPDriver struct {
	channel AccountSupplier
	token   string
	proxy   string
	cfg     *config.Config
}

func supplierNextDelay(err error) time.Duration {
	delay := 20 * time.Second
	var protocol *SupplierProtocolError
	if errors.As(err, &protocol) && protocol.RetryAfter > delay {
		delay = protocol.RetryAfter
	}
	if delay > 24*time.Hour {
		return 24 * time.Hour
	}
	return delay
}

func supplierRetryAfter(raw string) time.Duration {
	if seconds, err := strconv.ParseInt(raw, 10, 64); err == nil && seconds > 0 {
		if seconds > 86400 {
			seconds = 86400
		}
		return time.Duration(seconds) * time.Second
	}
	if at, err := http.ParseTime(raw); err == nil {
		delay := time.Until(at)
		if delay < 0 {
			return 0
		}
		if delay > 24*time.Hour {
			return 24 * time.Hour
		}
		return delay
	}
	return 0
}

func (d *accountSupplierHTTPDriver) request(ctx context.Context, method, path, key, body string, identity bool) (json.RawMessage, error) {
	base := strings.TrimRight(d.channel.BaseURL, "/")
	if identity {
		u, err := url.Parse(base)
		if err != nil {
			return nil, &SupplierProtocolError{Code: "invalid_target"}
		}
		base = u.Scheme + "://" + u.Host
	}
	target, err := ValidateOperatorOutboundURL(d.cfg, "supplier", base+path)
	if err != nil {
		return nil, &SupplierProtocolError{Code: "target_rejected"}
	}
	policy := urlvalidator.OutboundPolicy{AllowPrivate: outboundPolicyAllowsPrivateTargets(d.cfg)}
	client := urlvalidator.NewSafeHTTPClient(policy, urlvalidator.HTTPClientOptions{Timeout: 25 * time.Second, TLSHandshakeTimeout: 8 * time.Second, ResponseHeaderTimeout: 20 * time.Second, MaxIdleConnsPerHost: 1})
	transport := client.Transport.(*http.Transport)
	defer transport.CloseIdleConnections()
	client.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
	parsed, _ := url.Parse(target)
	originalHost := parsed.Host
	if d.proxy != "" {
		proxyURL, err := validateUpstreamProxyURL(ctx, d.proxy, policy.AllowPrivate)
		if err != nil {
			return nil, &SupplierProtocolError{Code: "proxy_rejected"}
		}
		proxyParsed, _ := url.Parse(proxyURL)
		transport.Proxy = nil
		transport.DialContext = supplierProxyDialContext(proxyParsed, policy)
	}
	req, err := http.NewRequestWithContext(ctx, method, parsed.String(), strings.NewReader(body))
	if err != nil {
		return nil, &SupplierProtocolError{Code: "request_invalid"}
	}
	req.Host = originalHost
	req.Header.Set("Authorization", "Bearer "+d.token)
	req.Header.Set("Accept", "application/json")
	req.Header.Set("User-Agent", "Sub2API-Procurement-Beta/1")
	if d.channel.Protocol.Version == AccountSupplierStandardVersion {
		req.Header.Set("X-Account-Supplier-Protocol", "1")
	}
	if method == http.MethodPost {
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("Idempotency-Key", key)
		// net/http may replay an idempotent POST on a stale pooled connection.
		// Worker recovery alone owns retries of our immutable submission.
		req.GetBody = nil
	}
	resp, err := client.Do(req)
	if err != nil {
		return nil, &SupplierProtocolError{Code: "connection_uncertain"}
	}
	defer resp.Body.Close()
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		code := fmt.Sprintf("http_%d", resp.StatusCode)
		if resp.StatusCode == http.StatusConflict {
			code = "quote_or_order_conflict"
		}
		return nil, &SupplierProtocolError{Code: code, HTTPStatus: resp.StatusCode, RetryAfter: supplierRetryAfter(resp.Header.Get("Retry-After"))}
	}
	data, err := io.ReadAll(io.LimitReader(resp.Body, supplierResponseLimit+1))
	if err != nil || len(data) > supplierResponseLimit || !json.Valid(data) {
		return nil, &SupplierProtocolError{Code: "invalid_response"}
	}
	return data, nil
}

func supplierRemap(raw json.RawMessage, fields map[string]string) (json.RawMessage, error) {
	var object map[string]json.RawMessage
	if err := json.Unmarshal(raw, &object); err != nil || object == nil {
		return nil, &SupplierProtocolError{Code: "invalid_response"}
	}
	for key, path := range fields {
		value := raw
		for _, part := range strings.Split(path, ".") {
			var node map[string]json.RawMessage
			if json.Unmarshal(value, &node) != nil {
				value = nil
				break
			}
			value = node[part]
		}
		if value == nil {
			delete(object, key)
		} else {
			object[key] = value
		}
	}
	return json.Marshal(object)
}

func supplierAmountValid(amount decimal.Decimal) bool {
	// Bound the exponent before comparison/rescaling: a tiny JSON value such
	// as 1e100000000 must not trigger an unbounded big.Int allocation.
	return amount.Exponent() >= -8 && amount.Exponent() <= 12 && !amount.IsNegative() && amount.LessThan(decimal.NewFromInt(1_000_000_000_000))
}

func (d *accountSupplierHTTPDriver) Catalog(ctx context.Context) (*SupplierCatalog, error) {
	started := time.Now().UTC()
	raw, err := d.request(ctx, http.MethodGet, d.channel.Protocol.CatalogPath, "", "", false)
	if err != nil {
		return nil, err
	}
	raw, err = supplierRemap(raw, d.channel.Protocol.CatalogFields)
	if err != nil {
		return nil, err
	}
	var doc struct {
		Available *decimal.Decimal  `json:"available"`
		Reserved  *decimal.Decimal  `json:"reserved"`
		Items     []json.RawMessage `json:"items"`
	}
	if json.Unmarshal(raw, &doc) != nil || doc.Available == nil || doc.Reserved == nil || !supplierAmountValid(*doc.Available) || !supplierAmountValid(*doc.Reserved) || len(doc.Items) == 0 || len(doc.Items) > 500 {
		return nil, &SupplierProtocolError{Code: "invalid_catalog"}
	}
	catalog := &SupplierCatalog{Available: *doc.Available, Reserved: *doc.Reserved, FetchedAt: started, Items: make([]SupplierQuote, 0, len(doc.Items))}
	seen := map[string]bool{}
	for _, item := range doc.Items {
		item, err = supplierRemap(item, d.channel.Protocol.QuoteFields)
		if err != nil {
			return nil, err
		}
		var q SupplierQuote
		var presence struct {
			Price   *decimal.Decimal `json:"price"`
			Enabled *bool            `json:"enabled"`
		}
		if json.Unmarshal(item, &q) != nil || json.Unmarshal(item, &presence) != nil || presence.Price == nil || presence.Enabled == nil || !supplierIdentifier.MatchString(q.Plan) || !supplierAmountValid(q.Price) || q.PriceVersion <= 0 || len(q.Terms) > 16384 || len(q.Reason) > 4096 || seen[q.Service+":"+q.Plan] || d.channel.Protocol.Version == AccountSupplierStandardVersion && q.Service != "refill" {
			return nil, &SupplierProtocolError{Code: "invalid_quote"}
		}
		seen[q.Service+":"+q.Plan] = true
		q.Digest = ""
		canonical, _ := json.Marshal(q)
		hash := sha256.Sum256(canonical)
		q.Digest = hex.EncodeToString(hash[:])
		catalog.Items = append(catalog.Items, q)
	}
	return catalog, nil
}

func supplierLease(raw json.RawMessage, rfc3339 bool) (*time.Time, error) {
	if len(raw) == 0 || string(raw) == "null" || string(raw) == `""` {
		return nil, nil
	}
	var seconds int64
	if err := json.Unmarshal(raw, &seconds); err != nil {
		var text string
		if !rfc3339 || json.Unmarshal(raw, &text) != nil {
			return nil, errors.New("invalid lease")
		}
		value, err := time.Parse(time.RFC3339Nano, text)
		if err != nil {
			return nil, errors.New("invalid lease")
		}
		seconds = value.Unix()
	}
	if seconds <= 0 || seconds > 253402300799 {
		return nil, errors.New("invalid lease")
	}
	at := time.Unix(seconds, 0).UTC()
	return &at, nil
}

func (d *accountSupplierHTTPDriver) decodeJob(raw json.RawMessage) (*SupplierJob, error) {
	var envelope map[string]json.RawMessage
	if json.Unmarshal(raw, &envelope) != nil {
		return nil, &SupplierProtocolError{Code: "invalid_job"}
	}
	if wrapped, ok := envelope["job"]; ok {
		if d.channel.Protocol.Version == AccountSupplierStandardVersion {
			return nil, &SupplierProtocolError{Code: "invalid_job"}
		}
		if len(wrapped) == 0 || string(wrapped) == "null" {
			return nil, &SupplierProtocolError{Code: "invalid_job"}
		}
		raw = wrapped
	}
	raw, err := supplierRemap(raw, d.channel.Protocol.JobFields)
	if err != nil {
		return nil, err
	}
	var fields map[string]json.RawMessage
	_ = json.Unmarshal(raw, &fields)
	lease, err := supplierLease(fields["expires_at"], d.channel.Protocol.Preset != "1208")
	if err != nil {
		return nil, &SupplierProtocolError{Code: "invalid_lease"}
	}
	delete(fields, "expires_at")
	raw, _ = json.Marshal(fields)
	var job SupplierJob
	if json.Unmarshal(raw, &job) != nil || !supplierIdentifier.MatchString(job.ID) || job.DeliveryVersion < 0 {
		return nil, &SupplierProtocolError{Code: "invalid_job"}
	}
	if job.Price != nil && !supplierAmountValid(*job.Price) {
		return nil, &SupplierProtocolError{Code: "invalid_job"}
	}
	if !supplierState.MatchString(job.Status) || (job.BillingStatus != "" && !supplierState.MatchString(job.BillingStatus)) || (job.EntitlementStatus != "" && !supplierState.MatchString(job.EntitlementStatus)) || len(job.Email) > 320 {
		return nil, &SupplierProtocolError{Code: "invalid_job"}
	}
	job.ExpiresAt = lease
	if d.channel.Protocol.Version == AccountSupplierStandardVersion {
		var ready *bool
		_ = json.Unmarshal(fields["result_ready"], &ready)
		if ready == nil || !validStandardSupplierJob(&job) {
			return nil, &SupplierProtocolError{Code: "invalid_job"}
		}
	}
	return &job, nil
}

func validStandardSupplierJob(job *SupplierJob) bool {
	if job.Service != "refill" || !supplierIdentifier.MatchString(job.Plan) || job.Format != "sub2api" || job.Quantity == nil || *job.Quantity != 1 || job.Price == nil || job.PriceVersion <= 0 || !supplierAmountValid(*job.Price) {
		return false
	}
	switch job.Status {
	case "queued", "processing", "review", "succeeded", "failed", "unavailable":
	default:
		return false
	}
	switch job.EntitlementStatus {
	case "pending", "confirmed", "rejected":
	default:
		return false
	}
	switch job.BillingStatus {
	case "reserved", "consumed", "released":
	default:
		return false
	}
	if job.ResultReady && (job.DeliveryVersion < 1 || job.Status == "failed" || job.Status == "unavailable" || !strings.Contains(job.Email, "@") || strings.ContainsAny(job.Email, "\r\n\x00 ")) {
		return false
	}
	return true
}

func (d *accountSupplierHTTPDriver) Submit(ctx context.Context, body, key string) (*SupplierJob, error) {
	if len(body) > 16384 || !json.Valid([]byte(body)) || !supplierIdentifier.MatchString(key) {
		return nil, &SupplierProtocolError{Code: "invalid_submission"}
	}
	raw, err := d.request(ctx, http.MethodPost, d.channel.Protocol.SubmitPath, key, body, false)
	if err != nil {
		return nil, err
	}
	return d.decodeJob(raw)
}

func (d *accountSupplierHTTPDriver) Status(ctx context.Context, id string) (*SupplierJob, error) {
	if !supplierIdentifier.MatchString(id) {
		return nil, &SupplierProtocolError{Code: "invalid_order_id"}
	}
	raw, err := d.request(ctx, http.MethodGet, strings.Replace(d.channel.Protocol.StatusPath, "{id}", id, 1), "", "", false)
	if err != nil {
		return nil, err
	}
	return d.decodeJob(raw)
}

func (d *accountSupplierHTTPDriver) Delivery(ctx context.Context, id string) (*SupplierDelivery, error) {
	if !supplierIdentifier.MatchString(id) {
		return nil, &SupplierProtocolError{Code: "invalid_order_id"}
	}
	raw, err := d.request(ctx, http.MethodGet, strings.Replace(d.channel.Protocol.DeliveryPath, "{id}", id, 1), "", "", false)
	if err != nil {
		return nil, err
	}
	raw, err = supplierRemap(raw, d.channel.Protocol.DeliveryFields)
	if err != nil {
		return nil, err
	}
	var doc struct {
		OrderID         string `json:"order_id"`
		DeliveryVersion int64  `json:"delivery_version"`
		Type            string `json:"type"`
		Version         int    `json:"version"`
		Accounts        []struct {
			Platform    string          `json:"platform"`
			Type        string          `json:"type"`
			Credentials map[string]any  `json:"credentials"`
			ExpiresAt   json.RawMessage `json:"expires_at"`
		} `json:"accounts"`
	}
	decoder := json.NewDecoder(bytes.NewReader(raw))
	decoder.UseNumber()
	if decoder.Decode(&doc) != nil || (doc.Type != "" && doc.Type != "sub2api-data") || (doc.Version != 0 && doc.Version != 1) || len(doc.Accounts) != 1 || doc.Accounts[0].Platform != PlatformOpenAI || doc.Accounts[0].Type != AccountTypeOAuth {
		return nil, &SupplierProtocolError{Code: "invalid_delivery"}
	}
	if d.channel.Protocol.Version == AccountSupplierStandardVersion && (doc.Type != "sub2api-data" || doc.Version != 1 || doc.OrderID != id || doc.DeliveryVersion < 1) {
		return nil, &SupplierProtocolError{Code: "delivery_order_mismatch"}
	}
	a := doc.Accounts[0]
	access, _ := a.Credentials["access_token"].(string)
	email, _ := a.Credentials["email"].(string)
	email = strings.ToLower(strings.TrimSpace(email))
	if access == "" || len(access) > 65536 || len(email) > 320 || !strings.Contains(email, "@") || strings.ContainsAny(email, "\r\n\x00 ") {
		return nil, &SupplierProtocolError{Code: "invalid_delivery_identity"}
	}
	lease, err := supplierLease(a.ExpiresAt, d.channel.Protocol.Preset != "1208")
	if err != nil {
		return nil, &SupplierProtocolError{Code: "invalid_lease"}
	}
	// Supplier-controlled settings/proxies/extra never cross the admission boundary.
	credentials := map[string]any{"email": email}
	for _, key := range []string{"access_token", "refresh_token", "id_token", "client_id", "expires_at", "plan_type", "account_id", "chatgpt_account_id", "chatgpt_user_id", "organization_id", "token_type"} {
		if value, ok := a.Credentials[key]; ok {
			switch value.(type) {
			case string, json.Number:
				credentials[key] = value
			default:
				return nil, &SupplierProtocolError{Code: "invalid_credentials"}
			}
		}
	}
	return &SupplierDelivery{Identity: email, Credentials: credentials, LeaseExpiresAt: lease, OrderID: doc.OrderID, Version: doc.DeliveryVersion}, nil
}

func (d *accountSupplierHTTPDriver) Identity(ctx context.Context) (*SupplierIdentity, error) {
	if d.channel.Protocol.Preset != "1208" {
		catalog, err := d.Catalog(ctx)
		if err != nil {
			return nil, err
		}
		return &SupplierIdentity{Available: catalog.Available, Held: catalog.Reserved, Balance: catalog.Available.Add(catalog.Reserved)}, nil
	}
	raw, err := d.request(ctx, http.MethodGet, d.channel.Protocol.IdentityPath, "", "", true)
	if err != nil {
		return nil, err
	}
	var wallet struct {
		ID        string           `json:"id"`
		Available *decimal.Decimal `json:"available"`
		Held      *decimal.Decimal `json:"held"`
		Balance   *decimal.Decimal `json:"balance"`
	}
	if json.Unmarshal(raw, &wallet) != nil || wallet.Available == nil || wallet.Held == nil || wallet.Balance == nil || !supplierAmountValid(*wallet.Available) || !supplierAmountValid(*wallet.Held) || !supplierAmountValid(*wallet.Balance) {
		return nil, &SupplierProtocolError{Code: "invalid_wallet"}
	}
	unit := decimal.NewFromInt(100)
	identity := &SupplierIdentity{Supported: true, CustomerID: wallet.ID, Available: wallet.Available.Div(unit), Held: wallet.Held.Div(unit), Balance: wallet.Balance.Div(unit)}
	for page := 1; page <= 5; page++ {
		raw, err = d.request(ctx, http.MethodGet, d.channel.Protocol.KeysPath+fmt.Sprintf("?page=%d&page_size=100", page), "", "", true)
		if err != nil {
			return nil, err
		}
		var keys struct {
			Items []struct {
				Prefix    string     `json:"prefix"`
				Scope     string     `json:"scope"`
				Revoked   bool       `json:"revoked"`
				ExpiresAt *time.Time `json:"expires_at"`
			} `json:"items"`
			Total int `json:"total"`
		}
		if json.Unmarshal(raw, &keys) != nil || len(keys.Items) > 100 {
			return nil, &SupplierProtocolError{Code: "invalid_identity"}
		}
		for _, key := range keys.Items {
			if key.Prefix != "" && strings.HasPrefix(d.token, key.Prefix) && !key.Revoked {
				identity.KeyScope, identity.ExpiresAt = key.Scope, key.ExpiresAt
				return identity, nil
			}
		}
		if page*100 >= keys.Total {
			break
		}
	}
	return identity, nil
}
