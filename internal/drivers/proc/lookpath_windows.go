//go:build windows

package proc

import (
	"path/filepath"

	"golang.org/x/sys/windows/registry"
)

// systemPath reads the machine's and the user's PATH from the registry,
// where Windows keeps what a new command prompt would get.
func systemPath() []string {
	var dirs []string
	for _, k := range []struct {
		root registry.Key
		path string
	}{
		{registry.LOCAL_MACHINE, `SYSTEM\CurrentControlSet\Control\Session Manager\Environment`},
		{registry.CURRENT_USER, `Environment`},
	} {
		key, err := registry.OpenKey(k.root, k.path, registry.QUERY_VALUE)
		if err != nil {
			continue
		}
		v, _, err := key.GetStringValue("Path")
		_ = key.Close()
		if err != nil {
			continue
		}
		if x, err := registry.ExpandString(v); err == nil {
			v = x
		}
		dirs = append(dirs, filepath.SplitList(v)...)
	}
	return dirs
}
