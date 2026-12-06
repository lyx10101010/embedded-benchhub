//go:build !windows

package proc

// systemPath is empty: elsewhere a program found later is on PATH for a
// new shell only, and benchhub is usually started by a service manager
// whose PATH does not change.
func systemPath() []string { return nil }
