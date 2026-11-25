//go:build !windows

package jlink

import (
	"os"
	"os/exec"
)

func hideWindow(*exec.Cmd) {}

// interrupt asks a program to exit cleanly, as Ctrl-C would.
func interrupt(cmd *exec.Cmd) {
	if cmd.Process != nil {
		_ = cmd.Process.Signal(os.Interrupt)
	}
}
