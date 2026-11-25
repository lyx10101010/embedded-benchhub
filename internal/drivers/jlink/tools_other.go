//go:build !windows

package jlink

// registeredDirs is empty: only the Windows installer records its folder.
func registeredDirs() []string { return nil }
