//go:build windows

package jlink

import (
	"os"
	"path/filepath"
	"strings"

	"golang.org/x/sys/windows"
	"golang.org/x/sys/windows/registry"
)

// platformRoots are SEGGER folders in Program Files, and the same places
// plus X:\SEGGER and X:\ on every local disk, since tools are often
// installed on D: or E:.
func platformRoots() []string {
	var roots []string
	for _, env := range []string{"ProgramFiles", "ProgramW6432", "ProgramFiles(x86)"} {
		if v := os.Getenv(env); v != "" {
			roots = append(roots, filepath.Join(v, "SEGGER"))
		}
	}
	for _, d := range fixedDrives() {
		roots = append(roots, d+`Program Files\SEGGER`, d+`Program Files (x86)\SEGGER`, d+`SEGGER`, d)
	}
	return roots
}

// fixedDrives lists local disks such as C:\ and D:\. Network, removable and
// optical drives are skipped: they can take long to answer.
func fixedDrives() []string {
	mask, err := windows.GetLogicalDrives()
	if err != nil {
		return []string{`C:\`}
	}
	var out []string
	for i := 0; i < 26; i++ {
		if mask&(1<<uint(i)) == 0 {
			continue
		}
		root := string(rune('A'+i)) + `:\`
		p, err := windows.UTF16PtrFromString(root)
		if err == nil && windows.GetDriveType(p) == windows.DRIVE_FIXED {
			out = append(out, root)
		}
	}
	return out
}

// searchedPlaces describes platformRoots for the "not found" error.
func searchedPlaces() string {
	var drives []string
	for _, d := range fixedDrives() {
		drives = append(drives, strings.TrimSuffix(d, `\`))
	}
	return "on " + strings.Join(drives, ", ") +
		` (in \Program Files\SEGGER, \Program Files (x86)\SEGGER, \SEGGER or \), in the folder its installer registered`
}

// registeredDirs are the folders the J-Link installer recorded, which finds
// installs in other places. The value is not always updated by later
// installs, so FindTools still checks the folder and prefers newer ones.
func registeredDirs() []string {
	var dirs []string
	for _, root := range []registry.Key{registry.CURRENT_USER, registry.LOCAL_MACHINE} {
		k, err := registry.OpenKey(root, `Software\SEGGER\J-Link`, registry.QUERY_VALUE)
		if err != nil {
			continue
		}
		if v, _, err := k.GetStringValue("InstallPath"); err == nil && v != "" {
			dirs = append(dirs, v)
		}
		_ = k.Close()
	}
	return dirs
}
