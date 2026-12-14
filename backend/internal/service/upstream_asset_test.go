package service

import (
	"context"
	"encoding/json"
	"testing"

	"github.com/stretchr/testify/require"
)

func TestUpstreamAssetScope(t *testing.T) {
	repo := newMemoryUpstreamChannelRepo()
	repo.channels[1] = &UpstreamChannel{ID: 1, Username: "first", SiteKind: "sub2api", SiteURL: "https://relay.example", Status: "active"}
	repo.channels[2] = &UpstreamChannel{ID: 2, Username: "second", SiteKind: "sub2api", SiteURL: "https://relay.example", Status: "active"}
	s := &UpstreamBillingProbeService{}
	s.SetRateChannels(NewUpstreamChannelService(repo, nil))
	const base = "https://relay.example/v1"
	probe := func(key, url, proxy string, channelID int64, tenant *int64) *UpstreamBalanceSnapshot {
		a := &Account{Type: AccountTypeAPIKey, Platform: PlatformOpenAI, SubsiteID: tenant,
			Credentials: map[string]any{"api_key": key, "base_url": url}, Extra: map[string]any{UpstreamWalletChannelKey: channelID}}
		target := upstreamBillingProbeTarget{apiKey: key, proxyURL: proxy}
		b := &UpstreamBalanceSnapshot{Status: "ok", Data: map[string]any{"wallet_route_identity": upstreamWalletRouteProof(a, target, url)}}
		snap := &UpstreamBillingProbeSnapshot{UpstreamKind: UpstreamKindSub2API, Balance: b}
		s.identifyUpstreamAsset(context.Background(), a, target, url, nil, snap)
		require.Empty(t, opsBalanceWalletIdentity(a), "reporting attribution cannot grant cross-key probe reuse")
		return b
	}
	first := probe("demo-1", base, "", 1, nil)
	second := probe("demo-2", base, "", 1, nil)
	require.NotEmpty(t, first.AssetWallet)
	require.Equal(t, first.AssetWallet, second.AssetWallet)
	require.NotEqual(t, first.AssetKey, second.AssetKey)
	require.Equal(t, first.AssetKey, probe("demo-1", "https://relay.example", "", 0, nil).AssetKey)
	require.NotEqual(t, first.AssetWallet, probe("demo-2", base, "", 2, nil).AssetWallet)
	require.NotEqual(t, first.AssetWallet, probe("demo-2", base, "http://proxy.example", 1, nil).AssetWallet)
	require.Empty(t, probe("demo-2", base, "", 0, nil).AssetWallet)
	require.Empty(t, probe("demo-2", "https://other.example", "", 1, nil).AssetWallet)
	require.Empty(t, probe("demo-2", "https://relay.example/tenant", "", 1, nil).AssetWallet)
	tenant := int64(4)
	require.Empty(t, probe("demo-2", base, "", 1, &tenant).AssetWallet)
	repo.channels[1].Status = "disabled"
	require.Empty(t, probe("demo-1", base, "", 1, nil).AssetWallet)
	encoded, err := json.Marshal(first)
	require.NoError(t, err)
	require.NotContains(t, string(encoded), "demo-1")
	require.NotContains(t, string(encoded), "first")
}

func TestUpstreamAssetMaskedTokenRequiresExplicitWallet(t *testing.T) {
	account := &Account{Extra: map[string]any{}}
	binding := NewAPIRateBinding{ChannelID: 2, TokenID: 3, Source: "channel"}
	quote := NewAPIRateSnapshot{Source: newAPIBoundRate}
	require.False(t, declaredNewAPIWallet(account, binding, quote))
	account.Extra[UpstreamWalletChannelKey] = 1
	require.False(t, declaredNewAPIWallet(account, binding, quote))
	account.Extra[UpstreamWalletChannelKey] = 2
	require.True(t, declaredNewAPIWallet(account, binding, quote))
	require.False(t, declaredNewAPIWallet(account, binding, NewAPIRateSnapshot{Error: "token_mismatch"}))
	require.False(t, declaredNewAPIWallet(account, binding, NewAPIRateSnapshot{Source: newAPIPublicRate}))
	for _, id := range []any{-2, 0, 1.1, "3", true, 1 << 54} {
		require.Error(t, normalizeUpstreamWalletChannel(map[string]any{UpstreamWalletChannelKey: id}))
	}
	require.NoError(t, normalizeUpstreamWalletChannel(account.Extra))
}
