//go:build !windows

package main

import (
	"os"
	"syscall"
)

// restart replaces this process with exe, keeping its process ID, so a
// service manager such as systemd sees the same service carry on.
func restart(exe string, reconnect []string) error {
	return syscall.Exec(exe, os.Args, restartEnv(reconnect))
}
