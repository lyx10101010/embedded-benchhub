package main

import (
	"os"
	"os/exec"
	"syscall"

	"golang.org/x/sys/windows"
)

var procGetConsoleWindow = kernel32.NewProc("GetConsoleWindow")

// restart starts exe with the same arguments and ends this process;
// Windows cannot replace a running process in place. A benchhub that gave
// its console window up for the tray icon starts the new one without a
// window; one running in a command prompt hands it that prompt.
func restart(exe string, reconnect []string) error {
	cmd := exec.Command(exe, os.Args[1:]...)
	cmd.Env = restartEnv(reconnect)
	if w, _, _ := procGetConsoleWindow.Call(); w != 0 {
		cmd.Stdin, cmd.Stdout, cmd.Stderr = os.Stdin, os.Stdout, os.Stderr
	} else {
		cmd.SysProcAttr = &syscall.SysProcAttr{CreationFlags: windows.CREATE_NO_WINDOW}
	}
	if err := cmd.Start(); err != nil {
		return err
	}
	os.Exit(0)
	return nil
}
