package proc

import (
	"os/exec"
	"path/filepath"
	"strings"
)

// savedPath lists the folders of the PATH as the system has it saved now,
// which a running program does not see: on Windows, a program inherits
// PATH when it starts, and installing a tool later (pip install esptool)
// changes only the saved one. Replaced in tests.
var savedPath = systemPath

// LookPath finds a program like exec.LookPath. When the program is not on
// benchhub's own PATH, the saved PATH is searched too, so a tool installed
// while benchhub runs is found without restarting it.
func LookPath(name string) (string, error) {
	p, err := exec.LookPath(name)
	if err == nil || strings.ContainsAny(name, `/\`) {
		return p, err
	}
	for _, dir := range savedPath() {
		if dir == "" {
			continue
		}
		if q, err2 := exec.LookPath(filepath.Join(dir, name)); err2 == nil {
			return q, nil
		}
	}
	return p, err
}
