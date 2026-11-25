//go:build windows

package jlink

import (
	"os/exec"
	"syscall"
)

// createNoWindow keeps the SEGGER console programs from opening windows.
const createNoWindow = 0x08000000

func hideWindow(cmd *exec.Cmd) {
	cmd.SysProcAttr = &syscall.SysProcAttr{HideWindow: true, CreationFlags: createNoWindow}
}

// interrupt stops a program; Windows has no SIGINT for other processes.
func interrupt(cmd *exec.Cmd) {
	if cmd.Process != nil {
		_ = cmd.Process.Kill()
	}
}
