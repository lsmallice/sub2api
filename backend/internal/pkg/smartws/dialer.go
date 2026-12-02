package smartws

import (
	"net"
	"time"
)

// Ported with the pool from King 1303d031. Only the first hop is probed on
// proxied routes; native IPv6 retains the main site's readiness-aware dialer.
func newUpstreamDialer(timeout time.Duration) *net.Dialer {
	return &net.Dialer{
		Timeout:         timeout,
		KeepAliveConfig: net.KeepAliveConfig{Enable: true, Idle: 15 * time.Second, Interval: 5 * time.Second, Count: 3},
		Control:         upstreamDialControl,
	}
}
