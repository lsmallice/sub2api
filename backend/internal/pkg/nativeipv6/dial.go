// Package nativeipv6 implements fixed-source IPv6 egress inside the application.
package nativeipv6

import (
	"context"
	"errors"
	"net"
	"net/netip"
	"net/url"
	"sync"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/util/urlvalidator"
)

const Scheme = "ipv6"

var sources sync.Map

// SetReady publishes only addresses verified by the local address controller.
func SetReady(address string, ready bool) {
	if ready {
		sources.Store(address, true)
	} else {
		sources.Delete(address)
	}
}

func IsReady(address string) bool { _, ready := sources.Load(address); return ready }

func ParseSource(u *url.URL) (netip.Addr, error) {
	if u == nil || u.Scheme != Scheme || u.User != nil || u.Port() != "" || u.Path != "" || u.RawQuery != "" || u.Fragment != "" {
		return netip.Addr{}, errors.New("invalid Ipv6 source URL")
	}
	a, err := netip.ParseAddr(u.Hostname())
	if err != nil || !a.Is6() || a.Is4In6() || !a.IsGlobalUnicast() || a.IsPrivate() || a.Zone() != "" {
		return netip.Addr{}, errors.New("Ipv6 requires a public source address")
	}
	return a, nil
}

func Dialer(u *url.URL) (func(context.Context, string, string) (net.Conn, error), error) {
	source, err := ParseSource(u)
	if err != nil {
		return nil, err
	}
	return func(ctx context.Context, network, target string) (net.Conn, error) {
		ctx, cancel := context.WithTimeout(ctx, 10*time.Second)
		defer cancel()
		if network != "tcp" && network != "tcp6" {
			return nil, errors.New("Ipv6 requires TCP over IPv6")
		}
		if _, ready := sources.Load(source.String()); !ready {
			return nil, errors.New("Ipv6 source is not ready on this instance")
		}
		host, port, err := net.SplitHostPort(target)
		if err != nil {
			return nil, errors.New("invalid Ipv6 destination")
		}
		ips, err := net.DefaultResolver.LookupNetIP(ctx, "ip6", host)
		if err != nil || len(ips) == 0 {
			return nil, errors.New("Ipv6 destination has no available AAAA address")
		}
		for _, ip := range ips {
			if !ip.Is6() || ip.Is4In6() || ip.Zone() != "" || !urlvalidator.IsPublicResolvedIP(ip) {
				return nil, errors.New("Ipv6 destination must resolve only to public IPv6 addresses")
			}
		}
		d := net.Dialer{Timeout: 10 * time.Second, KeepAlive: 30 * time.Second, LocalAddr: &net.TCPAddr{IP: net.IP(source.AsSlice())}}
		var last error
		for _, ip := range ips {
			conn, e := d.DialContext(ctx, "tcp6", net.JoinHostPort(ip.String(), port))
			if e == nil {
				return conn, nil
			}
			last = e
			if ctx.Err() != nil {
				return nil, ctx.Err()
			}
		}
		return nil, last
	}, nil
}
