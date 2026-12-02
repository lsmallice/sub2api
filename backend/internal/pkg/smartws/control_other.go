//go:build !linux

package smartws

import "syscall"

var upstreamDialControl func(network, address string, c syscall.RawConn) error
