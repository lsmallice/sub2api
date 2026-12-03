package nativeipv6

import (
	"context"
	"fmt"
	"net/url"
	"os"
	"path/filepath"
	"sync"
	"testing"

	"github.com/stretchr/testify/require"
)

type fakeNetwork struct {
	mu        sync.Mutex
	addresses map[string]AddressInfo
	fail      bool
}

func (n *fakeNetwork) List(context.Context) (map[string]AddressInfo, error) {
	n.mu.Lock()
	defer n.mu.Unlock()
	if n.fail {
		return nil, fmt.Errorf("network unavailable")
	}
	result := map[string]AddressInfo{}
	for k, v := range n.addresses {
		result[k] = v
	}
	return result, nil
}
func (n *fakeNetwork) Add(_ context.Context, a string) error {
	n.mu.Lock()
	defer n.mu.Unlock()
	if n.fail {
		return fmt.Errorf("network unavailable")
	}
	n.addresses[a] = AddressInfo{Local: a, PrefixLen: 128}
	return nil
}
func testManager(t *testing.T) (*Manager, *fakeNetwork, Config) {
	t.Helper()
	cfg := Config{Prefix: "2001:db8:feed:100::/64", Interface: "eth0", StateDir: t.TempDir()}
	require.NoError(t, Initialize(cfg))
	network := &fakeNetwork{addresses: map[string]AddressInfo{}}
	m, err := Open(cfg, network)
	require.NoError(t, err)
	t.Cleanup(func() {
		network.mu.Lock()
		defer network.mu.Unlock()
		for a := range network.addresses {
			SetReady(a, false)
		}
	})
	return m, network, cfg
}

func TestNativeIPv6SharedAllocationAndIdempotency(t *testing.T) {
	m, network, cfg := testManager(t)
	other, err := Open(cfg, network)
	require.NoError(t, err)
	var wg sync.WaitGroup
	results := make(chan Lease, 24)
	failures := make(chan error, 24)
	for i := 0; i < 24; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			slot := m
			if i%2 == 0 {
				slot = other
			}
			lease, e := slot.Allocate(context.Background(), fmt.Sprintf("operation-%08d", i/2))
			results <- lease
			failures <- e
		}(i)
	}
	wg.Wait()
	close(results)
	close(failures)
	for e := range failures {
		require.NoError(t, e)
	}
	seen := map[string]int{}
	operations := map[string]string{}
	for lease := range results {
		require.True(t, lease.Ready)
		seen[lease.Address]++
		operations[lease.Operation] = lease.Address
	}
	require.Len(t, seen, 12)
	for _, n := range seen {
		require.Equal(t, 2, n)
	}
	restarted, err := Open(cfg, network)
	require.NoError(t, err)
	lease, err := restarted.Allocate(context.Background(), "operation-00000000")
	require.NoError(t, err)
	require.Equal(t, operations["operation-00000000"], lease.Address)
	lease, err = restarted.Allocate(context.Background(), "after-restart")
	require.NoError(t, err)
	require.Equal(t, "2001:db8:feed:100::d", lease.Address)
}

func TestNativeIPv6RestoresMissingAddressesAndFailsClosed(t *testing.T) {
	m, network, cfg := testManager(t)
	lease, err := m.Allocate(context.Background(), "restore-test")
	require.NoError(t, err)
	network.mu.Lock()
	network.addresses = map[string]AddressInfo{}
	network.mu.Unlock()
	m.Reconcile(context.Background())
	require.True(t, IsReady(lease.Address))
	require.Equal(t, 1, m.Status().Ready)
	network.mu.Lock()
	network.fail = true
	network.mu.Unlock()
	m.Reconcile(context.Background())
	require.False(t, IsReady(lease.Address))
	require.False(t, m.Status().Available)
	network.mu.Lock()
	network.fail = false
	network.mu.Unlock()
	m.Reconcile(context.Background())
	require.True(t, IsReady(lease.Address))
	require.NoError(t, os.Remove(filepath.Join(cfg.StateDir, "state.json")))
	m.Reconcile(context.Background())
	require.False(t, IsReady(lease.Address))
	_, err = m.Allocate(context.Background(), "must-not-reset")
	require.Error(t, err)
	require.Error(t, Initialize(cfg))
}

func TestNativeIPv6GuardHighWaterAndForeignAddress(t *testing.T) {
	m, network, cfg := testManager(t)
	require.NoError(t, atomicJSON(cfg.StateDir, "counter.guard.json", diskState{Version: 1, Prefix: cfg.Prefix, Interface: cfg.Interface, Issued: "16"}))
	require.NoError(t, network.Add(context.Background(), "2001:db8:feed:100::11"))
	_, err := m.Allocate(context.Background(), "foreign-conflict")
	require.ErrorContains(t, err, "already exists")
	lease, err := m.Allocate(context.Background(), "new-allocation")
	require.NoError(t, err)
	require.Equal(t, "2001:db8:feed:100::12", lease.Address)
	require.Error(t, m.Ensure(context.Background(), "2001:db8:feed:100::11"))
}

func TestNativeIPv6PolicyCompareAndSwap(t *testing.T) {
	m, network, cfg := testManager(t)
	other, err := Open(cfg, network)
	require.NoError(t, err)
	p, err := m.Policy(context.Background())
	require.NoError(t, err)
	require.False(t, p.AutoAssign)
	require.Equal(t, "inherit", p.OpenAITemplate)
	p.AutoAssign = true
	updated, err := m.SavePolicy(context.Background(), p)
	require.NoError(t, err)
	_, err = other.SavePolicy(context.Background(), p)
	require.ErrorIs(t, err, ErrPolicyConflict)
	current, err := other.Policy(context.Background())
	require.NoError(t, err)
	require.Equal(t, updated, current)
}

func TestNativeIPv6RejectsCorruptionAndInvalidInitialization(t *testing.T) {
	m, _, cfg := testManager(t)
	lease, err := m.Allocate(context.Background(), "corruption-test")
	require.NoError(t, err)
	err = m.locked(context.Background(), func(s *diskState) error {
		v := s.Leases[lease.Address]
		v.Address = "2001:db8:other::1"
		s.Leases[lease.Address] = v
		return atomicJSON(cfg.StateDir, "state.json", s)
	})
	require.NoError(t, err)
	_, err = Open(cfg, nil)
	require.ErrorContains(t, err, "identity")
	for _, prefix := range []string{"::/0", "fd00::/64", "fe80::/64", "2001:db8::1/64", "10.0.0.0/24"} {
		require.Error(t, Initialize(Config{Prefix: prefix, Interface: "eth0", StateDir: t.TempDir()}))
	}
}

func TestNativeIPv6NoDirectFallback(t *testing.T) {
	u, err := url.Parse("ipv6://[2001:db8:feed:101::1]")
	require.NoError(t, err)
	dial, err := Dialer(u)
	require.NoError(t, err)
	_, err = dial(context.Background(), "tcp", "[::1]:80")
	require.ErrorContains(t, err, "not ready")
	SetReady(u.Hostname(), true)
	defer SetReady(u.Hostname(), false)
	_, err = dial(context.Background(), "tcp", "[::1]:80")
	require.ErrorContains(t, err, "public IPv6")
	for _, target := range []string{"[2001:db8::2]:80", "[100::1]:80", "[fd00::2]:80", "[fe80::2]:80"} {
		_, err = dial(context.Background(), "tcp", target)
		require.ErrorContains(t, err, "public IPv6", target)
	}
	_, err = dial(context.Background(), "tcp", "127.0.0.1:80")
	require.Error(t, err)
	_, err = dial(context.Background(), "tcp4", "example.com:443")
	require.Error(t, err)
	for _, raw := range []string{"ipv6://[::1]", "ipv6://[fd00::1]", "ipv6://[2001:db8::1]:80", "ipv6://user@[2001:db8::1]", "ipv6://[2001:db8::1]/path"} {
		u, _ := url.Parse(raw)
		_, err = Dialer(u)
		require.Error(t, err)
	}
}

func TestNativeIPv6ReleaseReturnsAbandonedAllocation(t *testing.T) {
	m, network, cfg := testManager(t)
	lease, err := m.Allocate(context.Background(), "abandoned-operation")
	require.NoError(t, err)
	require.True(t, lease.Ready)
	require.NoError(t, m.Release(context.Background(), lease.Address))
	// Releasing twice stays a no-op so a retry after a crash cannot corrupt the
	// lease table.
	require.NoError(t, m.Release(context.Background(), lease.Address))
	require.NoError(t, m.Release(context.Background(), "2001:db8:feed:100::ffff"))

	restarted, err := Open(cfg, network)
	require.NoError(t, err)
	// The freed operation no longer resolves to the old lease, and the slot is
	// usable again with a fresh address: addresses are never handed out twice.
	reused, err := restarted.Allocate(context.Background(), "abandoned-operation")
	require.NoError(t, err)
	require.NotEqual(t, lease.Address, reused.Address)
}
