package service

import (
	"net"
	"net/netip"
	"net/url"
	"strconv"

	"github.com/Wei-Shaw/sub2api/internal/util/urlvalidator"
)

// Private exceptions use literal IP origins so DNS changes cannot expand their scope.
func accountTestPrivateOrigin(raw string, originOnly bool) string {
	normalized, err := urlvalidator.ValidateURLFormat(raw, true)
	if err != nil {
		return ""
	}
	u, err := url.Parse(normalized)
	if err != nil || u.User != nil || u.RawQuery != "" || u.ForceQuery || u.Fragment != "" ||
		(originOnly && u.Path != "" && u.Path != "/") {
		return ""
	}
	ip, err := netip.ParseAddr(u.Hostname())
	if err != nil || ip.Zone() != "" {
		return ""
	}
	ip = ip.Unmap()
	if !ip.IsPrivate() && !ip.IsLoopback() {
		return ""
	}
	port := u.Port()
	if port == "" {
		port = "443"
		if u.Scheme == "http" {
			port = "80"
		}
	}
	n, _ := strconv.Atoi(port) // ValidateURLFormat already checked the port range.
	return u.Scheme + "://" + net.JoinHostPort(ip.String(), strconv.Itoa(n))
}

func (s *AccountTestService) accountTestPrivateOriginAllowed(raw string) bool {
	if s == nil || s.cfg == nil {
		return false
	}
	origin := accountTestPrivateOrigin(raw, false)
	if origin == "" {
		return false
	}
	for _, allowed := range s.cfg.Security.URLAllowlist.AccountTestPrivateOrigins {
		if accountTestPrivateOrigin(allowed, true) == origin {
			return true
		}
	}
	return false
}

func (s *AccountTestService) validateOpenAIAccountTestBaseURL(raw string) (string, error) {
	if s.accountTestPrivateOriginAllowed(raw) {
		return urlvalidator.ValidateURLFormat(raw, s.cfg.Security.URLAllowlist.AllowInsecureHTTP)
	}
	return s.validateUpstreamBaseURL(raw)
}

func (s *AccountTestService) validateOpenAIAccountTestBaseURLForAccount(account *Account, raw string) (string, error) {
	if account != nil && account.SubsiteID != nil {
		return s.validateUpstreamBaseURLForAccount(account, raw)
	}
	return s.validateOpenAIAccountTestBaseURL(raw)
}
