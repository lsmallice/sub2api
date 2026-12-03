package service

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"sync"
	"time"

	infraerrors "github.com/Wei-Shaw/sub2api/internal/pkg/errors"
	"github.com/Wei-Shaw/sub2api/internal/pkg/nativeipv6"
	"github.com/Wei-Shaw/sub2api/internal/pkg/pagination"
	"github.com/google/uuid"
)

type NativeIPv6Storage interface {
	FindNativeIPv6Proxy(context.Context, string) (*Proxy, error)
	SelectAccountProxy(context.Context, string) (int64, error)
	ListOptions(context.Context, pagination.PaginationParams, string) ([]Proxy, *pagination.PaginationResult, error)
	SampleOptions(context.Context, string) ([]Proxy, int64, error)
}

type NativeIPv6Controller struct {
	settings   SettingRepository
	manager    *nativeipv6.Manager
	startupErr error
	repo       ProxyRepository
	storage    NativeIPv6Storage
	cancel     context.CancelFunc
	wg         sync.WaitGroup
}

type nativeIPv6Repository struct {
	ProxyRepository
	controller *NativeIPv6Controller
}

func WrapNativeIPv6Repository(base ProxyRepository, storage NativeIPv6Storage, manager *nativeipv6.Manager, startupErr error, settings ...SettingRepository) ProxyRepository {
	c := &NativeIPv6Controller{manager: manager, startupErr: startupErr, repo: base, storage: storage}
	if len(settings) > 0 {
		c.settings = settings[0]
	}
	if manager != nil {
		ctx, cancel := context.WithCancel(context.Background())
		c.cancel = cancel
		c.wg.Add(1)
		go func() { defer c.wg.Done(); manager.Run(ctx) }()
	}
	return &nativeIPv6Repository{ProxyRepository: base, controller: c}
}

func (r *nativeIPv6Repository) NativeIPv6() *NativeIPv6Controller { return r.controller }
func (r *nativeIPv6Repository) StopNativeIPv6() {
	if r.controller.cancel != nil {
		r.controller.cancel()
		r.controller.wg.Wait()
	}
}
func (r *nativeIPv6Repository) SelectAccountProxy(ctx context.Context, mode string) (int64, error) {
	return r.controller.storage.SelectAccountProxy(ctx, mode)
}
func (r *nativeIPv6Repository) ListOptions(ctx context.Context, p pagination.PaginationParams, search string) ([]Proxy, *pagination.PaginationResult, error) {
	return r.controller.storage.ListOptions(ctx, p, search)
}
func (r *nativeIPv6Repository) SampleOptions(ctx context.Context, search string) ([]Proxy, int64, error) {
	return r.controller.storage.SampleOptions(ctx, search)
}

func (r *nativeIPv6Repository) Create(ctx context.Context, p *Proxy) error {
	if p.Protocol == nativeipv6.Scheme {
		return infraerrors.BadRequest("IPV6_ALLOCATOR_REQUIRED", "Ipv6 addresses must be allocated by this server")
	}
	return r.ProxyRepository.Create(ctx, p)
}

func (r *nativeIPv6Repository) Update(ctx context.Context, p *Proxy) error {
	old, err := r.ProxyRepository.GetByID(ctx, p.ID)
	if err != nil {
		return err
	}
	if old.Protocol == nativeipv6.Scheme || p.Protocol == nativeipv6.Scheme {
		if old.Protocol != p.Protocol || old.Host != p.Host || p.Port != 0 || p.Username != "" || p.Password != "" || p.ExpiresAt != nil || p.BackupProxyID != nil || p.FallbackMode != FallbackModeNone {
			return infraerrors.BadRequest("IPV6_IMMUTABLE", "Ipv6 source addresses cannot be edited or configured with automatic fallback")
		}
	}
	return r.ProxyRepository.Update(ctx, p)
}

func nativeIPv6For(repo ProxyRepository) *NativeIPv6Controller {
	if r, ok := repo.(interface{ NativeIPv6() *NativeIPv6Controller }); ok {
		return r.NativeIPv6()
	}
	return nil
}

func (s *adminServiceImpl) NativeIPv6() *NativeIPv6Controller { return nativeIPv6For(s.proxyRepo) }

func (c *NativeIPv6Controller) Status(ctx context.Context) (nativeipv6.Status, error) {
	if c == nil || c.manager == nil {
		status := nativeipv6.Status{Policy: nativeipv6.Policy{OpenAITemplate: "inherit"}}
		if c != nil && c.startupErr != nil {
			status.Configured = true
			status.Error = c.startupErr.Error()
		}
		return status, nil
	}
	status := c.manager.Status()
	policy, err := c.manager.Policy(ctx)
	status.Policy = policy
	return status, err
}

func (c *NativeIPv6Controller) SavePolicy(ctx context.Context, policy nativeipv6.Policy) (nativeipv6.Policy, error) {
	if c == nil || c.manager == nil {
		return policy, infraerrors.BadRequest("IPV6_UNAVAILABLE", "Ipv6 is not configured on this server")
	}
	result, err := c.manager.SavePolicy(ctx, policy)
	if errors.Is(err, nativeipv6.ErrPolicyConflict) {
		return result, infraerrors.Conflict("IPV6_SETTINGS_CONFLICT", err.Error())
	}
	if err != nil {
		return result, infraerrors.BadRequest("IPV6_SETTINGS_INVALID", err.Error())
	}
	return result, nil
}

func (c *NativeIPv6Controller) Allocate(ctx context.Context, operation string) (*Proxy, error) {
	if c == nil || c.manager == nil {
		return nil, infraerrors.BadRequest("IPV6_UNAVAILABLE", "Ipv6 is not configured on this server")
	}
	ctx, cancel := context.WithTimeout(ctx, 15*time.Second)
	defer cancel()
	lease, err := c.manager.Allocate(ctx, operation)
	if err != nil {
		return nil, infraerrors.BadRequest("IPV6_ALLOCATION_FAILED", err.Error())
	}
	p, err := c.storage.FindNativeIPv6Proxy(ctx, lease.Address)
	if err == nil {
		return p, nil
	}
	if !errors.Is(err, ErrProxyNotFound) {
		return nil, err
	}
	p = &Proxy{Name: "Ipv6 " + lease.Address, Protocol: nativeipv6.Scheme, Host: lease.Address, Status: StatusActive, FallbackMode: FallbackModeNone, ExpiryWarnDays: 7}
	if err = c.repo.Create(ctx, p); err != nil {
		// A second instance may have completed the same idempotent allocation.
		if existing, e := c.storage.FindNativeIPv6Proxy(ctx, lease.Address); e == nil {
			return existing, nil
		}
		return nil, err
	}
	return p, nil
}

func (c *NativeIPv6Controller) Automatic(ctx context.Context) (bool, error) {
	if c != nil && c.startupErr != nil {
		return false, c.startupErr
	}
	if c == nil || c.manager == nil {
		return false, nil
	}
	p, err := c.manager.Policy(ctx)
	if err != nil {
		return false, err
	}
	return p.AutoAssign, nil
}

// Negative selections are resolved before persistence; zero explicitly selects direct.
const AutoIPv6ProxyID int64 = -1

func defaultAccountProxy(ctx context.Context, c *NativeIPv6Controller, platform, accountType string) (*int64, error) {
	if c != nil && c.settings != nil && accountType == AccountTypeOAuth {
		config, err := loadOpsAutomation(ctx, c.settings)
		if err != nil {
			return nil, err
		}
		for _, template := range config.OAuth {
			if template.Enabled && template.Platform == platform && template.ProxyID != nil {
				return template.ProxyID, nil
			}
		}
	}
	auto, err := c.Automatic(ctx)
	if err != nil {
		return nil, err
	}
	if auto {
		id := AutoIPv6ProxyID
		return &id, nil
	}
	return nil, nil
}

func prepareNativeIPv6Proxy(ctx context.Context, repo ProxyRepository, platform, accountType string, id *int64, mode string) (*int64, error) {
	selected, _, err := prepareNativeIPv6ProxySelection(ctx, repo, platform, accountType, id, mode)
	return selected, err
}

// prepareNativeIPv6ProxySelection also reports whether the returned row was
// allocated by this call. A pre-existing selection - an operator-chosen proxy,
// a configured default template, or a proxied default that already exists - must
// never be released when the operation that requested it fails. Only a fresh
// allocation belongs to the caller.
func prepareNativeIPv6ProxySelection(ctx context.Context, repo ProxyRepository, platform, accountType string, id *int64, mode string) (*int64, bool, error) {
	c := nativeIPv6For(repo)
	if id == nil && mode != "direct" && mode != "ipv6" {
		var err error
		id, err = defaultAccountProxy(ctx, c, platform, accountType)
		if err != nil {
			return nil, false, fmt.Errorf("read proxy defaults: %w", err)
		}
	}
	if id != nil && *id > 0 {
		if repo == nil {
			return nil, false, errors.New("bound proxy repository is unavailable")
		}
		p, err := repo.GetByID(ctx, *id)
		if err != nil {
			return nil, false, err
		}
		if p == nil {
			return nil, false, ErrProxyNotFound
		}
		if p.Protocol == nativeipv6.Scheme {
			if !p.IsActive() || c == nil || c.manager == nil {
				return nil, false, infraerrors.BadRequest("IPV6_UNAVAILABLE", "Ipv6 source is unavailable")
			}
			if err = c.manager.Ensure(ctx, p.Host); err != nil {
				return nil, false, err
			}
		}
		return id, false, nil
	}
	if mode == "direct" || id != nil && *id == 0 {
		return nil, false, nil
	}
	if id != nil && *id < AutoIPv6ProxyID {
		return nil, false, infraerrors.BadRequest("INVALID_PROXY", "Invalid proxy selection")
	}
	if mode != "ipv6" && (id == nil || *id != AutoIPv6ProxyID) {
		return id, false, nil
	}
	p, err := c.Allocate(ctx, "account:"+uuid.NewString())
	if err != nil {
		return nil, false, err
	}
	return &p.ID, true, nil
}

// releaseNativeIPv6Proxy returns an automatic allocation that never became an
// account. The proxy row is deleted first: if that fails the lease is kept, so
// the pool can never hand the same address to a live row. An allocation that
// already has accounts bound is left alone.
func releaseNativeIPv6Proxy(ctx context.Context, repo ProxyRepository, id int64) error {
	c := nativeIPv6For(repo)
	if c == nil || c.manager == nil || repo == nil || id <= 0 {
		return nil
	}
	p, err := repo.GetByID(ctx, id)
	if err != nil || p == nil {
		return err
	}
	if p.Protocol != nativeipv6.Scheme {
		return nil
	}
	count, err := repo.CountAccountsByProxyID(ctx, id)
	if err != nil {
		return err
	}
	if count > 0 {
		return nil
	}
	if err := repo.Delete(ctx, id); err != nil {
		return err
	}
	return c.manager.Release(ctx, p.Host)
}

// Reserve once before authorization/import and return the selection to account creation.
func prepareOAuthEgress(ctx context.Context, repo ProxyRepository, platform string, id *int64) (*int64, string, error) {
	id, err := prepareNativeIPv6Proxy(ctx, repo, platform, AccountTypeOAuth, id, "")
	if err != nil {
		return nil, "", err
	}
	if id == nil {
		direct := int64(0)
		return &direct, "", nil
	}
	url, err := loadBoundAccountProxyURL(ctx, repo, &Account{ProxyID: id})
	return id, url, err
}

func sessionOAuthEgress(ctx context.Context, repo ProxyRepository, savedID *int64, savedURL string, requested *int64) (*int64, string, error) {
	if strings.HasPrefix(savedURL, "ipv6:") {
		if requested != nil && *requested != AutoIPv6ProxyID && (savedID == nil || *requested != *savedID) {
			return nil, "", infraerrors.BadRequest("IPV6_SESSION_PROXY_CHANGED", "Keep the Ipv6 source used to start this authorization")
		}
		if savedID == nil {
			return nil, "", errors.New("authorization source is missing")
		}
		url, err := loadBoundAccountProxyURL(ctx, repo, &Account{ProxyID: savedID})
		return savedID, url, err
	}
	if requested == nil {
		return savedID, savedURL, nil
	}
	if *requested == AutoIPv6ProxyID {
		return nil, "", errors.New("restart authorization to allocate an Ipv6 source")
	}
	url, err := loadBoundAccountProxyURL(ctx, repo, &Account{ProxyID: requested})
	return requested, url, err
}

func existingAccountIPv6Selection(ctx context.Context, repo ProxyRepository, account *Account, id *int64) (*int64, error) {
	if id != nil && *id == AutoIPv6ProxyID && account.ProxyID != nil && repo != nil {
		p, err := repo.GetByID(ctx, *account.ProxyID)
		if err != nil {
			return nil, err
		}
		if p != nil && p.Protocol == nativeipv6.Scheme {
			id = account.ProxyID
		}
	}
	return prepareNativeIPv6Proxy(ctx, repo, account.Platform, account.Type, id, "")
}

// A bound-but-missing proxy must not become an empty (direct) URL. The invalid
// selector deliberately fails the shared transport's validation before dialing.
func boundAccountProxyURL(a *Account) string {
	if HasAccountOperationsPendingEgress(a) {
		return "unavailable://delivery-egress"
	}
	if a == nil || a.ProxyID == nil || *a.ProxyID <= 0 {
		return ""
	}
	if a.Proxy == nil || a.Proxy.ID > 0 && a.Proxy.ID != *a.ProxyID || a.Proxy.Status != "" && !a.Proxy.IsActive() {
		return "unavailable://bound-proxy"
	}
	if a.Proxy.Protocol == nativeipv6.Scheme && !nativeipv6.IsReady(a.Proxy.Host) {
		return "unavailable://ipv6-source"
	}
	return a.Proxy.URL()
}

func loadBoundAccountProxyURL(ctx context.Context, repo ProxyRepository, a *Account) (string, error) {
	if HasAccountOperationsPendingEgress(a) {
		return "", errors.New("account delivery egress is pending")
	}
	if a.ProxyID == nil || *a.ProxyID <= 0 {
		return "", nil
	}
	if repo == nil {
		return "", errors.New("bound proxy repository is unavailable")
	}
	p, err := repo.GetByID(ctx, *a.ProxyID)
	if err != nil {
		return "", err
	}
	if p == nil || p.Status != "" && !p.IsActive() {
		return "", errors.New("bound proxy is unavailable")
	}
	if p.Protocol == nativeipv6.Scheme && !nativeipv6.IsReady(p.Host) {
		return "", errors.New("Ipv6 source is not ready")
	}
	return p.URL(), nil
}
