//go:build linux

package smartws

import (
	"log/slog"
	"syscall"
)

func upstreamDialControl(network, _ string, raw syscall.RawConn) error {
	var sockErr error
	if err := raw.Control(func(fd uintptr) {
		sockErr = syscall.SetsockoptInt(int(fd), syscall.IPPROTO_TCP, 0x12, 30000)
	}); err != nil {
		sockErr = err
	}
	if sockErr != nil {
		slog.Warn("smart_ws.tcp_user_timeout_not_set", "network", network, "error", sockErr)
	}
	return nil
}
