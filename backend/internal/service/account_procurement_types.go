package service

import (
	"context"
	"encoding/json"
	"time"

	"github.com/shopspring/decimal"
)

// AccountProcurementOperations is implemented by account operations. Procurement
// never changes account health, schedulability, group membership or fallback.
type AccountProcurementOperations interface {
	ProcurementHealthSnapshot(context.Context, int64) (*ProcurementHealthSnapshot, error)
	ValidateProcurementAdmission(context.Context, json.RawMessage) error
	// Resolve freezes policy only. It must not persist a snapshot or allocate
	// an address: the subsequent reservation can still lose a race or fail.
	ResolveProcurementAdmission(context.Context, json.RawMessage) (json.RawMessage, error)
	// Bind is idempotent by durable order ID and exact immutable intent. It
	// persists the admission contract without allocating delivery resources.
	BindProcurementAdmission(context.Context, string, json.RawMessage) error
	AdmitProcurementDelivery(context.Context, ProcurementAdmission) (*ProcurementAdmissionResult, error)
}

type ProcurementHealthSnapshot struct {
	Version    string                       `json:"version"`
	ObservedAt time.Time                    `json:"observed_at"`
	ValidUntil time.Time                    `json:"valid_until"`
	Complete   bool                         `json:"complete"`
	Accounts   []ProcurementAccountCapacity `json:"accounts"`
}

type ProcurementAccountCapacity struct {
	AccountID      int64      `json:"account_id"`
	HealthyOAuth   bool       `json:"healthy_oauth"`
	Capacity       int        `json:"capacity"`
	// InUse is the account's current in-flight concurrency, read from the
	// shared concurrency counters at snapshot time. Zero means idle; a missing
	// load reading also reads as zero, so capacity ratios stay conservative.
	InUse int `json:"in_use"`
	// QuotaHeadroomPercent is the remaining Codex quota percentage (0-100).
	// Nil means the quota snapshot is missing or stale; such an account is
	// never excluded from the reserve on quota grounds.
	QuotaHeadroomPercent *int       `json:"quota_headroom_percent"`
	LeaseExpiresAt       *time.Time `json:"lease_expires_at"`
}

// Credentials come exclusively from the validated supplier document. Snapshot
// is resolved before payment and must bypass ApplyOAuthDefaults on admission.
// An operation must dedupe by OrderID and verify SupplierOrderID and Identity
// on every version update, preserving the original lease and manual settings.
type ProcurementAdmission struct {
	OrderID         string          `json:"order_id"`
	ChannelID       int64           `json:"channel_id"`
	SupplierOrderID string          `json:"supplier_order_id"`
	DeliveryVersion int64           `json:"delivery_version"`
	Identity        string          `json:"identity"`
	LeaseExpiresAt  *time.Time      `json:"lease_expires_at"`
	Snapshot        json.RawMessage `json:"-"`
	Credentials     map[string]any  `json:"-"`
}

type ProcurementAdmissionResult struct {
	AccountID int64  `json:"account_id"`
	State     string `json:"state"` // admitted, pending_admission or manual_review
	Reason    string `json:"reason,omitempty"`
}

type AccountProcurementConfig struct {
	PurchasingEnabled bool  `json:"purchasing_enabled"`
	AutomationEnabled bool  `json:"automation_enabled"`
	Revision          int64 `json:"revision"`
}

type AccountProcurementRule struct {
	ID                  int64           `json:"id"`
	Revision            int64           `json:"revision"`
	Name                string          `json:"name"`
	Enabled             bool            `json:"enabled"`
	GroupID             int64           `json:"group_id"`
	ReserveTarget       int             `json:"reserve_target"`
	ForecastHours       int             `json:"forecast_hours"`
	MaxInFlight         int             `json:"max_in_flight"`
	// CapacityUsedPercent triggers one purchase when in-flight concurrency
	// across the group's healthy accounts reaches this percentage of their
	// total capacity. Zero keeps the documented default.
	CapacityUsedPercent int `json:"capacity_used_percent"`
	// CapacityObservedSeconds requires that pressure to hold for this long
	// before it can buy, so one burst of traffic does not trigger a purchase.
	// Zero keeps the documented default.
	CapacityObservedSeconds int `json:"capacity_observed_seconds"`
	// QuotaRemainingPercent drops an account from the reserve once its Codex
	// quota headroom falls to this percentage or below.
	QuotaRemainingPercent int `json:"quota_remaining_percent"`
	// LeaseRemainingMinutes drops an account from the reserve once its lease
	// has this little time left, so a purchase lands before the lease dies.
	LeaseRemainingMinutes int `json:"lease_remaining_minutes"`
	// MaxHealthyAccounts caps how many healthy accounts a rule will maintain.
	// Zero means the account-count target alone decides.
	MaxHealthyAccounts  int             `json:"max_healthy_accounts"`
	UnblockAfterMinutes int             `json:"unblock_after_minutes"`
	ChannelID           int64           `json:"channel_id"`
	BackupChannelID     int64           `json:"backup_channel_id,omitempty"`
	ProcurementFailover bool            `json:"procurement_failover"`
	Plan                string          `json:"plan"`
	BackupPlan          string          `json:"backup_plan,omitempty"`
	MaxUnitPrice        decimal.Decimal `json:"max_unit_price"`
	AdmissionOverrides  json.RawMessage `json:"admission_overrides"`
}

type AccountProcurementPurchase struct {
	RequestID          string          `json:"request_id"`
	ChannelID          int64           `json:"channel_id"`
	Plan               string          `json:"plan"`
	QuoteVersion       int64           `json:"quote_version"`
	QuoteDigest        string          `json:"quote_digest"`
	MaxUnitPrice       decimal.Decimal `json:"max_unit_price"`
	AdmissionOverrides json.RawMessage `json:"admission_overrides"`
	Confirm            bool            `json:"confirm"`
	routingDecisionID  string
}

type AccountProcurementForecast struct {
	RuleID        int64  `json:"rule_id"`
	Known         bool   `json:"known"`
	Reason        string `json:"reason,omitempty"`
	Snapshot      string `json:"snapshot"`
	FutureReserve int    `json:"future_reserve"`
	InFlight      int    `json:"in_flight"`
	Deficit       int    `json:"deficit"`
	// Trigger names the condition that produced the deficit when it is
	// positive: target, lease, quota or capacity.
	Trigger string `json:"trigger,omitempty"`
}

type AccountProcurementOrder struct {
	ID                    string          `json:"id"`
	RequestID             string          `json:"request_id"`
	RequestFingerprint    string          `json:"request_fingerprint"`
	RoutingDecisionID     string          `json:"routing_decision_id,omitempty"`
	RuleID                int64           `json:"rule_id,omitempty"`
	RuleRevision          int64           `json:"rule_revision,omitempty"`
	ReplacementFor        string          `json:"replacement_for,omitempty"`
	Manual                bool            `json:"manual"`
	// Trigger records why an automated order was placed: target, lease, quota
	// or capacity. Empty means manual or pre-attribution.
	Trigger               string          `json:"trigger"`
	ChannelID             int64           `json:"channel_id"`
	ChannelRevision       int64           `json:"channel_revision"`
	ChannelName           string          `json:"channel_name"`
	TemplateVersion       string          `json:"template_version"`
	WalletKey             string          `json:"wallet_key"`
	Plan                  string          `json:"plan"`
	Price                 decimal.Decimal `json:"price"`
	QuoteVersion          int64           `json:"quote_version"`
	QuoteDigest           string          `json:"quote_digest"`
	Terms                 string          `json:"terms"`
	IdempotencyKey        string          `json:"idempotency_key"`
	SubmissionBody        string          `json:"submission_body"`
	AdmissionSnapshot     json.RawMessage `json:"admission_snapshot"`
	AdmissionBindingState string          `json:"admission_binding_state"` // pending, bound
	AdmissionBoundAt      *time.Time      `json:"admission_bound_at"`
	HealthObservedAt      time.Time       `json:"health_observed_at"`
	HealthValidUntil      time.Time       `json:"health_valid_until"`
	ChannelSnapshotCipher string          `json:"-"`
	SupplierOrderID       string          `json:"supplier_order_id"`
	SupplierStatus        string          `json:"supplier_status"`
	EntitlementStatus     string          `json:"entitlement_status"`
	BillingStatus         string          `json:"billing_status"`
	BillingState          string          `json:"billing_state"` // unknown, reserved, spent, released
	DownloadStatus        string          `json:"download_status"`
	AdmissionStatus       string          `json:"admission_status"`
	DeliveryVersion       int64           `json:"delivery_version"`
	AppliedVersion        int64           `json:"applied_version"`
	// DeliveryMismatchPolls counts consecutive polls where the supplier's
	// delivery document disagreed with its own status document. It is only
	// used to bound an unhealing mismatch; a matching poll resets it.
	DeliveryMismatchPolls int        `json:"delivery_mismatch_polls,omitempty"`
	Identity              string     `json:"identity,omitempty"`
	LeaseExpiresAt        *time.Time `json:"lease_expires_at"`
	AccountID             int64      `json:"account_id,omitempty"`
	ResultReady           bool       `json:"result_ready"`
	BudgetState           string     `json:"budget_state"` // reserved, spent, released
	DemandBlocking        bool       `json:"demand_blocking"`
	UnblockedAt           *time.Time `json:"unblocked_at"`
	SubmissionStartedAt   *time.Time `json:"submission_started_at"`
	Attempts              int        `json:"attempts"`
	ErrorCode             string     `json:"error_code"`
	NextPollAt            time.Time  `json:"next_poll_at"`
	PollStopped           bool       `json:"poll_stopped"`
	CreatedAt             time.Time  `json:"created_at"`
	UpdatedAt             time.Time  `json:"updated_at"`
	LeaseOwner            string     `json:"-"`
	LeaseFence            int64      `json:"-"`
	LeaseUntil            *time.Time `json:"-"`
}

type AccountProcurementBudget struct {
	WalletKey  string           `json:"wallet_key"`
	Limit      decimal.Decimal  `json:"limit"`
	Reserved   decimal.Decimal  `json:"reserved"`
	Spent      decimal.Decimal  `json:"spent"`
	Available  *decimal.Decimal `json:"available"`
	ObservedAt *time.Time       `json:"observed_at"`
}

type ProcurementOrderQuery struct {
	Limit     int
	Before    time.Time
	BeforeID  string
	RuleID    int64
	ChannelID int64
}

type ProcurementRuleState struct {
	InFlight  int
	LastOrder *AccountProcurementOrder
	// CapacityHighSince is when this rule first observed capacity pressure at
	// or above its threshold, cleared as soon as pressure drops below it.
	CapacityHighSince *time.Time
}

type ProcurementRoutingDecision struct {
	ID                     string `json:"id"`
	RuleID                 int64  `json:"rule_id"`
	RuleRevision           int64  `json:"rule_revision"`
	PrimaryChannelID       int64  `json:"primary_channel_id"`
	PrimaryChannelRevision int64  `json:"primary_channel_revision"`
	BackupChannelID        int64  `json:"backup_channel_id"`
	Plan                   string `json:"plan"`
	QuoteDigest            string `json:"quote_digest"`
	Reason                 string `json:"reason"`
}

// Reservation and claiming methods run short transactions. Implementations must
// fence writes, serialize on wallet before order, and never hold a lock across
// network calls. Counts and order creation for one rule are serialized together.
type AccountProcurementRepository interface {
	Config(context.Context) (*AccountProcurementConfig, error)
	SaveConfig(context.Context, AccountProcurementConfig) (*AccountProcurementConfig, error)
	Rules(context.Context) ([]AccountProcurementRule, error)
	SaveRule(context.Context, *AccountProcurementRule) error
	Orders(context.Context, ProcurementOrderQuery) ([]AccountProcurementOrder, error)
	Order(context.Context, string) (*AccountProcurementOrder, error)
	OrderByRequest(context.Context, string) (*AccountProcurementOrder, error)
	RuleState(context.Context, int64, time.Time) (*ProcurementRuleState, error)
	ObserveCapacity(context.Context, int64, *time.Time) error
	RecordRoutingDecision(context.Context, ProcurementRoutingDecision) error
	ReserveOrder(context.Context, *AccountProcurementOrder, *SupplierCatalog, int) error
	ClaimOrder(context.Context, string, time.Duration) (*AccountProcurementOrder, error)
	MarkAdmissionBound(context.Context, *AccountProcurementOrder) error
	BeginSupplierAttempt(context.Context, *AccountProcurementOrder) error
	SaveClaim(context.Context, *AccountProcurementOrder) error
	Unblock(context.Context, string) error
	Budgets(context.Context) ([]AccountProcurementBudget, error)
}
