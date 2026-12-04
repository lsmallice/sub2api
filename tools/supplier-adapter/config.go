package main

import (
	"errors"
	"fmt"
	"net/url"
	"sort"
	"strings"
)

// vendorConfig is one upstream account vendor. Base already points at the
// developer API root, e.g. https://pro.llmrefund.com/api/customer/developer/v1.
type vendorConfig struct {
	Name string
	Base string
	Key  string
	// HeldPath is optional. When set, the vendor's account endpoint is queried
	// to fill the catalog "reserved" field, which supplier-v1 requires.
	HeldPath string
}

type config struct {
	// Listens holds every address the process serves on. Running the same
	// handler on two loopback ports lets each supplier connection have a
	// distinct origin, and sub2api keys its shared budget wallet by origin.
	Listens []string
	Token   string
	Vendors map[string]*vendorConfig
}

func (c *config) VendorNames() []string {
	names := make([]string, 0, len(c.Vendors))
	for name := range c.Vendors {
		names = append(names, name)
	}
	sort.Strings(names)
	return names
}

// loadConfig reads configuration from the environment. Only documented keys
// are consulted; anything else is ignored so a shared environment cannot
// silently reconfigure the adapter.
func loadConfig(getenv func(string) string) (*config, error) {
	cfg := &config{
		Token:   strings.TrimSpace(getenv("ADAPTER_TOKEN")),
		Vendors: map[string]*vendorConfig{},
	}
	cfg.Listens = splitList(getenv("ADAPTER_LISTEN"))
	if len(cfg.Listens) == 0 {
		cfg.Listens = []string{"127.0.0.1:18208"}
	}
	if len(cfg.Token) > 0 && len(cfg.Token) < 8 {
		return nil, errors.New("ADAPTER_TOKEN must be at least 8 characters or empty")
	}

	names := splitList(getenv("ADAPTER_VENDORS"))
	if len(names) == 0 {
		return nil, errors.New("ADAPTER_VENDORS is required, e.g. 1208,558669")
	}
	for _, name := range names {
		if !validName(name) {
			return nil, fmt.Errorf("invalid vendor name %q", name)
		}
		prefix := "VENDOR_" + envKey(name) + "_"
		base := strings.TrimRight(strings.TrimSpace(getenv(prefix+"BASE")), "/")
		key := strings.TrimSpace(getenv(prefix + "KEY"))
		if base == "" {
			return nil, fmt.Errorf("%sBASE is required", prefix)
		}
		// A missing key keeps the process running so the rest of the wiring can
		// be finished first; requests for this vendor answer 503 until the key
		// is filled in and the service restarted.
		parsed, err := url.Parse(base)
		if err != nil || (parsed.Scheme != "https" && parsed.Scheme != "http") || parsed.Host == "" || parsed.User != nil || parsed.RawQuery != "" || parsed.Fragment != "" {
			return nil, fmt.Errorf("%sBASE must be an absolute http(s) URL without credentials or query", prefix)
		}
		held := strings.TrimSpace(getenv(prefix + "HELD_PATH"))
		if held != "" && !strings.HasPrefix(held, "/") {
			return nil, fmt.Errorf("%sHELD_PATH must start with /", prefix)
		}
		cfg.Vendors[name] = &vendorConfig{Name: name, Base: base, Key: key, HeldPath: held}
	}
	return cfg, nil
}

func splitList(raw string) []string {
	var out []string
	for _, part := range strings.Split(raw, ",") {
		if part = strings.TrimSpace(part); part != "" {
			out = append(out, part)
		}
	}
	return out
}

func validName(name string) bool {
	if len(name) == 0 || len(name) > 40 {
		return false
	}
	for _, r := range name {
		if !(r >= 'a' && r <= 'z') && !(r >= 'A' && r <= 'Z') && !(r >= '0' && r <= '9') && r != '-' && r != '_' {
			return false
		}
	}
	return true
}

// envKey turns a vendor name into an environment variable segment.
func envKey(name string) string {
	upper := strings.ToUpper(name)
	return strings.Map(func(r rune) rune {
		if (r >= 'A' && r <= 'Z') || (r >= '0' && r <= '9') {
			return r
		}
		return '_'
	}, upper)
}
