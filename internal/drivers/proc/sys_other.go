//go:build !windows

package proc

import (
	"os"
	"os/exec"
)

// HideWindow keeps a console program from opening a window.
func HideWindow(*exec.Cmd) {}

// Interrupt asks a program to exit cleanly, as Ctrl-C would.
func Interrupt(cmd *exec.Cmd) {
	if cmd.Process != nil {
		_ = cmd.Process.Signal(os.Interrupt)
	}
}

func endWithUs(*exec.Cmd) {}
