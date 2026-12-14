//go:build unit

package service

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
)

func TestNewAPIRateProbeChannelLifecycle(t *testing.T) {
	var price, groupCalls, tokenCalls, walletCalls atomic.Int32
	price.Store(5)
	server := upstreamTestServer(t, func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet {
			t.Errorf("unexpected method %s", r.Method)
		}
		switch r.URL.Path {
		case "/v1/sub2api/billing", "/v1/usage":
			http.NotFound(w, r)
		case "/api/usage/token/":
			walletCalls.Add(1)
			_, _ = io.WriteString(w, `{"code":true,"data":{"object":"token_usage","name":"unrelated","total_available":1500000}}`)
		case "/api/status":
			_, _ = io.WriteString(w, `{"data":{"quota_per_unit":500000}}`)
		case "/api/user/self/groups":
			groupCalls.Add(1)
			if r.Header.Get("New-Api-User") != "42" || r.Header.Get("Authorization") != "Bearer fake-admin" {
				t.Error("wrong channel identity")
			}
			if price.Load() == 0 {
				http.Error(w, "temporary", 503)
				return
			}
			_, _ = fmt.Fprintf(w, `{"success":true,"data":{"pro":{"ratio":0.1},"6astra":{"ratio":%.2f}}}`, float64(price.Load())/100)
		case "/api/token/":
			tokenCalls.Add(1)
			_, _ = io.WriteString(w, `{"success":true,"data":{"total":2,"items":[{"id":7,"key":"demo-a","group":"6astra"},{"id":8,"key":"demo-b","group":"pro"}]}}`)
		default:
			t.Errorf("unexpected path %s", r.URL.Path)
			http.NotFound(w, r)
		}
	})
	channels := newMemoryUpstreamChannelRepo()
	uid := int64(42)
	channels.channels[1] = &UpstreamChannel{ID: 1, SiteURL: server.URL, SiteKind: "newapi", Status: "active", AuthUserID: &uid, AccessToken: "newapi-token:fake-admin"}
	rate := 0.04
	a := &Account{ID: 7, Platform: PlatformOpenAI, Type: AccountTypeAPIKey, Status: StatusActive, RateMultiplier: &rate, Credentials: map[string]any{"base_url": server.URL, "api_key": "sk-demo-a"}, Extra: map[string]any{UpstreamBillingProbeEnabledExtraKey: true, UpstreamBillingRateSyncEnabledExtraKey: true, NewAPIRateBindingKey: map[string]any{"source": "auto", "notify_increase": true, "notify_email": true}}}
	repo := &upstreamBillingProbeAccountRepo{accounts: map[int64]*Account{7: a}}
	svc := newUpstreamBillingProbeTestService(repo, upstreamBalanceNewAPIHTTP{server.Client()}, &upstreamBillingProbeSettingRepo{})
	svc.SetRateChannels(NewUpstreamChannelServiceWithClient(channels, nil, newLocalUpstreamChannelClient()))
	mail := &spyUpstreamBalanceEmailSender{}
	svc.emailSender = mail
	svc.SetUserRepository(&stubBalanceAlertUserRepo{users: map[int64]*User{1: {ID: 1, Status: StatusActive, Role: RoleAdmin, Email: "monitor@example.com"}}})
	now := time.Now().UTC().Truncate(time.Second)
	svc.now = func() time.Time { return now }
	probe := func() *UpstreamBillingProbeSnapshot {
		snap, err := svc.probeScheduledAccountWithIntervals(context.Background(), 7, 30, 30)
		require.NoError(t, err)
		require.NotNil(t, snap)
		return snap
	}
	first := probe()
	require.Equal(t, "newapi", first.UpstreamKind)
	require.NotNil(t, first.NewAPIRate)
	require.NotEmpty(t, first.Balance.AssetWallet)
	require.Equal(t, "6astra", first.NewAPIRate.Group)
	require.Equal(t, 0.05, a.BillingRateMultiplier())
	require.Equal(t, now.Add(5*time.Minute), first.NextProbeAt)
	require.Empty(t, mail.calls)
	encoded, err := json.Marshal(first)
	require.NoError(t, err)
	require.NotContains(t, string(encoded), "demo-a")
	require.NotContains(t, string(encoded), "fake-admin")
	secondAccount := &Account{ID: 8, Type: a.Type, Platform: a.Platform, Status: a.Status, Credentials: map[string]any{"api_key": "sk-demo-b", "base_url": server.URL}, Extra: map[string]any{UpstreamBillingProbeEnabledExtraKey: true, UpstreamBillingProbeExtraKey: &UpstreamBillingProbeSnapshot{Status: "ok", UpstreamKind: "newapi", Balance: first.Balance}}}
	repo.accounts[8] = secondAccount
	second, err := svc.probeAutomatedAccount(context.Background(), 8)
	require.NoError(t, err)
	require.Equal(t, 0.1, *second.NewAPIRate.Rate)
	require.Empty(t, second.Balance.AssetWallet, "a snapshot originally authenticated by another key is not a wallet proof")
	require.Nil(t, second.SyncedRateMultiplier)
	require.EqualValues(t, 1, groupCalls.Load())
	require.EqualValues(t, 1, tokenCalls.Load())
	price.Store(8)
	now = now.Add(5 * time.Minute)
	changed := probe()
	require.Equal(t, 0.08, *changed.SyncedRateMultiplier)
	require.Equal(t, 0.08, a.BillingRateMultiplier())
	require.EqualValues(t, 1, walletCalls.Load())
	require.Len(t, mail.calls, 1)
	require.Contains(t, mail.calls[0].body, "+60.00%")
	price.Store(0)
	now = now.Add(5 * time.Minute)
	failed := probe()
	require.Equal(t, "channel_unavailable", failed.NewAPIRate.Error)
	require.Equal(t, first.Balance.AssetWallet, failed.Balance.AssetWallet)
	require.Equal(t, 0.08, *failed.NewAPIRate.Rate)
	require.Equal(t, changed.ReceivedAt, failed.ReceivedAt)
	require.Nil(t, failed.Data)
	require.Nil(t, failed.SyncedRateMultiplier)
	price.Store(40)
	now = now.Add(5 * time.Minute)
	spike := probe()
	require.Empty(t, spike.RateSyncRejectedReason)
	require.Equal(t, 0.4, *spike.SyncedRateMultiplier)
	require.Equal(t, 0.4, a.BillingRateMultiplier())
	require.Len(t, mail.calls, 2)
	observed, source, ok := ResolveAccountUpstreamRateForGuard(a, now)
	require.True(t, ok)
	require.Equal(t, UpstreamRateGuardSourceProbe, source)
	require.Equal(t, 0.4, observed)
	a.Schedulable = true
	a.Extra[UpstreamRateGuardExtraKey] = map[string]any{"enabled": true, "auto_resume": true, "mode": "custom", "max_rate_multiplier": 0.15}
	guard := &stubRateGuardRepo{}
	evaluate := func() {
		evaluateAndApplyLoadedAccountUpstreamRateGuard(context.Background(), nil, guard, nil, a, now, false)
	}
	evaluate()
	require.Len(t, guard.pausedCalls, 1)
	a.Extra[UpstreamRateGuardPauseExtraKey] = guard.pausedCalls[0]
	a.Schedulable = false
	price.Store(0)
	now = now.Add(5 * time.Minute)
	probe()
	evaluate()
	require.Empty(t, guard.clearCalls, "an unavailable quote must not resume the account")
	price.Store(8)
	now = now.Add(5 * time.Minute)
	probe()
	require.Equal(t, 0.08, a.BillingRateMultiplier())
	evaluate()
	require.Len(t, guard.clearCalls, 1)
}

func TestNewAPIRateSharedWalletAttribution(t *testing.T) {
	server := upstreamTestServer(t, func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/api/user/self/groups":
			_, _ = io.WriteString(w, `{"success":true,"data":{"a":{"ratio":0.1},"b":{"ratio":0.2}}}`)
		case "/api/token/":
			_, _ = io.WriteString(w, `{"success":true,"data":{"total":3,"items":[{"id":1,"key":"demo-a","group":"a"},{"id":2,"key":"demo-b","group":"b"},{"id":3,"key":"demo-****","group":"b"}]}}`)
		default:
			t.Errorf("unexpected request %s", r.URL.Path)
			http.NotFound(w, r)
		}
	})
	channels := newMemoryUpstreamChannelRepo()
	uid := int64(21)
	channels.channels[7] = &UpstreamChannel{ID: 7, SiteURL: server.URL, SiteKind: "newapi", Status: "active", AuthUserID: &uid, AccessToken: "newapi-token:fake-admin"}
	s := &UpstreamBillingProbeService{}
	s.SetRateChannels(NewUpstreamChannelServiceWithClient(channels, nil, newLocalUpstreamChannelClient()))
	observe := func(key string, extra map[string]any) *UpstreamBillingProbeSnapshot {
		a := &Account{Type: AccountTypeAPIKey, Platform: PlatformOpenAI, Extra: extra, Credentials: map[string]any{"base_url": server.URL, "api_key": key}}
		target := upstreamBillingProbeTarget{apiKey: key}
		b := &UpstreamBalanceSnapshot{Status: "ok", Data: map[string]any{"wallet_route_identity": upstreamWalletRouteProof(a, target, server.URL)}}
		snap := &UpstreamBillingProbeSnapshot{UpstreamKind: UpstreamKindNewAPI, Balance: b}
		s.probeNewAPIRate(context.Background(), a, target, server.URL, time.Now(), nil, snap, true)
		s.identifyUpstreamAsset(context.Background(), a, target, server.URL, nil, snap)
		return snap
	}
	first := observe("sk-demo-a", nil)
	second := observe("sk-demo-b", nil)
	require.NotEmpty(t, first.Balance.AssetWallet)
	require.Equal(t, first.Balance.AssetWallet, second.Balance.AssetWallet)
	require.NotEqual(t, first.NewAPIRate.Group, second.NewAPIRate.Group)
	require.NotEqual(t, first.Balance.AssetKey, second.Balance.AssetKey)
	declared := map[string]any{NewAPIRateBindingKey: NewAPIRateBinding{Source: "channel", ChannelID: 7, TokenID: 3}}
	require.Empty(t, observe("sk-demo-c", declared).Balance.AssetWallet)
	declared[UpstreamWalletChannelKey] = 7
	masked := observe("sk-demo-c", declared)
	require.Equal(t, first.Balance.AssetWallet, masked.Balance.AssetWallet)
	require.Nil(t, masked.Data, "wallet attribution must not promote a reference quote")
	require.Equal(t, newAPIBoundRate, masked.NewAPIRate.Source)
}

func TestNewAPIRatePublicReferenceIsIsolated(t *testing.T) {
	var calls atomic.Int32
	server := upstreamTestServer(t, func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		if r.URL.Path != "/api/pricing" || r.Header.Get("Authorization") != "" || r.Header.Get("X-Probe-Private") != "" {
			t.Error("expected anonymous, site-root pricing request")
		}
		_, _ = io.WriteString(w, `{"success":true,"group_ratio":{"Public":0.079,"Other":0.4}}`)
	})
	base := 0.05
	a := &Account{ID: 1, Type: AccountTypeAPIKey, Platform: PlatformOpenAI, Status: StatusActive, RateMultiplier: &base, Credentials: map[string]any{"base_url": server.URL + "/v1", "api_key": "sk-fake", credKeyHeaderOverrideEnabled: true, credKeyHeaderOverrides: map[string]any{"X-Probe-Private": "private"}}, Extra: map[string]any{UpstreamBillingProbeEnabledExtraKey: true, UpstreamBillingRateSyncEnabledExtraKey: true, NewAPIRateBindingKey: map[string]any{"source": "public", "group": "Public"}}}
	now := time.Now().UTC()
	a.Extra[UpstreamBillingProbeExtraKey] = &UpstreamBillingProbeSnapshot{Status: "ok", UpstreamKind: "newapi", Balance: &UpstreamBalanceSnapshot{Status: "ok", NextProbeAt: probeTimePtr(now.Add(time.Hour))}}
	svc := newUpstreamBillingProbeTestService(&upstreamBillingProbeAccountRepo{accounts: map[int64]*Account{1: a}}, upstreamBalanceNewAPIHTTP{server.Client()}, &upstreamBillingProbeSettingRepo{})
	svc.SetRateChannels(NewUpstreamChannelServiceWithClient(newMemoryUpstreamChannelRepo(), nil, newLocalUpstreamChannelClient()))
	svc.now = func() time.Time { return now }
	snap, err := svc.probeAutomatedAccount(context.Background(), 1)
	require.NoError(t, err)
	require.Equal(t, newAPIPublicRate, snap.NewAPIRate.Source)
	require.Equal(t, 0.079, *snap.NewAPIRate.Rate)
	require.Nil(t, snap.Data)
	require.Nil(t, snap.SyncedRateMultiplier)
	require.EqualValues(t, 1, calls.Load())
	observed, source, ok := ResolveAccountUpstreamRateForGuard(a, now)
	require.True(t, ok)
	require.Equal(t, UpstreamRateGuardSourceAccountRate, source)
	require.Equal(t, 0.05, observed)
}

func TestNewAPIRateAmbiguousAndMaskedBindings(t *testing.T) {
	repo := newMemoryUpstreamChannelRepo()
	for _, id := range []int64{1, 2} {
		repo.channels[id] = &UpstreamChannel{ID: id, SiteKind: "newapi", Status: "active", SiteURL: "https://example.com"}
	}
	channels := NewUpstreamChannelService(repo, nil)
	_, problem := channels.rateChannel(context.Background(), "https://www.example.com/v1", 0)
	require.Equal(t, "channel_ambiguous", problem)
	_, problem = channels.rateChannel(context.Background(), "https://other.example.com", 1)
	require.Equal(t, "channel_required", problem)
	catalog := newAPIRateCatalog{rates: map[string]float64{"Pro": 0.1}, tokens: []newAPIRateToken{{id: 7, group: "Pro"}}}
	require.Equal(t, "token_required", catalog.quote(NewAPIRateBinding{}, "sk-fake").Error)
	binding := NewAPIRateBinding{ChannelID: 1, TokenID: 7, Source: "channel"}
	require.Equal(t, newAPIBoundRate, catalog.quote(binding, "sk-fake").Source)
	catalog.tokens[0].keyHash[0] = 1
	require.Equal(t, "token_mismatch", catalog.quote(binding, "sk-fake").Error)
	require.Equal(t, "group_rate_missing", catalog.quote(NewAPIRateBinding{Source: "public", Group: "pro"}, "").Error)
	for _, raw := range []any{map[string]any{"source": "channel", "channel_id": 1}, map[string]any{"source": "public", "group": "auto"}, map[string]any{"source": "public", "group": "Pro\n"}} {
		require.Error(t, normalizeNewAPIRateBinding(map[string]any{NewAPIRateBindingKey: raw}))
	}
}

func TestNewAPIRateMissingRatioAndMonitorScope(t *testing.T) {
	for _, data := range []string{`{"vip":"plan"}`, `{"vip":{"desc":"plan"}}`, `[{"name":"vip","ratio":null}]`} {
		server := upstreamTestServer(t, func(w http.ResponseWriter, r *http.Request) {
			_, _ = fmt.Fprintf(w, `{"success":true,"data":%s}`, data)
		})
		groups, err := newLocalUpstreamChannelClient().NewAPIAPIKeyGroups(context.Background(), server.URL, "", nil)
		require.NoError(t, err)
		require.Len(t, groups, 1)
		require.True(t, groups[0].RatioMissing)
	}
	old := 0.08
	state := map[int64]UpstreamMonitorState{1: {LastRate: &old, LastRateScope: "A"}}
	input := []UpstreamProbeSnapshot{{AccountID: 1, RateSource: newAPIPublicRate, RateScope: "B", RateText: "0.081", NotifyIncrease: true}}
	writes := buildUpstreamSampleWrites(input, state, time.Now())
	require.Len(t, writes, 1)
	require.False(t, writes[0].RateChanged)
	input[0].RateScope = "A"
	alerts := buildUpstreamAlerts(buildUpstreamSampleWrites(input, state, time.Now()), nil)
	require.Len(t, alerts, 1)
	require.True(t, alerts[0].pushOnProbe)
	require.Contains(t, alerts[0].Message, "参考倍率")
}
