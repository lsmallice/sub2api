package service

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"net/http"
	"net/url"
	"strings"

	"github.com/Wei-Shaw/sub2api/internal/config"
	infraerrors "github.com/Wei-Shaw/sub2api/internal/pkg/errors"
)

var (
	ErrProcurementNotFound = infraerrors.New(http.StatusNotFound, "PROCUREMENT_NOT_FOUND", "supplier or procurement record not found")
	ErrProcurementConflict = infraerrors.New(http.StatusConflict, "PROCUREMENT_CONFLICT", "record changed, quote changed, or demand is already reserved; refresh and review")
	ErrProcurementDisabled = infraerrors.New(http.StatusConflict, "PROCUREMENT_DISABLED", "purchasing is disabled; original orders continue reconciliation")
	ErrProcurementBudget   = infraerrors.New(http.StatusConflict, "PROCUREMENT_BUDGET", "insufficient shared wallet budget or available supplier balance")
	ErrProcurementLease    = infraerrors.New(http.StatusConflict, "PROCUREMENT_LEASE_LOST", "worker lease was lost")
)

func procurementInvalid(message string) error {
	return infraerrors.New(http.StatusBadRequest, "PROCUREMENT_INVALID", message)
}

// Explicit enabled:false in a valid, matching catalog quote is availability
// evidence. Missing quotes, price conflicts and transport errors are not.
type SupplierUnavailableError struct {
	ChannelID       int64
	ChannelRevision int64
	Plan            string
	QuoteDigest     string
}

func (e *SupplierUnavailableError) Error() string {
	return "supplier catalog explicitly disables selected plan"
}
func (e *SupplierUnavailableError) Unwrap() error {
	return infraerrors.New(http.StatusConflict, "SUPPLIER_UNAVAILABLE", "selected supplier explicitly reports this plan unavailable")
}

type AccountSupplierService struct {
	repo      AccountSupplierRepository
	encryptor SecretEncryptor
	cfg       *config.Config
}

func NewAccountSupplierService(repo AccountSupplierRepository, encryptor SecretEncryptor, cfg *config.Config) *AccountSupplierService {
	return &AccountSupplierService{repo: repo, encryptor: encryptor, cfg: cfg}
}

func (s *AccountSupplierService) List(ctx context.Context) ([]AccountSupplier, error) {
	return s.repo.List(ctx)
}
func (s *AccountSupplierService) Get(ctx context.Context, id int64) (*AccountSupplier, error) {
	return s.repo.Get(ctx, id)
}

func (s *AccountSupplierService) Save(ctx context.Context, id int64, in AccountSupplierInput) (*AccountSupplier, error) {
	if s.encryptor == nil {
		return nil, procurementInvalid("secret encryption unavailable")
	}
	channel := &AccountSupplier{}
	if id > 0 {
		var err error
		channel, err = s.repo.Get(ctx, id)
		if err != nil {
			return nil, err
		}
		if channel.Revision != in.Revision {
			return nil, ErrProcurementConflict
		}
	}
	protocol := AccountSupplierStandardProtocol()
	if in.Preset != "" && in.Preset != protocol.Preset {
		return nil, procurementInvalid("new supplier connections require supplier-v1; adapt vendor protocols outside this service")
	}
	if in.Protocol != nil {
		protocol = *in.Protocol
	}
	if protocol.Preset != "standard" {
		return nil, procurementInvalid("new supplier connections require supplier-v1")
	}
	if id > 0 && channel.Protocol.Version != AccountSupplierStandardVersion {
		// A legacy connection cannot place new orders, but the operator must
		// still be able to stop one whose key leaked or whose vendor went dark.
		// Only that single field may change; everything else stays frozen so the
		// original orders keep polling the target they were submitted against.
		if !legacySupplierDisableOnly(channel, in) {
			return nil, procurementInvalid("legacy supplier connections can only be disabled; create a new supplier-v1 connection for changes")
		}
		channel.Enabled, channel.HasKey, channel.HasProxy = false, channel.KeyCipher != "", channel.ProxyCipher != ""
		if err := s.repo.Save(ctx, channel); err != nil {
			return nil, err
		}
		return channel, nil
	}
	if err := validateSupplierProtocol(protocol); err != nil {
		return nil, err
	}
	base := strings.TrimSpace(in.BaseURL)
	if base == "" {
		return nil, procurementInvalid("supplier-v1 base URL required")
	}
	u, err := url.Parse(base)
	if err != nil || u.User != nil || u.RawQuery != "" || u.Fragment != "" || u.ForceQuery || strings.ContainsAny(u.Path, "%\\") {
		return nil, procurementInvalid("invalid supplier base URL")
	}
	base, err = ValidateOperatorOutboundURL(s.cfg, "supplier", base)
	if err != nil {
		return nil, procurementInvalid("supplier target rejected by URL policy")
	}
	name := strings.TrimSpace(in.Name)
	if name == "" || len(name) > 120 || !supplierAmountValid(in.BudgetLimit) || in.MaxConcurrency < 0 || in.MaxConcurrency > 4 {
		return nil, procurementInvalid("invalid name, budget or concurrency (1-4)")
	}
	if in.APIKey != "" {
		if !validSupplierToken(in.APIKey) {
			return nil, procurementInvalid("invalid supplier key")
		}
		channel.KeyCipher, err = s.encryptor.Encrypt(in.APIKey)
		if err != nil {
			return nil, procurementInvalid("secret encryption failed")
		}
	}
	if in.ClearProxy {
		channel.ProxyCipher = ""
	}
	if in.ProxyURL != "" {
		proxy, err := validateUpstreamProxyURL(ctx, in.ProxyURL, outboundPolicyAllowsPrivateTargets(s.cfg))
		if err != nil {
			return nil, procurementInvalid("supplier proxy rejected by URL policy")
		}
		channel.ProxyCipher, err = s.encryptor.Encrypt(proxy)
		if err != nil {
			return nil, procurementInvalid("secret encryption failed")
		}
	}
	if in.Enabled && channel.KeyCipher == "" {
		return nil, procurementInvalid("supplier key required")
	}
	channel.ID, channel.Name, channel.Enabled, channel.BaseURL = id, name, in.Enabled, strings.TrimRight(base, "/")
	channel.Protocol, channel.MaxConcurrency, channel.BudgetLimit = protocol, max(in.MaxConcurrency, 1), in.BudgetLimit
	// A supplier origin shares a conservative wallet ceiling across aliases and
	// rules, including aliases using different API keys. An alias cannot evade it.
	u, _ = url.Parse(base)
	origin := strings.ToLower(u.Scheme + "://" + u.Hostname() + ":" + effectiveUpstreamPort(u.Scheme, u.Port()))
	hash := sha256.Sum256([]byte(origin))
	channel.WalletKey = hex.EncodeToString(hash[:])
	channel.HasKey, channel.HasProxy = channel.KeyCipher != "", channel.ProxyCipher != ""
	if err := s.repo.Save(ctx, channel); err != nil {
		return nil, err
	}
	return channel, nil
}

// legacySupplierDisableOnly reports whether an update against a pre-v1
// connection asks for nothing but switching it off. Omitted values are read as
// "unchanged", so a disable request cannot smuggle in a new target,
// credential, proxy or budget for orders that were submitted elsewhere.
func legacySupplierDisableOnly(channel *AccountSupplier, in AccountSupplierInput) bool {
	if in.Enabled || in.APIKey != "" || in.ProxyURL != "" || in.ClearProxy || in.Protocol != nil || in.Preset != "" {
		return false
	}
	if base := strings.TrimRight(strings.TrimSpace(in.BaseURL), "/"); base != "" && base != channel.BaseURL {
		return false
	}
	if name := strings.TrimSpace(in.Name); name != "" && name != channel.Name {
		return false
	}
	if in.MaxConcurrency != 0 && in.MaxConcurrency != channel.MaxConcurrency {
		return false
	}
	return in.BudgetLimit.IsZero() || in.BudgetLimit.Equal(channel.BudgetLimit)
}

func validSupplierToken(token string) bool {
	if len(token) < 8 || len(token) > 4096 {
		return false
	}
	for _, c := range token {
		if c <= 32 || c >= 127 {
			return false
		}
	}
	return true
}

func (s *AccountSupplierService) driver(channel AccountSupplier) (AccountSupplierDriver, error) {
	if channel.Protocol.Version != AccountSupplierStandardVersion {
		return nil, procurementInvalid("legacy supplier connection only supports original orders; use a supplier-v1 endpoint for new purchases")
	}
	return s.connectionDriver(channel)
}

func (s *AccountSupplierService) connectionDriver(channel AccountSupplier) (AccountSupplierDriver, error) {
	if err := validateSupplierProtocol(channel.Protocol); err != nil {
		return nil, err
	}
	if s.encryptor == nil {
		return nil, procurementInvalid("secret encryption unavailable")
	}
	key, err := s.encryptor.Decrypt(channel.KeyCipher)
	if err != nil || !validSupplierToken(key) {
		return nil, procurementInvalid("supplier key unavailable")
	}
	proxy := ""
	if channel.ProxyCipher != "" {
		proxy, err = s.encryptor.Decrypt(channel.ProxyCipher)
		if err != nil {
			return nil, procurementInvalid("supplier proxy unavailable")
		}
	}
	return &accountSupplierHTTPDriver{channel: channel, token: key, proxy: proxy, cfg: s.cfg}, nil
}

func (s *AccountSupplierService) Catalog(ctx context.Context, id int64) (*SupplierCatalog, error) {
	channel, err := s.repo.Get(ctx, id)
	if err != nil {
		return nil, err
	}
	driver, err := s.driver(*channel)
	if err != nil {
		return nil, err
	}
	return driver.Catalog(ctx)
}

func (s *AccountSupplierService) Identity(ctx context.Context, id int64) (*SupplierIdentity, error) {
	channel, err := s.repo.Get(ctx, id)
	if err != nil {
		return nil, err
	}
	driver, err := s.driver(*channel)
	if err != nil {
		return nil, err
	}
	return driver.Identity(ctx)
}

func (s *AccountSupplierService) connectionSnapshot(channel AccountSupplier) (string, error) {
	raw, err := json.Marshal(supplierOrderConnection{Channel: channel, KeyCipher: channel.KeyCipher, ProxyCipher: channel.ProxyCipher})
	if err != nil {
		return "", err
	}
	return s.encryptor.Encrypt(string(raw))
}

func (s *AccountSupplierService) orderDriver(order *AccountProcurementOrder) (AccountSupplierDriver, error) {
	raw, err := s.encryptor.Decrypt(order.ChannelSnapshotCipher)
	if err != nil {
		return nil, procurementInvalid("order connection snapshot unavailable")
	}
	var snapshot supplierOrderConnection
	if json.Unmarshal([]byte(raw), &snapshot) != nil || snapshot.Channel.ID != order.ChannelID || snapshot.Channel.Protocol.Version != order.TemplateVersion {
		return nil, procurementInvalid("invalid order connection snapshot")
	}
	snapshot.Channel.KeyCipher, snapshot.Channel.ProxyCipher = snapshot.KeyCipher, snapshot.ProxyCipher
	return s.connectionDriver(snapshot.Channel)
}
