package main

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"regexp"
	"strconv"
	"strings"
	"time"
)

var (
	identifierRe = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9_.-]{0,159}$`)
	moneyRe      = regexp.MustCompile(`^[0-9]+(\.[0-9]{1,8})?$`)
)

var errInvalid = errors.New("invalid upstream document")

// ---------------------------------------------------------------------------
// catalog
// ---------------------------------------------------------------------------

type quoteOut struct {
	Service      string `json:"service"`
	Plan         string `json:"plan"`
	Price        string `json:"price"`
	PriceVersion int64  `json:"price_version"`
	Enabled      bool   `json:"enabled"`
	Terms        string `json:"terms"`
	Reason       string `json:"reason"`
}

type catalogOut struct {
	Available string     `json:"available"`
	Reserved  string     `json:"reserved"`
	Items     []quoteOut `json:"items"`
}

type vendorQuote struct {
	Service      string          `json:"service"`
	Plan         string          `json:"plan"`
	Price        json.RawMessage `json:"price"`
	PriceVersion int64           `json:"price_version"`
	Enabled      *bool           `json:"enabled"`
	Terms        string          `json:"terms"`
	Reason       string          `json:"reason"`
}

type vendorCatalog struct {
	Available json.RawMessage `json:"available"`
	Items     []vendorQuote   `json:"items"`
}

// normalizeCatalog turns a vendor catalog into supplier-v1. Vendors advertise
// both refill and recharge items; supplier-v1 only allows refill. The vendor
// balance is reported as "available" and the reserved amount comes from the
// optional account endpoint (supplier-v1 requires the field to exist).
func normalizeCatalog(raw []byte, reserved string) ([]byte, error) {
	var in vendorCatalog
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.UseNumber()
	if err := dec.Decode(&in); err != nil {
		return nil, errInvalid
	}
	available, err := money(in.Available)
	if err != nil {
		return nil, errInvalid
	}
	if reserved == "" {
		reserved = "0"
	}
	out := catalogOut{Available: available, Reserved: reserved, Items: make([]quoteOut, 0, len(in.Items))}
	seen := map[string]bool{}
	for _, item := range in.Items {
		if item.Service != "refill" {
			continue
		}
		if !identifierRe.MatchString(item.Plan) || item.PriceVersion <= 0 || item.Enabled == nil {
			return nil, errInvalid
		}
		price, err := money(item.Price)
		if err != nil {
			return nil, errInvalid
		}
		if len(item.Terms) > 16384 || len(item.Reason) > 4096 {
			return nil, errInvalid
		}
		key := item.Service + ":" + item.Plan
		if seen[key] {
			return nil, errInvalid
		}
		seen[key] = true
		out.Items = append(out.Items, quoteOut{
			Service:      "refill",
			Plan:         item.Plan,
			Price:        price,
			PriceVersion: item.PriceVersion,
			Enabled:      *item.Enabled,
			Terms:        item.Terms,
			Reason:       item.Reason,
		})
	}
	if len(out.Items) == 0 {
		return nil, fmt.Errorf("%w: no refill quote", errInvalid)
	}
	return json.Marshal(out)
}

// ---------------------------------------------------------------------------
// job
// ---------------------------------------------------------------------------

type supplierJob struct {
	ID                string `json:"id"`
	Status            string `json:"status"`
	Service           string `json:"service"`
	Plan              string `json:"plan"`
	Format            string `json:"format"`
	Quantity          int    `json:"quantity"`
	Price             string `json:"price"`
	PriceVersion      int64  `json:"price_version"`
	ResultReady       bool   `json:"result_ready"`
	EntitlementStatus string `json:"entitlement_status"`
	BillingStatus     string `json:"billing_status"`
	DeliveryVersion   int64  `json:"delivery_version"`
	Email             string `json:"email"`
	ExpiresAt         *int64 `json:"expires_at"`
}

type vendorJob struct {
	ID                string          `json:"id"`
	Status            string          `json:"status"`
	Plan              string          `json:"plan"`
	Price             json.RawMessage `json:"price"`
	PriceVersion      int64           `json:"price_version"`
	ResultReady       *bool           `json:"result_ready"`
	EntitlementStatus string          `json:"entitlement_status"`
	BillingStatus     string          `json:"billing_status"`
	DeliveryVersion   int64           `json:"delivery_version"`
	Email             string          `json:"email"`
	ExpiresAt         json.RawMessage `json:"expires_at"`
}

// normalizeJob fills the fields supplier-v1 requires but the vendor omits.
// Price, price_version and plan are passed through untouched: the main site
// compares them against its own order snapshot byte for byte.
func normalizeJob(raw []byte) (*supplierJob, error) {
	var in vendorJob
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.UseNumber()
	if err := dec.Decode(&in); err != nil {
		return nil, errInvalid
	}
	if !identifierRe.MatchString(in.ID) || !identifierRe.MatchString(in.Plan) {
		return nil, errInvalid
	}
	price, err := money(in.Price)
	if err != nil || in.PriceVersion <= 0 {
		return nil, errInvalid
	}
	status, ok := normalizeStatus(in.Status)
	if !ok {
		return nil, errInvalid
	}
	resultReady := in.ResultReady != nil && *in.ResultReady
	if resultReady && (status == "failed" || status == "unavailable") {
		return nil, errInvalid
	}
	expires, err := lease(in.ExpiresAt)
	if err != nil {
		return nil, errInvalid
	}
	job := &supplierJob{
		ID:                in.ID,
		Status:            status,
		Service:           "refill",
		Plan:              in.Plan,
		Format:            "sub2api",
		Quantity:          1,
		Price:             price,
		PriceVersion:      in.PriceVersion,
		ResultReady:       resultReady,
		EntitlementStatus: normalizeEntitlement(in.EntitlementStatus, resultReady),
		BillingStatus:     normalizeBilling(in.BillingStatus, status),
		DeliveryVersion:   in.DeliveryVersion,
		Email:             in.Email,
		ExpiresAt:         expires,
	}
	if job.ResultReady && job.DeliveryVersion < 1 {
		job.DeliveryVersion = 1
	}
	return job, nil
}

func normalizeStatus(raw string) (string, bool) {
	switch raw {
	case "queued", "processing", "review", "succeeded", "failed", "unavailable":
		return raw, true
	}
	return "", false
}

func normalizeEntitlement(raw string, resultReady bool) string {
	switch raw {
	case "confirmed":
		return "confirmed"
	case "rejected":
		return "rejected"
	case "pending":
		return "pending"
	}
	// Vendor "refreshing" and "review" both mean the entitlement is not yet
	// settled; supplier-v1 only knows pending/confirmed/rejected.
	return "pending"
}

func normalizeBilling(raw string, status string) string {
	switch raw {
	case "reserved", "consumed", "released":
		return raw
	}
	switch status {
	case "succeeded":
		return "consumed"
	case "failed", "unavailable":
		return "released"
	}
	return "reserved"
}

// ---------------------------------------------------------------------------
// delivery
// ---------------------------------------------------------------------------

type deliveryAccount struct {
	Name        string         `json:"name"`
	Platform    string         `json:"platform"`
	Type        string         `json:"type"`
	Credentials map[string]any `json:"credentials"`
	Extra       map[string]any `json:"extra"`
	ExpiresAt   any            `json:"expires_at"`
	AutoPause   bool           `json:"auto_pause_on_expired"`
}

type sub2apiData struct {
	Type        string            `json:"type"`
	Version     int               `json:"version"`
	OrderID     string            `json:"order_id"`
	DeliveryVer int64             `json:"delivery_version"`
	ExportedAt  string            `json:"exported_at,omitempty"`
	Proxies     []any             `json:"proxies"`
	Accounts    []deliveryAccount `json:"accounts"`
}

type cpaDoc struct {
	Type         string `json:"type"`
	Email        string `json:"email"`
	AccountID    string `json:"account_id"`
	AccessToken  string `json:"access_token"`
	RefreshToken string `json:"refresh_token"`
	IDToken      string `json:"id_token"`
	LastRefresh  string `json:"last_refresh"`
	Expired      string `json:"expired"`
}

// normalizeDelivery forces the vendor document into the only shape the main
// site admits: sub2api-data v1, one OpenAI OAuth account, bound to this order
// and delivery version. A vendor that answers with the CPA object instead is
// wrapped rather than rejected.
func normalizeDelivery(raw []byte, orderID string, version int64, now time.Time) ([]byte, string, error) {
	if version < 1 {
		version = 1
	}
	var probe struct {
		Type     string            `json:"type"`
		Accounts []json.RawMessage `json:"accounts"`
	}
	if json.Unmarshal(raw, &probe) != nil {
		return nil, "", errInvalid
	}

	if probe.Type != "sub2api-data" {
		doc, err := wrapCPA(raw, orderID, version, now)
		if err != nil {
			return nil, "", err
		}
		identity, _ := doc.Accounts[0].Credentials["email"].(string)
		data, err := json.Marshal(doc)
		if err != nil {
			return nil, "", errInvalid
		}
		return data, identity, nil
	}

	var doc sub2apiData
	if err := json.Unmarshal(raw, &doc); err != nil || len(doc.Accounts) != 1 {
		return nil, "", errInvalid
	}
	account := doc.Accounts[0]
	if account.Platform != "openai" || account.Type != "oauth" || account.Credentials == nil {
		return nil, "", errInvalid
	}
	access, _ := account.Credentials["access_token"].(string)
	email, _ := account.Credentials["email"].(string)
	email = strings.ToLower(strings.TrimSpace(email))
	if access == "" || !validEmail(email) {
		return nil, "", errInvalid
	}
	account.Credentials["email"] = email
	if account.Name == "" {
		account.Name = email
	}
	doc.Type = "sub2api-data"
	doc.Version = 1
	doc.OrderID = orderID
	doc.DeliveryVer = version
	doc.Accounts = []deliveryAccount{account}
	if doc.Proxies == nil {
		doc.Proxies = []any{}
	}
	out, err := json.Marshal(doc)
	if err != nil {
		return nil, "", errInvalid
	}
	return out, email, nil
}

func wrapCPA(raw []byte, orderID string, version int64, now time.Time) (*sub2apiData, error) {
	var cpa cpaDoc
	if err := json.Unmarshal(raw, &cpa); err != nil {
		return nil, errInvalid
	}
	email := strings.ToLower(strings.TrimSpace(cpa.Email))
	if cpa.AccessToken == "" || !validEmail(email) {
		return nil, errInvalid
	}
	credentials := map[string]any{"email": email, "access_token": cpa.AccessToken}
	for key, value := range map[string]string{
		"refresh_token": cpa.RefreshToken,
		"id_token":      cpa.IDToken,
		"account_id":    cpa.AccountID,
	} {
		if value != "" {
			credentials[key] = value
		}
	}
	var expiresAt any
	if cpa.Expired != "" {
		if at, err := time.Parse(time.RFC3339, cpa.Expired); err == nil {
			expiresAt = at.Unix()
		}
	}
	return &sub2apiData{
		Type:        "sub2api-data",
		Version:     1,
		OrderID:     orderID,
		DeliveryVer: version,
		ExportedAt:  now.UTC().Format(time.RFC3339),
		Proxies:     []any{},
		Accounts: []deliveryAccount{{
			Name:        email,
			Platform:    "openai",
			Type:        "oauth",
			Credentials: credentials,
			Extra:       map[string]any{},
			ExpiresAt:   expiresAt,
			AutoPause:   true,
		}},
	}, nil
}

// ---------------------------------------------------------------------------
// primitives
// ---------------------------------------------------------------------------

// money normalizes a JSON number or numeric string into the decimal string
// supplier-v1 expects. The literal is preserved: the main site compares the
// submitted price against its order snapshot, so rounding here would break it.
func money(raw json.RawMessage) (string, error) {
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 || string(trimmed) == "null" {
		return "", errInvalid
	}
	var literal string
	if trimmed[0] == '"' {
		var text string
		if json.Unmarshal(trimmed, &text) != nil {
			return "", errInvalid
		}
		literal = text
	} else {
		var num json.Number
		if json.Unmarshal(trimmed, &num) != nil {
			return "", errInvalid
		}
		literal = num.String()
	}
	if !moneyRe.MatchString(literal) {
		return "", errInvalid
	}
	value, err := strconv.ParseFloat(literal, 64)
	if err != nil || value < 0 || value >= 1e12 {
		return "", errInvalid
	}
	return literal, nil
}

// lease accepts Unix seconds or an RFC3339 string and returns Unix seconds.
func lease(raw json.RawMessage) (*int64, error) {
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 || string(trimmed) == "null" || string(trimmed) == `""` {
		return nil, nil
	}
	if trimmed[0] == '"' {
		var text string
		if json.Unmarshal(trimmed, &text) != nil {
			return nil, errInvalid
		}
		at, err := time.Parse(time.RFC3339, text)
		if err != nil {
			return nil, errInvalid
		}
		seconds := at.Unix()
		return checkLease(seconds)
	}
	var num json.Number
	if json.Unmarshal(trimmed, &num) != nil {
		return nil, errInvalid
	}
	seconds, err := num.Int64()
	if err != nil {
		return nil, errInvalid
	}
	return checkLease(seconds)
}

func checkLease(seconds int64) (*int64, error) {
	if seconds <= 0 || seconds > 253402300799 {
		return nil, errInvalid
	}
	return &seconds, nil
}

func validEmail(email string) bool {
	return len(email) <= 320 && strings.Contains(email, "@") && !strings.ContainsAny(email, "\r\n\x00 ")
}
