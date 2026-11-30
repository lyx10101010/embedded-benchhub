package main

import (
	"os"
	"path/filepath"
	"strings"
)

// Environment variables a benchhub sets for the benchhub it restarts into
// after an update. They are removed once read, so the tools benchhub runs
// (J-Link, esptool) do not see them.
const (
	envRestarted = "BENCHHUB_RESTARTED"
	envReconnect = "BENCHHUB_RECONNECT"
)

// restartError ends runServe when benchhub has replaced its program and
// should run it: main does that once everything is closed.
type restartError struct {
	exe       string
	reconnect []string
}

func (e *restartError) Error() string { return "restarting " + e.exe }

// restartEnv is this process's environment for the new program: it
// marks it as a restart and names the devices to connect again.
func restartEnv(reconnect []string) []string {
	var env []string
	for _, kv := range os.Environ() {
		if !strings.HasPrefix(kv, envRestarted+"=") && !strings.HasPrefix(kv, envReconnect+"=") {
			env = append(env, kv)
		}
	}
	return append(env, envRestarted+"=1", envReconnect+"="+strings.Join(reconnect, ","))
}

// takeRestart reads and clears what an updating benchhub passed on: whether
// this start is such a restart, and the devices to connect again.
func takeRestart() (restarted bool, reconnect []string) {
	restarted = os.Getenv(envRestarted) == "1"
	for _, n := range strings.Split(os.Getenv(envReconnect), ",") {
		if n = strings.TrimSpace(n); n != "" {
			reconnect = append(reconnect, n)
		}
	}
	_ = os.Unsetenv(envRestarted)
	_ = os.Unsetenv(envReconnect)
	return restarted, reconnect
}

// selfPath is the program file this process runs from, or "" when it
// cannot replace itself: "go run" builds into a temporary folder.
// It is read at start: after an update the path the system reports for
// this process can point at the renamed old program.
func selfPath() string {
	exe, err := os.Executable()
	if err != nil {
		return ""
	}
	if resolved, err := filepath.EvalSymlinks(exe); err == nil {
		exe = resolved
	}
	if strings.Contains(filepath.Dir(exe), "go-build") {
		return ""
	}
	return exe
}
