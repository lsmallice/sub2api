//go:build unit

package service

import (
	"context"
	"net/http"
	"testing"

	"github.com/Wei-Shaw/sub2api/internal/config"
	"github.com/stretchr/testify/require"
)

func TestAccountTestPrivateOriginExceptionIsExactAndOptIn(t *testing.T) {
	restrictAccountTestTargets(t)
	stubOutboundResolver(t, "172.18.0.1")
	svc := &AccountTestService{cfg: modelSyncConfig(config.URLAllowlistConfig{AllowInsecureHTTP: true})}
	const origin = "http://172.18.0.1:18095"
	_, err := svc.validateOpenAIAccountTestBaseURL(origin)
	require.ErrorIs(t, err, errTestTargetNotAllowed)
	svc.cfg.Security.URLAllowlist.AccountTestPrivateOrigins = []string{origin}
	got, err := svc.validateOpenAIAccountTestBaseURL(origin + "/v1/")
	require.NoError(t, err)
	require.Equal(t, origin+"/v1", got)

	for _, target := range []string{
		"http://172.18.0.1:18096", "https://172.18.0.1:18095", "http://172.18.0.2:18095",
		"http://127.0.0.1:18095", "http://169.254.169.254/latest/meta-data",
		"http://relay.internal.test:18095", "http://user:pass@172.18.0.1:18095",
		origin + "?target=other", origin + "#other",
	} {
		t.Run(target, func(t *testing.T) {
			_, err := svc.validateOpenAIAccountTestBaseURL(target)
			require.Error(t, err)
		})
	}
	// The exception must not change billing probes, model previews or other platforms.
	_, err = svc.validateUpstreamBaseURL(origin)
	require.ErrorIs(t, err, errTestTargetNotAllowed)
	svc.cfg.Security.URLAllowlist.AllowInsecureHTTP = false
	_, err = svc.validateOpenAIAccountTestBaseURL(origin)
	require.Error(t, err)
}

func TestAccountTestPrivateOriginConfigurationRejectsBroadTargets(t *testing.T) {
	for _, origin := range []string{
		"http://*.internal:18095", "http://relay.internal:18095", "http://172.18.0.1:18095/v1",
		"http://172.18.0.1:18095?x=1", "http://172.18.0.1:18095#x", "http://user@172.18.0.1:18095",
		"http://169.254.169.254", "http://100.100.100.200", "http://0.0.0.0", "http://93.184.216.34",
		"http://[fe80::1%25eth0]:18095", "http://172.18.0.1:0", "http://172.18.0.1:65536",
	} {
		require.Empty(t, accountTestPrivateOrigin(origin, true), origin)
	}
	require.Equal(t, "http://172.18.0.1:80", accountTestPrivateOrigin("http://172.18.0.1/", true))
	require.Equal(t, "https://[fd00::1]:443", accountTestPrivateOrigin("https://[fd00:0:0:0:0:0:0:1]", true))
}

func TestOpenAIAccountTestPrivateOriginDoesNotAuthorizeSubsite(t *testing.T) {
	restrictAccountTestTargets(t)
	stubOutboundResolver(t, "172.18.0.1")
	const origin = "http://172.18.0.1:18095"
	svc := &AccountTestService{cfg: modelSyncConfig(config.URLAllowlistConfig{
		AllowInsecureHTTP: true, AccountTestPrivateOrigins: []string{origin},
	})}
	account := &Account{ID: 42, Platform: PlatformOpenAI, Type: AccountTypeAPIKey}
	_, err := svc.validateOpenAIAccountTestBaseURLForAccount(account, origin)
	require.NoError(t, err)
	subsiteID := int64(7)
	account.SubsiteID = &subsiteID
	_, err = svc.validateOpenAIAccountTestBaseURLForAccount(account, origin)
	require.ErrorIs(t, err, errTestTargetNotAllowed)
}

func TestOpenAIAccountTestPrivateOriginPreservesOutboundGuards(t *testing.T) {
	restrictAccountTestTargets(t)
	const origin = "http://172.18.0.1:18095"
	for _, tc := range []struct {
		name, target, platform string
		subsite, publicOnly    bool
		wantPublicOnly         bool
	}{
		{"approved main origin", origin + "/v1/responses", PlatformOpenAI, false, false, false},
		{"different port", "http://172.18.0.1:18096/v1/responses", PlatformOpenAI, false, false, true},
		{"subsite cannot inherit exception", origin + "/v1/responses", PlatformOpenAI, true, false, true},
		{"existing public guard wins", origin + "/v1/responses", PlatformOpenAI, false, true, true},
		{"other platform cannot inherit exception", origin + "/v1/messages", PlatformAnthropic, false, false, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			account := &Account{ID: 42, Platform: tc.platform, Type: AccountTypeAPIKey}
			if tc.subsite {
				id := int64(7)
				account.SubsiteID = &id
			}
			ctx := context.Background()
			if tc.publicOnly {
				ctx = WithHTTPUpstreamPublicHostsOnly(ctx)
			}
			req, err := http.NewRequestWithContext(ctx, http.MethodPost, tc.target, nil)
			require.NoError(t, err)
			upstream := &queuedHTTPUpstream{responses: []*http.Response{newJSONResponse(http.StatusOK, "{}")}}
			svc := &AccountTestService{
				cfg: modelSyncConfig(config.URLAllowlistConfig{
					AllowInsecureHTTP: true, AllowPrivateHosts: true, AccountTestPrivateOrigins: []string{origin},
				}),
				httpUpstream: upstream,
			}
			resp, err := svc.doOpenAIAccountTestUpstream(req, "", account, true)
			require.NoError(t, err)
			t.Cleanup(func() { _ = resp.Body.Close() })
			require.Len(t, upstream.requests, 1)
			require.Equal(t, tc.wantPublicOnly, HTTPUpstreamPublicHostsOnly(upstream.requests[0].Context()))
			require.True(t, HTTPUpstreamRedirectsDisabled(upstream.requests[0].Context()))
		})
	}
}

func TestLocalQualitySampleAllowsOnlyConfiguredPrivateOrigin(t *testing.T) {
	restrictAccountTestTargets(t)
	const origin = "http://172.18.0.1:18095"
	for _, tc := range []struct {
		name, baseURL, stream string
		allowed, complete     bool
	}{
		{"approved complete", origin, "data: {\"type\":\"response.output_text.delta\",\"delta\":\"4\"}\n\ndata: {\"type\":\"response.completed\",\"response\":{\"status\":\"completed\"}}\n\n", true, true},
		{"unapproved port", "http://172.18.0.1:18096", "", false, false},
		{"approved incomplete", origin, "data: {\"type\":\"response.output_text.delta\",\"delta\":\"4\"}\n\n", true, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			account := &Account{ID: 42, Platform: PlatformOpenAI, Type: AccountTypeAPIKey,
				Credentials: map[string]any{"api_key": "test-key", "base_url": tc.baseURL}}
			upstream := &queuedHTTPUpstream{responses: []*http.Response{newJSONResponse(http.StatusOK, tc.stream)}}
			svc := &AccountTestService{
				cfg:          modelSyncConfig(config.URLAllowlistConfig{AllowInsecureHTTP: true, AccountTestPrivateOrigins: []string{origin}}),
				accountRepo:  &mockAccountRepoForGemini{accountsByID: map[int64]*Account{42: account}},
				httpUpstream: upstream,
			}
			result, err := runLocalQualitySample(context.Background(), svc, 42, "gpt-6.1-sol", "What is 2 + 2?")
			if tc.complete {
				require.NoError(t, err)
				require.Equal(t, "success", result.Status)
				require.Equal(t, "4", result.ResponseText)
			} else {
				require.Error(t, err)
				require.Nil(t, result)
			}
			if tc.allowed {
				require.Len(t, upstream.requests, 1)
				require.Equal(t, origin+"/v1/responses", upstream.requests[0].URL.String())
				require.True(t, HTTPUpstreamRedirectsDisabled(upstream.requests[0].Context()))
			} else {
				require.Empty(t, upstream.requests)
			}
		})
	}
}
