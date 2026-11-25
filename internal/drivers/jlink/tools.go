// Package jlink drives SEGGER J-Link debug probes through the J-Link
// software the user installed: a long-lived J-Link GDB Server per probe for
// run control, memory, registers and the RTT console, and J-Link Commander
// scripts for flashing and erasing. benchhub ships no SEGGER files.
package jlink

import (
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"sort"
)

// Tools are the SEGGER programs benchhub runs.
type Tools struct {
	GDBServer string
	Commander string
}

// ErrNoTools means the J-Link software was not found.
var ErrNoTools = errors.New("SEGGER J-Link software not found: install it from segger.com, or set its folder in the device settings")

func toolNames() (gdb, cmd string) {
	if runtime.GOOS == "windows" {
		return "JLinkGDBServerCL.exe", "JLink.exe"
	}
	return "JLinkGDBServerCLExe", "JLinkExe"
}

// defaultDirs are the usual install folders, newest version last.
func defaultDirs() []string {
	var patterns []string
	switch runtime.GOOS {
	case "windows":
		patterns = []string{`C:\Program Files\SEGGER\JLink*`, `C:\Program Files (x86)\SEGGER\JLink*`}
	case "darwin":
		patterns = []string{"/Applications/SEGGER/JLink*"}
	default:
		patterns = []string{"/opt/SEGGER/JLink*", "/usr/local/SEGGER/JLink*"}
	}
	var dirs []string
	for _, p := range patterns {
		m, _ := filepath.Glob(p)
		sort.Strings(m)
		dirs = append(dirs, m...)
	}
	return dirs
}

// FindTools looks in dir when given, otherwise on PATH and in the usual
// install folders (preferring the newest version).
func FindTools(dir string) (Tools, error) {
	gdb, cmd := toolNames()
	in := func(d string) (Tools, bool) {
		t := Tools{GDBServer: filepath.Join(d, gdb), Commander: filepath.Join(d, cmd)}
		if isFile(t.GDBServer) && isFile(t.Commander) {
			return t, true
		}
		return Tools{}, false
	}
	if dir != "" {
		if t, ok := in(dir); ok {
			return t, nil
		}
		return Tools{}, ErrNoTools
	}
	if g, err := exec.LookPath(gdb); err == nil {
		if c, err := exec.LookPath(cmd); err == nil {
			return Tools{GDBServer: g, Commander: c}, nil
		}
	}
	dirs := defaultDirs()
	for i := len(dirs) - 1; i >= 0; i-- {
		if t, ok := in(dirs[i]); ok {
			return t, nil
		}
	}
	return Tools{}, ErrNoTools
}

func isFile(p string) bool {
	st, err := os.Stat(p)
	return err == nil && !st.IsDir()
}
