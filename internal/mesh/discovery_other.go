//go:build !(unix || windows) || solaris || illumos

package mesh

import "syscall"

// discoveryControl leaves the discovery socket as it is where benchhub
// knows no way to share its port: a second benchhub on this machine
// then cannot open it, and says so once.
func discoveryControl(network, address string, c syscall.RawConn) error { return nil }
