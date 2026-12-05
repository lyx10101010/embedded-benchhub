//go:build unix && !solaris && !illumos

package mesh

import (
	"syscall"

	"golang.org/x/sys/unix"
)

// discoveryControl sets the options of the discovery socket before it is
// bound: SO_REUSEADDR and SO_REUSEPORT so that a second benchhub on this
// machine can listen on DiscoveryPort too (each gets every broadcast),
// and SO_BROADCAST so that announcements may go to broadcast addresses.
func discoveryControl(network, address string, c syscall.RawConn) error {
	var serr error
	err := c.Control(func(fd uintptr) {
		for _, opt := range []int{unix.SO_REUSEADDR, unix.SO_REUSEPORT, unix.SO_BROADCAST} {
			if serr = unix.SetsockoptInt(int(fd), unix.SOL_SOCKET, opt, 1); serr != nil {
				return
			}
		}
	})
	if err != nil {
		return err
	}
	return serr
}
