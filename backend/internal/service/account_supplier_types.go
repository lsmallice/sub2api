package service

import (
	"context"
	"time"

	"github.com/shopspring/decimal"
)

// The supplier contract is fixed: every connection speaks supplier-v1 at the
// endpoints below. There are no per-connection paths or field mappings.
type AccountSupplierProtocol struct {
	Preset       string `json:"preset"`
	Version      string `json:"version"`
	CatalogPath  string `json:"catalog_path"`
	SubmitPath   string `json:"submit_path"`
	StatusPath   string `json:"status_path"`
	DeliveryPath string `json:"delivery_path"`
}

type AccountSupplier struct {
	ID             int64                   `json:"id"`
	Revision       int64                   `json:"revision"`
	Name           string                  `json:"name"`
	Enabled        bool                    `json:"enabled"`
	BaseURL        string                  `json:"base_url"`
	Protocol       AccountSupplierProtocol `json:"protocol"`
	MaxConcurrency int                     `json:"max_concurrency"`
	// DefaultLeaseMinutes is this vendor's documented account lifetime, used
	// only when a delivery reports neither expires_at nor lease_expires_at.
	// Zero keeps the delivery in manual review (real_lease_unknown).
	DefaultLeaseMinutes int             `json:"default_lease_minutes"`
	WalletKey           string          `json:"wallet_key"`
	BudgetLimit    decimal.Decimal         `json:"budget_limit"`
	HasKey         bool                    `json:"has_key"`
	HasProxy       bool                    `json:"has_proxy"`
	KeyCipher      string                  `json:"-"`
	ProxyCipher    string                  `json:"-"`
}

type AccountSupplierInput struct {
	Revision       int64                    `json:"revision"`
	Name           string                   `json:"name"`
	Enabled        bool                     `json:"enabled"`
	BaseURL        string                   `json:"base_url"`
	Preset         string                   `json:"preset"`
	Protocol       *AccountSupplierProtocol `json:"protocol,omitempty"`
	APIKey         string                   `json:"api_key,omitempty"`
	ProxyURL       string                   `json:"proxy_url,omitempty"`
	ClearProxy     bool                     `json:"clear_proxy"`
	MaxConcurrency int                      `json:"max_concurrency"`
	// DefaultLeaseMinutes is the vendor's account lifetime in minutes, used
	// when the supplier reports no expiry. Zero leaves it unconfigured.
	DefaultLeaseMinutes int             `json:"default_lease_minutes"`
	BudgetLimit         decimal.Decimal `json:"budget_limit"`
}

type SupplierQuote struct {
	Service      string          `json:"service"`
	Plan         string          `json:"plan"`
	Price        decimal.Decimal `json:"price"`
	PriceVersion int64           `json:"price_version"`
	Enabled      bool            `json:"enabled"`
	Terms        string          `json:"terms"`
	Reason       string          `json:"reason,omitempty"`
	Digest       string          `json:"digest"`
}

type SupplierCatalog struct {
	Available decimal.Decimal `json:"available"`
	Reserved  decimal.Decimal `json:"reserved"`
	Items     []SupplierQuote `json:"items"`
	FetchedAt time.Time       `json:"fetched_at"`
}

type SupplierIdentity struct {
	Supported  bool            `json:"supported"`
	CustomerID string          `json:"customer_id,omitempty"`
	Available  decimal.Decimal `json:"available"`
	Held       decimal.Decimal `json:"held"`
	Balance    decimal.Decimal `json:"balance"`
	KeyScope   string          `json:"key_scope,omitempty"`
	ExpiresAt  *time.Time      `json:"expires_at,omitempty"`
}

type SupplierJob struct {
	ID                string           `json:"id"`
	Status            string           `json:"status"`
	Service           string           `json:"service"`
	Plan              string           `json:"plan"`
	Format            string           `json:"format"`
	Quantity          *int             `json:"quantity"`
	Price             *decimal.Decimal `json:"price"`
	PriceVersion      int64            `json:"price_version"`
	ResultReady       bool             `json:"result_ready"`
	EntitlementStatus string           `json:"entitlement_status"`
	BillingStatus     string           `json:"billing_status"`
	DeliveryVersion   int64            `json:"delivery_version"`
	Email             string           `json:"email"`
	ExpiresAt         *time.Time       `json:"expires_at"`
}

type SupplierDelivery struct {
	OrderID        string
	Version        int64
	Identity       string
	Credentials    map[string]any
	LeaseExpiresAt *time.Time
}

// Driver has no database or account lifecycle responsibilities.
type AccountSupplierDriver interface {
	Catalog(context.Context) (*SupplierCatalog, error)
	Identity(context.Context) (*SupplierIdentity, error)
	Submit(context.Context, string, string) (*SupplierJob, error)
	Status(context.Context, string) (*SupplierJob, error)
	Delivery(context.Context, string) (*SupplierDelivery, error)
}

type AccountSupplierRepository interface {
	List(context.Context) ([]AccountSupplier, error)
	Get(context.Context, int64) (*AccountSupplier, error)
	Save(context.Context, *AccountSupplier) error
}

// Snapshot explicitly includes encrypted secret fields excluded from UI JSON.
type supplierOrderConnection struct {
	Channel     AccountSupplier `json:"channel"`
	KeyCipher   string          `json:"key_cipher"`
	ProxyCipher string          `json:"proxy_cipher"`
}
