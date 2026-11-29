package service

import (
	"context"
	"testing"

	"github.com/Wei-Shaw/sub2api/internal/pkg/nativeipv6"
	"github.com/stretchr/testify/require"
)

type nativeProxyTestRepo struct {
	ProxyRepository
	proxy *Proxy
	calls int
}

func (r *nativeProxyTestRepo) GetByID(context.Context, int64) (*Proxy, error) {
	r.calls++
	return r.proxy, nil
}

func TestNativeIPv6ExistingSelectionDoesNotAutoRebind(t *testing.T) {
	id := int64(9)
	repo := &nativeProxyTestRepo{proxy: &Proxy{ID: id, Protocol: "http", Status: StatusActive}}
	selected, err := prepareNativeIPv6Proxy(context.Background(), repo, PlatformOpenAI, AccountTypeOAuth, &id, "")
	require.NoError(t, err)
	require.Equal(t, id, *selected)
	zero := int64(0)
	selected, err = prepareNativeIPv6Proxy(context.Background(), repo, PlatformOpenAI, AccountTypeOAuth, &zero, "")
	require.NoError(t, err)
	require.Nil(t, selected)
	require.Equal(t, 1, repo.calls)
	_, err = prepareNativeIPv6Proxy(context.Background(), repo, PlatformOpenAI, AccountTypeOAuth, nil, "ipv6")
	require.Error(t, err)
}

func TestNativeIPv6MissingProxyAndReadiness(t *testing.T) {
	id := int64(10)
	a := &Account{ID: 1, ProxyID: &id, Status: StatusActive, Schedulable: true}
	require.Equal(t, "unavailable://bound-proxy", boundAccountProxyURL(a))
	a.Proxy = &Proxy{ID: id, Protocol: "ipv6", Host: "2001:db8:feed:200::1", Status: StatusActive}
	require.False(t, a.IsSchedulable())
	require.Equal(t, "unavailable://ipv6-source", boundAccountProxyURL(a))
	nativeipv6.SetReady(a.Proxy.Host, true)
	defer nativeipv6.SetReady(a.Proxy.Host, false)
	require.True(t, a.IsSchedulable())
	require.Equal(t, "ipv6://[2001:db8:feed:200::1]", boundAccountProxyURL(a))
	a.Proxy.Status = "inactive"
	require.False(t, a.IsSchedulable())
	require.Equal(t, "unavailable://bound-proxy", boundAccountProxyURL(a))
}

func TestNativeIPv6CannotImportArbitrarySource(t *testing.T) {
	repo := WrapNativeIPv6Repository(&nativeProxyTestRepo{}, nil, nil, nil)
	err := repo.Create(context.Background(), &Proxy{Protocol: "ipv6", Host: "2001:db8::1"})
	require.ErrorContains(t, err, "allocated by this server")
}
