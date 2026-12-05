//go:build windows

package mesh

import (
	"syscall"

	"golang.org/x/sys/windows"
)

// discoveryControl sets the options of the discovery socket before it is
// bound: SO_REUSEADDR so that a second benchhub on this machine can
// listen on DiscoveryPort too (Windows has no SO_REUSEPORT), and
// SO_BROADCAST so that announcements may go to broadcast addresses.
func discoveryControl(network, address string, c syscall.RawConn) error {
	var serr error
	err := c.Control(func(fd uintptr) {
		for _, opt := range []int{windows.SO_REUSEADDR, windows.SO_BROADCAST} {
			if serr = windows.SetsockoptInt(windows.Handle(fd), windows.SOL_SOCKET, opt, 1); serr != nil {
				return
			}
		}
	})
	if err != nil {
		return err
	}
	return serr
}
