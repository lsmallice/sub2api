package repository

import (
	"context"
	"io"
	"net/http"
	"os"
	"os/exec"
	"strings"
	"testing"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/pkg/nativeipv6"
	"github.com/Wei-Shaw/sub2api/internal/pkg/proxyurl"
	"github.com/Wei-Shaw/sub2api/internal/pkg/proxyutil"
	"github.com/stretchr/testify/require"
)

func TestNativeIPv6ReqClientCannotFallback(t *testing.T) {
	c, err := getSharedReqClient(reqClientOptions{ProxyURL: "ipv6://[2001:db8:feed:300::1]", Impersonate: true, Timeout: time.Second})
	require.NoError(t, err)
	_, err = c.R().Get("https://127.0.0.1:1/")
	require.ErrorContains(t, err, "Ipv6 source is not ready")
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
