package nativeipv6

import (
	"context"
	"encoding/json"
	"errors"
	"net/netip"
	"os/exec"
	"time"
)

type AddressInfo struct {
	Local     string   `json:"local"`
	PrefixLen int      `json:"prefixlen"`
	Flags     []string `json:"flags"`
	Tentative bool     `json:"tentative"`
	DADFailed bool     `json:"dadfailed"`
}

type Network interface {
	List(context.Context) (map[string]AddressInfo, error)
	Add(context.Context, string) error
}

type LinuxNetwork struct{ Interface string }

func (n LinuxNetwork) List(ctx context.Context) (map[string]AddressInfo, error) {
	b, err := exec.CommandContext(ctx, "ip", "-j", "-6", "address", "show", "dev", n.Interface).Output()
	if err != nil {
		return nil, errors.New("cannot inspect Ipv6 interface")
	}
	var devices []struct {
		Addresses []AddressInfo `json:"addr_info"`
	}
	if err = json.Unmarshal(b, &devices); err != nil {
		return nil, err
	}
	out := map[string]AddressInfo{}
	for _, d := range devices {
		for _, a := range d.Addresses {
			ip, e := netip.ParseAddr(a.Local)
			if e == nil {
				out[ip.String()] = a
			}
		}
	}
	return out, nil
}

func (a AddressInfo) Ready() bool {
	if a.Tentative || a.DADFailed || a.PrefixLen != 128 {
		return false
	}
	for _, flag := range a.Flags {
		if flag == "tentative" || flag == "dadfailed" {
			return false
		}
	}
	return true
}

func (n LinuxNetwork) Add(ctx context.Context, address string) error {
	if _, err := exec.CommandContext(ctx, "ip", "-6", "address", "add", address+"/128", "dev", n.Interface, "preferred_lft", "0", "valid_lft", "forever").CombinedOutput(); err != nil {
		return errors.New("cannot bind Ipv6 address; check host networking and NET_ADMIN")
	}
	return nil
}

func waitAddress(ctx context.Context, network Network, address string) error {
	ctx, cancel := context.WithTimeout(ctx, 6*time.Second)
	defer cancel()
	ticker := time.NewTicker(100 * time.Millisecond)
	defer ticker.Stop()
	for {
		actual, err := network.List(ctx)
		if err != nil {
			return err
		}
		if a, ok := actual[address]; ok && a.Ready() {
			return nil
		}
		select {
		case <-ctx.Done():
			return errors.New("Ipv6 duplicate address detection did not complete")
		case <-ticker.C:
		}
	}
}
