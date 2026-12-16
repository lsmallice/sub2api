package service

import (
	"context"
	"errors"
	"fmt"
	"testing"

	"github.com/stretchr/testify/require"
)

type automationGroupFixture struct {
	GroupRepository
	groups map[int64]*Group
	err    error
}

func (r automationGroupFixture) GetByIDLite(_ context.Context, id int64) (*Group, error) {
	if g, ok := r.groups[id]; ok {
		return g, nil
	}
	if r.err != nil {
		return nil, r.err
	}
	return nil, fmt.Errorf("deleted group: %w", ErrGroupNotFound)
}

func (r automationGroupFixture) ListActiveByPlatform(_ context.Context, platform string) ([]Group, error) {
	return []Group{{ID: 9, Name: platform + "-default", Platform: platform, Status: StatusActive}}, nil
}

type automationAccountFixture struct {
	AccountRepository
	bound []int64
}

func (r *automationAccountFixture) Create(_ context.Context, account *Account) error {
	account.ID = 17
	return nil
}

func (r *automationAccountFixture) BindGroups(_ context.Context, _ int64, ids []int64) error {
	r.bound = append(r.bound, ids...)
	return nil
}

type automationSaveFixture struct {
	OpsAutomationRepository
	saved    *OpsAutomationConfig
	expected string
}

func (r *automationSaveFixture) SaveConfig(_ context.Context, c OpsAutomationConfig, expected string) error {
	r.saved, r.expected = &c, expected
	return nil
}

func TestOpsAutomationGroupResolution(t *testing.T) {
	tenant := int64(7)
	groups := automationGroupFixture{groups: map[int64]*Group{
		1: {ID: 1, Platform: PlatformOpenAI, Status: StatusActive},
		2: {ID: 2, Platform: PlatformOpenAI, Status: StatusGroupInactive},
		3: {ID: 3, Platform: PlatformOpenAI, Status: StatusActive},
		4: {ID: 4, Platform: PlatformGemini, Status: StatusActive},
		5: {ID: 5, Platform: PlatformOpenAI, Status: StatusActive, SubsiteID: &tenant},
	}}
	config := DefaultOpsAutomationConfig()
	config.Revision = "original"
	template := &config.OAuth[0]
	template.Enabled, template.GroupIDs = true, []int64{3, 2, 4, 5, 6, 1}
	template.Concurrency, template.WSMode = 150, "ctx_pool"
	config.OAuthFallback.Enabled, config.OAuthFallback.GroupIDs = true, []int64{2, 1, 4}
	config.Ramp.GroupIDs, config.Ranking.GroupIDs = []int64{2}, []int64{6}
	settings := &ipv6DefaultsSettings{config: config}
	admin := &adminServiceImpl{settingService: &SettingService{settingRepo: settings}, groupRepo: groups}
	input := &CreateAccountInput{Type: AccountTypeOAuth, Platform: PlatformOpenAI, GroupIDs: []int64{7}}
	require.NoError(t, admin.ApplyOAuthDefaults(t.Context(), input))
	require.Equal(t, []int64{3, 1}, input.GroupIDs)
	require.Equal(t, 150, input.Concurrency)
	require.Equal(t, "ctx_pool", input.Extra["openai_oauth_responses_websockets_v2_mode"])
	store := &automationSaveFixture{}
	svc := NewOpsAutomationService(settings, groups, store, nil)
	loaded, err := svc.GetConfig(t.Context())
	require.NoError(t, err)
	require.Equal(t, template.GroupIDs, loaded.OAuth[0].GroupIDs)
	require.Nil(t, store.saved)
	result, err := svc.SaveConfig(t.Context(), loaded)
	require.NoError(t, err)
	require.Equal(t, "original", store.expected)
	require.Equal(t, result, *store.saved)
	require.Equal(t, []int64{3, 1}, result.OAuth[0].GroupIDs)
	require.Equal(t, []int64{1, 4}, result.OAuthFallback.GroupIDs)
	require.True(t, result.OAuthFallback.Enabled)
	require.Empty(t, result.Ramp.GroupIDs)
	require.Empty(t, result.Ranking.GroupIDs)
	require.Equal(t, []int64{3, 2, 4, 5, 6, 1}, loaded.OAuth[0].GroupIDs)
}

func TestOpsAutomationEmptyOAuthTemplateSkipsPlatformDefault(t *testing.T) {
	config := DefaultOpsAutomationConfig()
	config.OAuth[0].Enabled = true
	config.OAuth[0].GroupIDs = []int64{2, 6}
	config.Ramp.Enabled, config.Ramp.GroupIDs = true, []int64{2}
	config.Ranking.Enabled, config.Ranking.GroupIDs = true, []int64{6}
	config.OAuthFallback.Enabled, config.OAuthFallback.GroupIDs = true, []int64{2, 6}
	groups := automationGroupFixture{groups: map[int64]*Group{
		2: {ID: 2, Platform: PlatformOpenAI, Status: StatusGroupInactive},
	}}
	settings := &ipv6DefaultsSettings{config: config}
	admin := &adminServiceImpl{settingService: &SettingService{settingRepo: settings}, groupRepo: groups}
	input := &CreateAccountInput{Type: AccountTypeOAuth, Platform: PlatformOpenAI, GroupIDs: []int64{7}, Concurrency: 8}
	require.NoError(t, admin.ApplyOAuthDefaults(t.Context(), input))
	require.Empty(t, input.GroupIDs)
	require.True(t, input.SkipDefaultGroupBind)
	require.Equal(t, config.OAuth[0].Concurrency, input.Concurrency)
	store := &automationSaveFixture{}
	svc := NewOpsAutomationService(settings, groups, store, nil)
	saved, err := svc.SaveConfig(t.Context(), config)
	require.NoError(t, err)
	require.True(t, saved.OAuth[0].Enabled)
	require.Equal(t, []int64{}, saved.OAuth[0].GroupIDs)
	require.False(t, saved.Ramp.Enabled)
	require.False(t, saved.Ranking.Enabled)
	require.False(t, saved.OAuthFallback.Enabled)
	require.Empty(t, saved.Ramp.GroupIDs)
	require.Empty(t, saved.Ranking.GroupIDs)
	require.Empty(t, saved.OAuthFallback.GroupIDs)
	require.False(t, svc.NeedsObservation())
	require.True(t, config.OAuthFallback.Enabled)
	settings.config = saved
	reloaded, err := svc.GetConfig(t.Context())
	require.NoError(t, err)
	require.Equal(t, saved, reloaded)
	input = &CreateAccountInput{Type: AccountTypeOAuth, Platform: PlatformOpenAI}
	require.NoError(t, admin.ApplyOAuthDefaults(t.Context(), input))
	require.True(t, input.SkipDefaultGroupBind)
	require.Empty(t, input.GroupIDs)
}

func TestOpsAutomationCreateUngroupedWithPlatformDefault(t *testing.T) {
	for _, tc := range []struct {
		name        string
		ids         []int64
		skipDefault bool
	}{
		{"web-inactive", []int64{2}, false},
		{"web-cleared", []int64{}, false},
		{"import-deleted", []int64{6}, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			config := DefaultOpsAutomationConfig()
			config.OAuth[0].Enabled, config.OAuth[0].GroupIDs = true, tc.ids
			config.OAuth[0].Concurrency, config.OAuth[0].Priority, config.OAuth[0].WSMode = 150, 1, "ctx_pool"
			config.OAuth[0].LoadFactor = 3
			accounts := &automationAccountFixture{}
			admin := &adminServiceImpl{
				settingService: &SettingService{settingRepo: &ipv6DefaultsSettings{config: config}},
				groupRepo:      automationGroupFixture{groups: map[int64]*Group{2: {ID: 2, Platform: PlatformOpenAI, Status: StatusGroupInactive}}},
				accountRepo:    accounts,
			}
			account, err := admin.CreateAccount(t.Context(), &CreateAccountInput{
				Name: "ungrouped", Type: AccountTypeOAuth, Platform: PlatformOpenAI,
				SkipDefaultGroupBind: tc.skipDefault, SkipMixedChannelCheck: true,
			})
			require.NoError(t, err)
			require.EqualValues(t, 17, account.ID)
			require.Empty(t, accounts.bound)
			require.Equal(t, 150, account.Concurrency)
			require.Equal(t, 1, account.Priority)
			require.NotNil(t, account.LoadFactor)
			require.Equal(t, 3, *account.LoadFactor)
			require.Equal(t, "ctx_pool", account.Extra["openai_oauth_responses_websockets_v2_mode"])
		})
	}
}

func TestOpsAutomationUngroupedAccountKeepsTemplateIPv6(t *testing.T) {
	proxies, _, settings := ipv6DefaultsFixture(t)
	template := &settings.config.OAuth[0]
	template.Enabled, template.GroupIDs = true, []int64{6}
	template.ProxyID = ptrIPv6(AutoIPv6ProxyID)
	accounts := &automationAccountFixture{}
	admin := &adminServiceImpl{
		settingService: &SettingService{settingRepo: settings},
		groupRepo:      automationGroupFixture{},
		accountRepo:    accounts,
		proxyRepo:      proxies,
	}
	account, err := admin.CreateAccount(t.Context(), &CreateAccountInput{
		Name: "ungrouped-ipv6", Type: AccountTypeOAuth, Platform: PlatformOpenAI,
	})
	require.NoError(t, err)
	require.Empty(t, accounts.bound)
	require.NotNil(t, account.ProxyID)
	require.Positive(t, *account.ProxyID)
}

func TestOpsAutomationLookupFailureDoesNotDropGroups(t *testing.T) {
	config := DefaultOpsAutomationConfig()
	config.OAuth[0].Enabled, config.OAuth[0].GroupIDs = true, []int64{1, 2}
	groups := automationGroupFixture{groups: map[int64]*Group{1: {ID: 1, Platform: PlatformOpenAI, Status: StatusActive}}, err: errors.New("lookup interrupted")}
	settings := &ipv6DefaultsSettings{config: config}
	admin := &adminServiceImpl{settingService: &SettingService{settingRepo: settings}, groupRepo: groups}
	input := &CreateAccountInput{Type: AccountTypeOAuth, Platform: PlatformOpenAI}
	require.ErrorIs(t, admin.ApplyOAuthDefaults(t.Context(), input), groups.err)
	require.Empty(t, input.GroupIDs)
	store := &automationSaveFixture{}
	_, err := NewOpsAutomationService(settings, groups, store, nil).SaveConfig(t.Context(), config)
	require.ErrorIs(t, err, groups.err)
	require.Nil(t, store.saved)
}
