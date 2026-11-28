//go:build windows

package proc

import (
	"os/exec"
	"syscall"
)

// createNoWindow keeps console programs from opening windows.
const createNoWindow = 0x08000000

// HideWindow keeps a console program from opening a window.
func HideWindow(cmd *exec.Cmd) {
	cmd.SysProcAttr = &syscall.SysProcAttr{HideWindow: true, CreationFlags: createNoWindow}
}

// Interrupt stops a program; Windows has no SIGINT for other processes.
func Interrupt(cmd *exec.Cmd) {
	if cmd.Process != nil {
		_ = cmd.Process.Kill()
	}
}
