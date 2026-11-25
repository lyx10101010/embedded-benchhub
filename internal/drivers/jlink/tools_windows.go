//go:build windows

package jlink

import "golang.org/x/sys/windows/registry"

// registeredDirs are the folders the J-Link installer recorded, which finds
// installs outside Program Files. The value is not always updated by later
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
