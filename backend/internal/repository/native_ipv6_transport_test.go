package repository

import (
	"context"
	"io"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"strings"
	"testing"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/pkg/nativeipv6"
	"github.com/Wei-Shaw/sub2api/internal/pkg/proxyurl"
	"github.com/Wei-Shaw/sub2api/internal/pkg/proxyutil"
	"github.com/Wei-Shaw/sub2api/internal/pkg/tlsfingerprint"
	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/stretchr/testify/require"
)

func TestNormalizeProxyURLPreservesIPv6Brackets(t *testing.T) {
	for _, tc := range []struct{ raw, want, host, port string }{
		{"ipv6://[2001:db8:feed:300::1]", "ipv6://[2001:db8:feed:300::1]", "2001:db8:feed:300::1", ""},
		{"ipv6://[2001:DB8:FEED:300::ABCD]", "ipv6://[2001:db8:feed:300::abcd]", "2001:db8:feed:300::abcd", ""},
		{"http://[2001:db8::1]:80", "http://[2001:db8::1]", "2001:db8::1", ""},
		{"https://[2001:db8::1]:443", "https://[2001:db8::1]", "2001:db8::1", ""},
		{"http://[2001:db8::1]:8080", "http://[2001:db8::1]:8080", "2001:db8::1", "8080"},
		{"socks5://[2001:db8::1]:1080", "socks5h://[2001:db8::1]:1080", "2001:db8::1", "1080"},
		{"http://PROXY.local:80/path?query=1", "http://proxy.local", "proxy.local", ""},
	} {
		t.Run(tc.raw, func(t *testing.T) {
			key, parsed, err := normalizeProxyURL(tc.raw)
			require.NoError(t, err)
			require.Equal(t, tc.want, key)
			require.Equal(t, tc.host, parsed.Hostname())
			require.Equal(t, tc.port, parsed.Port())
			reparsed, err := url.Parse(key)
			require.NoError(t, err)
			require.Equal(t, parsed.Host, reparsed.Host)
			if parsed.Scheme == nativeipv6.Scheme {
				_, err = nativeipv6.ParseSource(parsed)
				require.NoError(t, err)
			}
		})
	}
}

func TestNativeIPv6UpstreamClientsKeepSourceAndFailClosed(t *testing.T) {
	for _, fingerprint := range []bool{false, true} {
		name := "standard"
		if fingerprint {
			name = "tls-fingerprint"
		}
		t.Run(name, func(t *testing.T) {
			s := NewHTTPUpstream(nil).(*httpUpstreamService)
			proxy := (&service.Proxy{Protocol: nativeipv6.Scheme, Host: "2001:db8:feed:301::123"}).URL()
			var entry *upstreamClientEntry
			var err error
			if fingerprint {
				entry, err = s.getClientEntryWithTLS(proxy, 1, 1, &tlsfingerprint.Profile{Name: "test"}, service.HTTPUpstreamProfileDefault, false, false)
			} else {
				entry, err = s.getClientEntry(proxy, 1, 1, service.HTTPUpstreamProfileDefault, false, false, "")
			}
			require.NoError(t, err)
			t.Cleanup(entry.client.CloseIdleConnections)
			require.Equal(t, proxy, entry.proxyKey)
			// An unbound source must fail locally instead of silently using direct egress.
			_, err = entry.client.Get("https://127.0.0.1:1/")
			require.ErrorContains(t, err, "Ipv6 source is not ready")
		})
	}
}

func TestNativeIPv6ReqClientCannotFallback(t *testing.T) {
	c, err := getSharedReqClient(reqClientOptions{ProxyURL: "ipv6://[2001:db8:feed:300::1]", Impersonate: true, Timeout: time.Second})
	require.NoError(t, err)
	_, err = c.R().Get("https://127.0.0.1:1/")
	require.ErrorContains(t, err, "Ipv6 source is not ready")
}

func TestNativeIPv6UpstreamPolicyPreservesSourceForHTTPAndTLS(t *testing.T) {
	for _, fingerprint := range []bool{false, true} {
		for _, publicOnly := range []bool{false, true} {
			for _, scheme := range []string{"http", "https"} {
				name := scheme + "/standard"
				if fingerprint {
					name = scheme + "/fingerprint"
				}
				if publicOnly {
					name += "/public-only"
				}
				t.Run(name, func(t *testing.T) {
					up := NewHTTPUpstream(nil).(*httpUpstreamService)
					proxy := "ipv6://[2001:db8:feed:301::124]"
					var entry *upstreamClientEntry
					var err error
					if fingerprint {
						entry, err = up.getClientEntryWithTLSPolicy(proxy, 1, 1, &tlsfingerprint.Profile{Name: "test"}, service.HTTPUpstreamProfileDefault, false, false, publicOnly)
					} else {
						entry, err = up.getClientEntryWithPolicy(proxy, 1, 1, service.HTTPUpstreamProfileDefault, false, false, "", publicOnly)
					}
					require.NoError(t, err)
					t.Cleanup(entry.client.CloseIdleConnections)
					_, err = entry.client.Get(scheme + "://[2606:4700:4700::1111]/")
					require.ErrorContains(t, err, "Ipv6 source is not ready")
					require.ErrorIs(t, entry.client.CheckRedirect(nil, nil), http.ErrUseLastResponse)
				})
			}
		}
	}
}

// This opt-in test needs a dedicated test prefix and NET_ADMIN, never a business
// pool. It verifies the peer-observed source through both production transports.
func TestNativeIPv6LinuxEgress(t *testing.T) {
	prefix := os.Getenv("IPV6_TEST_PREFIX")
	if prefix == "" {
		t.Skip("dedicated Linux Ipv6 fixture not configured")
	}
	cfg := nativeipv6.Config{Prefix: prefix, Interface: os.Getenv("IPV6_TEST_INTERFACE"), StateDir: t.TempDir()}
	require.NoError(t, nativeipv6.Initialize(cfg))
	m, err := nativeipv6.Open(cfg, nil)
	require.NoError(t, err)
	lease, err := m.Allocate(context.Background(), "linux-egress-verification")
	require.NoError(t, err)
	t.Cleanup(func() {
		nativeipv6.SetReady(lease.Address, false)
		_ = exec.Command("ip", "-6", "address", "del", lease.Address+"/128", "dev", cfg.Interface).Run()
	})
	_, u, err := proxyurl.Parse("ipv6://[" + lease.Address + "]")
	require.NoError(t, err)
	transport := &http.Transport{TLSHandshakeTimeout: 10 * time.Second, ForceAttemptHTTP2: true}
	require.NoError(t, proxyutil.ConfigureTransportProxy(transport, u))
	defer transport.CloseIdleConnections()
	client := &http.Client{Transport: transport, Timeout: 15 * time.Second}
	res, err := client.Get("https://cloudflare.com/cdn-cgi/trace")
	require.NoError(t, err)
	body, err := io.ReadAll(io.LimitReader(res.Body, 8192))
	res.Body.Close()
	require.NoError(t, err)
	require.Contains(t, string(body), "ip="+lease.Address+"\n")
	reqClient, err := getSharedReqClient(reqClientOptions{ProxyURL: u.String(), Impersonate: true, Timeout: 15 * time.Second})
	require.NoError(t, err)
	defer reqClient.GetTransport().CloseIdleConnections()
	reqRes, err := reqClient.R().Get("https://cloudflare.com/cdn-cgi/trace")
	require.NoError(t, err)
	require.Contains(t, reqRes.String(), "ip="+lease.Address+"\n")
	require.True(t, strings.Contains(string(body), "http="))
}

// Use an already bound, unassigned fixture address without altering host addresses.
func TestNativeIPv6BoundSourceUpstreamEgress(t *testing.T) {
	source := os.Getenv("IPV6_TEST_SOURCE")
	if source == "" {
		t.Skip("bound, unassigned Linux Ipv6 fixture not configured")
	}
	nativeipv6.SetReady(source, true)
	t.Cleanup(func() { nativeipv6.SetReady(source, false) })
	proxy := (&service.Proxy{Protocol: nativeipv6.Scheme, Host: source}).URL()
	for _, fingerprint := range []bool{false, true} {
		up := NewHTTPUpstream(nil).(*httpUpstreamService)
		var entry *upstreamClientEntry
		var err error
		if fingerprint {
			entry, err = up.getClientEntryWithTLS(proxy, 1, 1, &tlsfingerprint.Profile{Name: "test"}, service.HTTPUpstreamProfileDefault, false, false)
		} else {
			entry, err = up.getClientEntry(proxy, 1, 1, service.HTTPUpstreamProfileDefault, false, false, "")
		}
		require.NoError(t, err)
		t.Cleanup(entry.client.CloseIdleConnections)
		entry.client.Timeout = 15 * time.Second
		res, err := entry.client.Get("https://cloudflare.com/cdn-cgi/trace")
		require.NoError(t, err)
		body, err := io.ReadAll(io.LimitReader(res.Body, 8192))
		res.Body.Close()
		require.NoError(t, err)
		require.Equal(t, http.StatusOK, res.StatusCode)
		require.Contains(t, string(body), "ip="+source+"\n")
	}
}
