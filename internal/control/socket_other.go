//go:build !linux

package control

import "net"

// The gateway runs on Linux. Portable tests use filesystem permissions.
func panelListener(ln *net.UnixListener, _ string) net.Listener {
	return ln
}
