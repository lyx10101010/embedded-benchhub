//go:build !windows

package jlink

import (
	"runtime"
	"strings"
)

func platformRoots() []string {
	if runtime.GOOS == "darwin" {
		return []string{"/Applications/SEGGER"}
	}
	return []string{"/opt/SEGGER", "/usr/local/SEGGER"}
}

func searchedPlaces() string { return "in " + strings.Join(installRoots(), ", ") }

// registeredDirs is empty: only the Windows installer records its folder.
func registeredDirs() []string { return nil }
