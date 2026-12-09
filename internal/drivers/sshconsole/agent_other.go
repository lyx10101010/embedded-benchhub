//go:build !windows

package sshconsole

import (
	"errors"
	"io"
	"net"
	"os"
	"time"
)

// dialAgent connects to the SSH agent that SSH_AUTH_SOCK names.
func dialAgent() (io.ReadWriteCloser, error) {
	sock := os.Getenv("SSH_AUTH_SOCK")
	if sock == "" {
		return nil, errors.New("no SSH agent")
	}
	return net.DialTimeout("unix", sock, 2*time.Second)
}
