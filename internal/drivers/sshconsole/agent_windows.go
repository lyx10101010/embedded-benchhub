//go:build windows

package sshconsole

import (
	"io"
	"net"
	"os"
	"time"
)

// agentPipe is the named pipe of Windows' own OpenSSH agent service
// (ssh-agent), which ssh.exe uses.
const agentPipe = `\\.\pipe\openssh-ssh-agent`

// dialAgent connects to the SSH agent: the socket SSH_AUTH_SOCK names
// when it is one Windows can open, otherwise the OpenSSH agent's pipe.
func dialAgent() (io.ReadWriteCloser, error) {
	if sock := os.Getenv("SSH_AUTH_SOCK"); sock != "" {
		if c, err := net.DialTimeout("unix", sock, 2*time.Second); err == nil {
			return c, nil
		}
	}
	return os.OpenFile(agentPipe, os.O_RDWR, 0)
}
