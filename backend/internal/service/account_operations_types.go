package service

import (
	"context"
	"errors"
	"time"
)

var (
	ErrAccountOperationsConflict = errors.New("account operations revision or ownership changed")
	ErrAccountOperationsInvalid  = errors.New("invalid account operations configuration or evidence")
	ErrAdmissionReview           = errors.New("delivery requires manual admission review")
)

const (
	AccountOperationsPauseKey     = "account_operations_pause"
	AccountOperationsFallbackKey  = "account_operations_fallback"
	AccountOperationsAdmissionKey = "account_operations_admission"
)

type AccountHealthRule struct {
	ID              string   `json:"id"`
	Mode            string   `json:"mode"` // consecutive or window
	Threshold       int      `json:"threshold"`
	WindowSeconds   int      `json:"window_seconds"`
	CooldownSeconds int      `json:"cooldown_seconds"`
	GroupIDs        []int64  `json:"group_ids"`
	ErrorClasses    []string `json:"error_classes"`
	ErrorCodes      []string `json:"error_codes,omitempty"`
	HTTPStatuses    []int    `json:"http_statuses,omitempty"`
}

type AccountRequestFallbackTarget struct {
	GroupID   int64    `json:"group_id"`
	AccountID int64    `json:"account_id"`
	Models    []string `json:"models"`
	Protocols []string `json:"protocols"` // responses, chat_completions, messages
}

type AccountRequestFallbackConfig struct {
	Enabled bool                           `json:"enabled"`
	Targets []AccountRequestFallbackTarget `json:"targets"`
}

type AccountOperationsConfig struct {
	Revision           int64                        `json:"revision"`
	EvidenceEpoch      int64                        `json:"-"` // internal observation loss fence
	HealthEnabled      bool                         `json:"health_enabled"`
	ObservationEnabled bool                         `json:"observation_enabled"`
	FreshnessSeconds   int                          `json:"freshness_seconds"`
	Rules              []AccountHealthRule          `json:"rules"`
	RequestFallback    AccountRequestFallbackConfig `json:"request_fallback"`
}

// AttemptID is generated at the gateway boundary, never from a client header.
// HTTP/SSE/WS observations of the same attempt must use the same ID. A success
// must represent full protocol completion, not headers or the first token.
type AccountOperationsOutcome struct {
	AttemptID     string
	AccountID     int64
	GroupID       int64
	StartedAt     time.Time
	CompletedAt   time.Time
	Terminal      bool
	Success       bool
	ErrorClass    string
	ErrorCode     string // bounded identifier, used only for matching; never persisted
	StatusCode    int
	Protocol      string
	Model         string
	VerifiedProbe bool
	// Gateway and probe callers capture the cached loss epoch before execution.
	// Nil is reserved for trusted synchronous repository writes with no queue.
	EvidenceEpoch *int64
}

type AccountHealthSnapshot struct {
	AccountID     int64      `json:"account_id"`
	Platform      string     `json:"platform"`
	GroupIDs      []int64    `json:"group_ids"`
	Health        string     `json:"health"` // healthy, unhealthy, paused, unknown
	Concurrency   int        `json:"concurrency"`
	// QuotaHeadroomPercent is the remaining Codex quota percentage when the
	// snapshot is fresh. Nil means unknown: callers must not treat it as zero.
	QuotaHeadroomPercent *int       `json:"quota_headroom_percent,omitempty"`
	LeaseUntil    *time.Time `json:"lease_until"`
	LeaseKnown    bool       `json:"lease_known"`
	LastSuccessAt *time.Time `json:"last_success_at"`
	LastFailureAt *time.Time `json:"last_failure_at"`
	PauseUntil    *time.Time `json:"pause_until"`
	PauseOwner    string     `json:"pause_owner"`
	PauseToken    string     `json:"pause_token,omitempty"`
}

type AccountFallbackDemand struct {
	GroupID   int64     `json:"group_id"`
	AccountID int64     `json:"account_id"`
	State     string    `json:"state"` // active, unavailable, unknown, idle
	Reason    string    `json:"reason"`
	UpdatedAt time.Time `json:"updated_at"`
}

type AccountOperationsSnapshot struct {
	Revision   int64                   `json:"revision"`
	Known      bool                    `json:"known"`
	Degraded   bool                    `json:"degraded"`
	ObservedAt time.Time               `json:"observed_at"`
	FreshUntil time.Time               `json:"fresh_until"`
	Accounts   []AccountHealthSnapshot `json:"accounts"` // OAuth only; never includes API fallback
	Fallback   []AccountFallbackDemand `json:"fallback"`
}

type AccountOperationsEvent struct {
	ID        int64     `json:"id"`
	AccountID *int64    `json:"account_id,omitempty"`
	GroupID   *int64    `json:"group_id,omitempty"`
	Kind      string    `json:"kind"`
	Reason    string    `json:"reason"` // bounded codes, never upstream payload or credentials
	CreatedAt time.Time `json:"created_at"`
}

type AccountOperationsRecovery struct {
	PauseToken string `json:"pause_token"`
	Confirm    bool   `json:"confirm"`
}

// Explicit pointer fields override enabled global defaults. Zero proxy means
// direct connection. Preparation freezes IPv6 pool intention; allocation only
// happens for a durable delivery, never from supplier-controlled settings.
type AdmissionOverrides struct {
	Platform    string   `json:"platform"`
	GroupIDs    *[]int64 `json:"group_ids,omitempty"`
	Concurrency *int     `json:"concurrency,omitempty"`
	Priority    *int     `json:"priority,omitempty"`
	LoadFactor  *int     `json:"load_factor,omitempty"`
	ProxyID     *int64   `json:"proxy_id,omitempty"`
	WSMode      *string  `json:"ws_mode,omitempty"`
}

type AdmissionSnapshot struct {
	ID                  string    `json:"id"`
	Version             int       `json:"version"`
	CreatedAt           time.Time `json:"created_at"`
	DefaultsRevision    string    `json:"defaults_revision"`
	Platform            string    `json:"platform"`
	GroupIDs            []int64   `json:"group_ids"`
	Concurrency         int       `json:"concurrency"`
	Priority            int       `json:"priority"`
	LoadFactor          int       `json:"load_factor"`
	ProxyID             *int64    `json:"proxy_id"`
	ProxyMode           string    `json:"proxy_mode"` // direct, fixed, auto_ipv6
	IPv6Prefix          string    `json:"ipv6_prefix,omitempty"`
	IPv6Interface       string    `json:"ipv6_interface,omitempty"`
	WSMode              string    `json:"ws_mode"`
	RequireVerification bool      `json:"require_verification"`
	AdmissionModel      string    `json:"admission_model,omitempty"`
}

// A trusted supplier adapter verifies order association and identity before
// calling this internal interface. There is intentionally no public HTTP import
// endpoint accepting supplier-controlled settings or a claimed snapshot body.
type DeliveryAdmission struct {
	SnapshotID       string
	OrderID          string
	SupplierID       string
	SupplierOrderID  string
	Identity         string
	Version          int64
	Credentials      map[string]any
	LeaseUntil       *time.Time
	IdentityVerified bool
	OrderVerified    bool
}

type DeliveryAdmissionResult struct {
	AccountID int64  `json:"account_id"`
	State     string `json:"state"` // admitted, pending_admission, updated, duplicate, review
	Reason    string `json:"reason,omitempty"`
}

type AccountDeliveryEgress struct {
	AccountID    int64
	Snapshot     AdmissionSnapshot
	Token        string
	OperationKey string
	Pending      bool
}

type AccountOperationsRepository interface {
	GetConfig(context.Context) (AccountOperationsConfig, error)
	SaveConfig(context.Context, AccountOperationsConfig) (AccountOperationsConfig, error)
	RecordOutcome(context.Context, AccountOperationsOutcome) error
	MarkDegraded(context.Context) error
	Reconcile(context.Context) error
	Snapshot(context.Context, []int64) (AccountOperationsSnapshot, error)
	Events(context.Context, int64, int) ([]AccountOperationsEvent, error)
	Recover(context.Context, int64, AccountOperationsRecovery) error
	BindAdmission(context.Context, string, AdmissionSnapshot) error
	AdmitDelivery(context.Context, DeliveryAdmission) (DeliveryAdmissionResult, error)
	DeliveryEgress(context.Context, DeliveryAdmission) (AccountDeliveryEgress, error)
	CompleteDeliveryEgress(context.Context, AccountDeliveryEgress, *int64) (DeliveryAdmissionResult, error)
}
