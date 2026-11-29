package service

import (
	"context"
	"encoding/json"
	"sync"
	"testing"

	"github.com/Wei-Shaw/sub2api/internal/config"
	"github.com/Wei-Shaw/sub2api/internal/pkg/nativeipv6"
	"github.com/stretchr/testify/require"
)

type ipv6DefaultsSettings struct {
	SettingRepository
	config OpsAutomationConfig
}

func (r *ipv6DefaultsSettings) GetValue(context.Context, string) (string, error) {
	b, err := json.Marshal(r.config)
	return string(b), err
}

type ipv6DefaultsNetwork struct {
	mu        sync.Mutex
	addresses map[string]nativeipv6.AddressInfo
}

func (n *ipv6DefaultsNetwork) List(context.Context) (map[string]nativeipv6.AddressInfo, error) {
	n.mu.Lock()
	defer n.mu.Unlock()
	result := map[string]nativeipv6.AddressInfo{}
	for k, v := range n.addresses {
		result[k] = v
	}
	return result, nil
}
func (n *ipv6DefaultsNetwork) Add(_ context.Context, a string) error {
	n.mu.Lock()
	defer n.mu.Unlock()
	n.addresses[a] = nativeipv6.AddressInfo{Local: a, PrefixLen: 128}
	return nil
}

type ipv6DefaultsRepo struct {
	ProxyRepository
	NativeIPv6Storage
	proxies map[int64]*Proxy
}

func (r *ipv6DefaultsRepo) GetByID(_ context.Context, id int64) (*Proxy, error) {
	p := r.proxies[id]
	if p == nil {
		return nil, ErrProxyNotFound
	}
	return p, nil
}
func (r *ipv6DefaultsRepo) FindNativeIPv6Proxy(_ context.Context, host string) (*Proxy, error) {
	for _, p := range r.proxies {
		if p.Host == host {
			return p, nil
		}
	}
	return nil, ErrProxyNotFound
}
func (r *ipv6DefaultsRepo) Create(_ context.Context, p *Proxy) error {
	p.ID = int64(len(r.proxies) + 1)
	r.proxies[p.ID] = p
	return nil
}
func ipv6DefaultsFixture(t *testing.T) (ProxyRepository, *NativeIPv6Controller, *ipv6DefaultsSettings) {
	t.Helper()
	cfg := nativeipv6.Config{Prefix: "2001:db8:feed:777::/80", Interface: "test0", StateDir: t.TempDir()}
	require.NoError(t, nativeipv6.Initialize(cfg))
	network := &ipv6DefaultsNetwork{addresses: map[string]nativeipv6.AddressInfo{}}
	m, err := nativeipv6.Open(cfg, network)
	require.NoError(t, err)
	raw := &ipv6DefaultsRepo{proxies: map[int64]*Proxy{}}
	settings := &ipv6DefaultsSettings{config: DefaultOpsAutomationConfig()}
	repo := WrapNativeIPv6Repository(raw, raw, m, nil, settings)
	t.Cleanup(func() {
		repo.(interface{ StopNativeIPv6() }).StopNativeIPv6()
		for _, p := range raw.proxies {
			nativeipv6.SetReady(p.Host, false)
		}
	})
	return repo, nativeIPv6For(repo), settings
}
func TestNativeIPv6GlobalDefaultsAndTemplateOverrides(t *testing.T) {
	ctx := context.Background()
	repo, c, settings := ipv6DefaultsFixture(t)
	for _, platform := range []string{PlatformOpenAI, PlatformAnthropic, PlatformGemini, PlatformAntigravity, PlatformGrok} {
		id, err := prepareNativeIPv6Proxy(ctx, repo, platform, AccountTypeOAuth, nil, "")
		require.NoError(t, err)
		require.Nil(t, id)
	}
	p, err := c.manager.Policy(ctx)
	require.NoError(t, err)
	p.AutoAssign = true
	_, err = c.SavePolicy(ctx, p)
	require.NoError(t, err)
	seen := map[int64]bool{}
	for _, platform := range []string{PlatformOpenAI, PlatformAnthropic, PlatformGemini, PlatformAntigravity, PlatformGrok} {
		for _, kind := range []string{AccountTypeOAuth, AccountTypeAPIKey} {
			id, err := prepareNativeIPv6Proxy(ctx, repo, platform, kind, nil, "")
			require.NoError(t, err)
			require.NotNil(t, id)
			require.False(t, seen[*id])
			seen[*id] = true
			again, err := existingAccountIPv6Selection(ctx, repo, &Account{Platform: platform, Type: kind, ProxyID: id}, ptrIPv6(AutoIPv6ProxyID))
			require.NoError(t, err)
			require.Equal(t, *id, *again)
		}
	}
	settings.config.OAuth[1].Enabled = true
	settings.config.OAuth[1].GroupIDs = []int64{1}
	settings.config.OAuth[1].ProxyID = ptrIPv6(0)
	id, err := prepareNativeIPv6Proxy(ctx, repo, PlatformAnthropic, AccountTypeOAuth, nil, "")
	require.NoError(t, err)
	require.Nil(t, id)
	id, err = prepareNativeIPv6Proxy(ctx, repo, PlatformOpenAI, AccountTypeOAuth, ptrIPv6(0), "")
	require.NoError(t, err)
	require.Nil(t, id)
	p, err = c.manager.Policy(ctx)
	require.NoError(t, err)
	p.AutoAssign = false
	_, err = c.SavePolicy(ctx, p)
	require.NoError(t, err)
	id, err = prepareNativeIPv6Proxy(ctx, repo, PlatformGrok, AccountTypeOAuth, nil, "")
	require.NoError(t, err)
	require.Nil(t, id)
	id, err = prepareNativeIPv6Proxy(ctx, repo, PlatformGrok, AccountTypeOAuth, ptrIPv6(AutoIPv6ProxyID), "")
	require.NoError(t, err)
	require.NotNil(t, id)
}
func ptrIPv6(id int64) *int64 { return &id }

func TestNativeIPv6EveryOAuthSessionReservesAndReusesSource(t *testing.T) {
	ctx := context.Background()
	repo, c, _ := ipv6DefaultsFixture(t)
	p, err := c.manager.Policy(ctx)
	require.NoError(t, err)
	p.AutoAssign = true
	_, err = c.SavePolicy(ctx, p)
	require.NoError(t, err)
	claude := NewOAuthService(repo, nil)
	defer claude.Stop()
	openai := NewOpenAIOAuthService(repo, nil)
	defer openai.Stop()
	gemini := NewGeminiOAuthService(repo, nil, nil, nil, &config.Config{})
	defer gemini.Stop()
	ag := NewAntigravityOAuthService(repo)
	defer ag.Stop()
	grok := NewGrokOAuthService(repo, nil)
	defer grok.Stop()
	a, err := claude.GenerateAuthURL(ctx, nil)
	require.NoError(t, err)
	b, err := openai.GenerateAuthURL(ctx, nil, "", "")
	require.NoError(t, err)
	d, err := gemini.GenerateAuthURL(ctx, nil, "http://localhost/callback", "", "code_assist", "")
	require.NoError(t, err)
	e, err := ag.GenerateAuthURL(ctx, nil)
	require.NoError(t, err)
	f, err := grok.GenerateAuthURL(ctx, nil, "")
	require.NoError(t, err)
	seen := map[int64]bool{}
	for _, id := range []*int64{a.ProxyID, b.ProxyID, d.ProxyID, e.ProxyID, f.ProxyID} {
		require.NotNil(t, id)
		require.Positive(t, *id)
		require.False(t, seen[*id])
		seen[*id] = true
		p, err := repo.GetByID(ctx, *id)
		require.NoError(t, err)
		effective, url, err := sessionOAuthEgress(ctx, repo, id, p.URL(), ptrIPv6(-1))
		require.NoError(t, err)
		require.Equal(t, *id, *effective)
		require.Equal(t, p.URL(), url)
		_, _, err = sessionOAuthEgress(ctx, repo, id, p.URL(), ptrIPv6(0))
		require.Error(t, err)
	}
}

func TestOAuthDefaultsWSValidation(t *testing.T) {
	c := DefaultOpsAutomationConfig()
	c.OAuth[0].WSMode = "http_bridge"
	require.NoError(t, ValidateOpsAutomationConfig(c))
	c.OAuth[1].WSMode = "http_bridge"
	require.Error(t, ValidateOpsAutomationConfig(c))
	c.OAuth[1].WSMode = ""
	c.OAuth[0].WSMode = "smart_ws"
	require.Error(t, ValidateOpsAutomationConfig(c))
}
