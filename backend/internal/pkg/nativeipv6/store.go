package nativeipv6

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"math/big"
	"net/netip"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"golang.org/x/sys/unix"
)

type Config struct{ Prefix, Interface, StateDir string }

const MaxAddresses = 8192

type Lease struct {
	Address   string    `json:"address"`
	Operation string    `json:"operation"`
	CreatedAt time.Time `json:"created_at"`
	Ready     bool      `json:"ready"`
}
type diskState struct {
	Version   int              `json:"version"`
	Prefix    string           `json:"prefix"`
	Interface string           `json:"interface"`
	Issued    string           `json:"issued"`
	Leases    map[string]Lease `json:"leases"`
	Policy    Policy           `json:"policy"`
}
type Policy struct {
	AutoAssign     bool   `json:"auto_assign"`
	OpenAITemplate string `json:"openai_template"`
	Revision       uint64 `json:"revision"`
}
type Status struct {
	Configured bool   `json:"configured"`
	Available  bool   `json:"available"`
	Prefix     string `json:"prefix"`
	Issued     string `json:"issued"`
	Ready      int    `json:"ready"`
	Pending    int    `json:"pending"`
	Error      string `json:"error,omitempty"`
	Policy     Policy `json:"policy"`
}
type Manager struct {
	cfg     Config
	network Network
	mu      sync.Mutex
	status  Status
}

func validateConfig(cfg Config) error {
	p, err := netip.ParsePrefix(cfg.Prefix)
	if err != nil || !p.Addr().Is6() || p.Addr().Is4In6() || !p.Addr().IsGlobalUnicast() || p.Addr().IsPrivate() || p != p.Masked() || p.Bits() < 64 || p.Bits() > 120 {
		return errors.New("Ipv6 requires a dedicated canonical public /64 to /120 allocation prefix")
	}
	if cfg.Interface == "" || len(cfg.Interface) > 15 || strings.ContainsAny(cfg.Interface, " /\\\x00\n\r") || !filepath.IsAbs(cfg.StateDir) {
		return errors.New("invalid Ipv6 interface or state directory")
	}
	return nil
}

func ConfigFromEnv() Config {
	return Config{Prefix: os.Getenv("IPV6_PREFIX"), Interface: os.Getenv("IPV6_INTERFACE"), StateDir: os.Getenv("IPV6_STATE_DIR")}
}

func Open(cfg Config, network Network) (*Manager, error) {
	if err := validateConfig(cfg); err != nil {
		return nil, err
	}
	if err := os.MkdirAll(cfg.StateDir, 0700); err != nil {
		return nil, err
	}
	if network == nil {
		network = LinuxNetwork{Interface: cfg.Interface}
	}
	m := &Manager{cfg: cfg, network: network, status: Status{Configured: true, Prefix: cfg.Prefix}}
	// Allocation state must be explicitly initialized, never recreated on restart.
	if err := m.locked(context.Background(), func(s *diskState) error { return nil }); err != nil {
		return nil, err
	}
	return m, nil
}

func Initialize(cfg Config) error {
	if err := validateConfig(cfg); err != nil {
		return err
	}
	if err := os.MkdirAll(cfg.StateDir, 0700); err != nil {
		return err
	}
	f, err := os.OpenFile(filepath.Join(cfg.StateDir, "initialized"), os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0600)
	if err != nil {
		return errors.New("Ipv6 state already initialized or unavailable")
	}
	if err = f.Sync(); err != nil {
		f.Close()
		return err
	}
	f.Close()
	for _, name := range []string{"state.json", "counter.json", "counter.guard.json"} {
		if _, e := os.Lstat(filepath.Join(cfg.StateDir, name)); !os.IsNotExist(e) {
			return errors.New("refusing to initialize existing Ipv6 state")
		}
	}
	s := diskState{Version: 1, Prefix: cfg.Prefix, Interface: cfg.Interface, Issued: "0", Leases: map[string]Lease{}}
	for _, name := range []string{"counter.json", "counter.guard.json", "state.json"} {
		if err := atomicJSON(cfg.StateDir, name, s); err != nil {
			return err
		}
	}
	return nil
}

func atomicJSON(dir, name string, value any) error {
	b, err := json.Marshal(value)
	if err != nil {
		return err
	}
	f, err := os.CreateTemp(dir, ".ipv6-")
	if err != nil {
		return err
	}
	defer os.Remove(f.Name())
	if _, err = f.Write(b); err == nil {
		err = f.Sync()
	}
	closeErr := f.Close()
	if err != nil {
		return err
	}
	if closeErr != nil {
		return closeErr
	}
	if err = os.Rename(f.Name(), filepath.Join(dir, name)); err != nil {
		return err
	}
	d, err := os.Open(dir)
	if err != nil {
		return err
	}
	defer d.Close()
	return d.Sync()
}

func (m *Manager) locked(ctx context.Context, fn func(*diskState) error) error {
	if _, err := os.Stat(filepath.Join(m.cfg.StateDir, "initialized")); err != nil {
		return errors.New("Ipv6 initialization marker is missing")
	}
	f, err := os.OpenFile(filepath.Join(m.cfg.StateDir, "lock"), os.O_CREATE|os.O_RDWR, 0600)
	if err != nil {
		return err
	}
	defer f.Close()
	for {
		err = unix.Flock(int(f.Fd()), unix.LOCK_EX|unix.LOCK_NB)
		if err == nil {
			break
		}
		if err != unix.EWOULDBLOCK {
			return err
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(20 * time.Millisecond):
		}
	}
	defer unix.Flock(int(f.Fd()), unix.LOCK_UN)
	var state diskState
	b, err := os.ReadFile(filepath.Join(m.cfg.StateDir, "state.json"))
	if err != nil {
		return errors.New("Ipv6 state missing; initialization or recovery is required")
	}
	if err = json.Unmarshal(b, &state); err != nil || state.Version != 1 || state.Prefix != m.cfg.Prefix || state.Interface != m.cfg.Interface || state.Leases == nil {
		return errors.New("invalid Ipv6 state identity")
	}
	n, ok := new(big.Int).SetString(state.Issued, 10)
	if !ok || n.Sign() < 0 {
		return errors.New("invalid Ipv6 allocation counter")
	}
	valid := 0
	for _, name := range []string{"counter.json", "counter.guard.json"} {
		var guard diskState
		b, e := os.ReadFile(filepath.Join(m.cfg.StateDir, name))
		if e != nil || json.Unmarshal(b, &guard) != nil || guard.Version != 1 || guard.Prefix != m.cfg.Prefix || guard.Interface != m.cfg.Interface {
			continue
		}
		v, ok := new(big.Int).SetString(guard.Issued, 10)
		if !ok || v.Sign() < 0 {
			continue
		}
		valid++
		if v.Cmp(n) > 0 {
			n = v
		}
	}
	if valid == 0 {
		return errors.New("Ipv6 counters unavailable; allocation remains stopped")
	}
	state.Issued = n.String()
	if mode := state.Policy.OpenAITemplate; mode != "" && mode != "inherit" && mode != "direct" && mode != "ipv6" {
		return errors.New("invalid Ipv6 policy")
	}
	p := netip.MustParsePrefix(state.Prefix)
	prefixBytes := p.Addr().As16()
	base := new(big.Int).SetBytes(prefixBytes[:])
	seen := map[string]bool{}
	if len(state.Leases) > MaxAddresses {
		return errors.New("Ipv6 address limit exceeded")
	}
	for address, lease := range state.Leases {
		a, e := netip.ParseAddr(address)
		if e != nil || !p.Contains(a) || a.String() != address || lease.Address != address || seen[lease.Operation] || len(lease.Operation) < 8 {
			return errors.New("invalid Ipv6 lease identity")
		}
		b := a.As16()
		sequence := new(big.Int).Sub(new(big.Int).SetBytes(b[:]), base)
		if sequence.Sign() <= 0 || sequence.Cmp(n) > 0 {
			return errors.New("invalid Ipv6 lease counter")
		}
		seen[lease.Operation] = true
	}
	return fn(&state)
}

func (m *Manager) Allocate(ctx context.Context, operation string) (Lease, error) {
	var lease Lease
	if len(operation) < 8 || len(operation) > 200 {
		return lease, errors.New("invalid Ipv6 allocation operation")
	}
	err := m.locked(ctx, func(s *diskState) error {
		for _, v := range s.Leases {
			if v.Operation == operation {
				lease = v
				return nil
			}
		}
		if len(s.Leases) >= MaxAddresses {
			return errors.New("Ipv6 address limit reached")
		}
		n, _ := new(big.Int).SetString(s.Issued, 10)
		n.Add(n, big.NewInt(1))
		p := netip.MustParsePrefix(s.Prefix)
		if n.BitLen() > 128-p.Bits() {
			return errors.New("Ipv6 allocation range exhausted")
		}
		b := p.Addr().As16()
		base := new(big.Int).SetBytes(b[:])
		base.Add(base, n).FillBytes(b[:])
		address := netip.AddrFrom16(b).String()
		actual, e := m.network.List(ctx)
		if e != nil {
			return e
		}
		s.Issued = n.String()
		guard := diskState{Version: 1, Prefix: s.Prefix, Interface: s.Interface, Issued: s.Issued}
		for _, name := range []string{"counter.json", "counter.guard.json"} {
			if e = atomicJSON(m.cfg.StateDir, name, guard); e != nil {
				return e
			}
		}
		if _, exists := actual[address]; exists {
			return errors.New("Ipv6 address already exists outside this allocation")
		}
		lease = Lease{Address: address, Operation: operation, CreatedAt: time.Now().UTC()}
		s.Leases[address] = lease
		return atomicJSON(m.cfg.StateDir, "state.json", s)
	})
	if err != nil {
		return Lease{}, err
	}
	if err = m.Ensure(ctx, lease.Address); err != nil {
		return Lease{}, err
	}
	lease.Ready = true
	return lease, nil
}

// Release frees an allocation that never became an account. Addresses are
// issued monotonically and are never handed out twice, so this returns a slot in
// the fixed pool rather than the address itself; the interface keeps the
// address configured, which is harmless. Releasing twice is a no-op so a retry
// after a crash cannot corrupt the lease table.
func (m *Manager) Release(ctx context.Context, address string) error {
	return m.locked(ctx, func(s *diskState) error {
		if _, ok := s.Leases[address]; !ok {
			return nil
		}
		delete(s.Leases, address)
		return atomicJSON(m.cfg.StateDir, "state.json", s)
	})
}

func (m *Manager) Ensure(ctx context.Context, address string) error {
	err := m.locked(ctx, func(s *diskState) error {
		lease, ok := s.Leases[address]
		if !ok {
			return errors.New("Ipv6 address is not owned by this pool")
		}
		actual, e := m.network.List(ctx)
		if e != nil {
			return e
		}
		if _, ok := actual[address]; !ok {
			if e = m.network.Add(ctx, address); e != nil {
				return e
			}
		}
		if e = waitAddress(ctx, m.network, address); e != nil {
			return e
		}
		if !lease.Ready {
			lease.Ready = true
			s.Leases[address] = lease
			return atomicJSON(m.cfg.StateDir, "state.json", s)
		}
		return nil
	})
	SetReady(address, err == nil)
	return err
}

func (m *Manager) Reconcile(ctx context.Context) {
	status := Status{Configured: true, Prefix: m.cfg.Prefix}
	var addresses []string
	err := m.locked(ctx, func(s *diskState) error {
		status.Issued = s.Issued
		for address := range s.Leases {
			addresses = append(addresses, address)
		}
		return nil
	})
	if err == nil {
		actual, listErr := m.network.List(ctx)
		err = listErr
		for _, address := range addresses {
			if listErr != nil {
				SetReady(address, false)
				status.Pending++
				continue
			}
			if a, ok := actual[address]; ok && a.Ready() {
				SetReady(address, true)
				status.Ready++
				continue
			}
			SetReady(address, false)
			if e := m.Ensure(ctx, address); e != nil {
				status.Pending++
				err = e
			} else {
				status.Ready++
			}
		}
	} else {
		// Unknown ownership must never permit fresh connections after state loss.
		p := netip.MustParsePrefix(m.cfg.Prefix)
		sources.Range(func(key, value any) bool {
			a, e := netip.ParseAddr(key.(string))
			if e == nil && p.Contains(a) {
				SetReady(a.String(), false)
			}
			return true
		})
	}
	status.Available = err == nil
	if err != nil {
		status.Error = fmt.Sprint(err)
	}
	m.mu.Lock()
	m.status = status
	m.mu.Unlock()
}

func (m *Manager) Status() Status { m.mu.Lock(); defer m.mu.Unlock(); return m.status }
func (m *Manager) Run(ctx context.Context) {
	m.Reconcile(ctx)
	t := time.NewTicker(5 * time.Second)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
			m.Reconcile(ctx)
		}
	}
}

func (m *Manager) Policy(ctx context.Context) (Policy, error) {
	var policy Policy
	err := m.locked(ctx, func(s *diskState) error { policy = s.Policy; return nil })
	if policy.OpenAITemplate == "" {
		policy.OpenAITemplate = "inherit"
	}
	return policy, err
}

var ErrPolicyConflict = errors.New("Ipv6 settings changed; refresh before saving")

func (m *Manager) SavePolicy(ctx context.Context, policy Policy) (Policy, error) {
	if policy.OpenAITemplate != "inherit" && policy.OpenAITemplate != "direct" && policy.OpenAITemplate != "ipv6" {
		return policy, errors.New("invalid Ipv6 template mode")
	}
	err := m.locked(ctx, func(s *diskState) error {
		if s.Policy.Revision != policy.Revision {
			return ErrPolicyConflict
		}
		policy.Revision++
		s.Policy = policy
		return atomicJSON(m.cfg.StateDir, "state.json", s)
	})
	return policy, err
}
