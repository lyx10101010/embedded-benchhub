// Package jlink drives SEGGER J-Link debug probes through the J-Link
// software the user installed: a long-lived J-Link GDB Server per probe for
// run control, memory, registers and the RTT console, and J-Link Commander
// scripts for flashing and erasing. benchhub ships no SEGGER files.
package jlink

import (
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
	"sort"
	"strconv"
	"strings"
)

// Tools are the SEGGER programs benchhub runs.
type Tools struct {
	GDBServer string
	Commander string
}

// Dir is the folder the programs are in.
func (t Tools) Dir() string { return filepath.Dir(t.GDBServer) }

// ErrNoTools means the J-Link software was not found.
var ErrNoTools = errors.New("SEGGER J-Link software not found")

func toolNames() (gdb, cmd string) {
	if runtime.GOOS == "windows" {
		return "JLinkGDBServerCL.exe", "JLink.exe"
	}
	return "JLinkGDBServerCLExe", "JLinkExe"
}

// installRoots are the folders the SEGGER installer puts JLink* folders in.
func installRoots() []string {
	var roots []string
	switch runtime.GOOS {
	case "windows":
		for _, env := range []string{"ProgramFiles", "ProgramW6432", "ProgramFiles(x86)"} {
			if v := os.Getenv(env); v != "" {
				roots = append(roots, filepath.Join(v, "SEGGER"))
			}
		}
		roots = append(roots, `C:\Program Files\SEGGER`, `C:\Program Files (x86)\SEGGER`)
	case "darwin":
		roots = []string{"/Applications/SEGGER"}
	default:
		roots = []string{"/opt/SEGGER", "/usr/local/SEGGER"}
	}
	return dedupe(roots)
}

// candidates are the J-Link folders under roots plus extra ones, newest
// version first.
func candidates(roots, extra []string) []string {
	dirs := append([]string(nil), extra...)
	for _, r := range roots {
		m, _ := filepath.Glob(filepath.Join(r, "JLink*"))
		dirs = append(dirs, m...)
	}
	dirs = dedupe(dirs)
	sort.SliceStable(dirs, func(i, j int) bool {
		return version(filepath.Base(dirs[i])) > version(filepath.Base(dirs[j]))
	})
	return dirs
}

var versionRE = regexp.MustCompile(`(?i)v(\d+)(?:\.(\d+))?([a-z]?)$`)

// version turns a folder name such as JLink_V858, JLink_V794e or
// JLink_V8.58 into a number that sorts by release; 0 when it has none.
func version(name string) int {
	m := versionRE.FindStringSubmatch(name)
	if m == nil {
		return 0
	}
	n, _ := strconv.Atoi(m[1])
	if m[2] != "" {
		minor, _ := strconv.Atoi(m[2])
		n = n*100 + minor
	}
	n *= 27
	if m[3] != "" {
		n += int(strings.ToLower(m[3])[0]-'a') + 1
	}
	return n
}

func dedupe(dirs []string) []string {
	seen := map[string]bool{}
	var out []string
	for _, d := range dirs {
		key := filepath.Clean(d)
		if runtime.GOOS == "windows" {
			key = strings.ToLower(key)
		}
		if !seen[key] {
			seen[key] = true
			out = append(out, filepath.Clean(d))
		}
	}
	return out
}

// FindTools looks in dir when given (the J-Link folder itself, or a folder
// holding JLink* folders). Otherwise it takes the newest J-Link in the usual
// install folders or the one the installer registered, then PATH.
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
		for _, d := range append([]string{dir}, candidates([]string{dir}, nil)...) {
			if t, ok := in(d); ok {
				return t, nil
			}
		}
		return Tools{}, fmt.Errorf("%w in %s, the folder set for this device: it must hold %s and %s", ErrNoTools, dir, gdb, cmd)
	}
	for _, d := range candidates(installRoots(), registeredDirs()) {
		if t, ok := in(d); ok {
			return t, nil
		}
	}
	if g, err := exec.LookPath(gdb); err == nil {
		if c, err := exec.LookPath(cmd); err == nil {
			return Tools{GDBServer: g, Commander: c}, nil
		}
	}
	return Tools{}, fmt.Errorf("%w in %s or on PATH: install the J-Link Software and Documentation Pack from segger.com, or set its folder in the device settings",
		ErrNoTools, strings.Join(installRoots(), ", "))
}

func isFile(p string) bool {
	st, err := os.Stat(p)
	return err == nil && !st.IsDir()
}
