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
// benchhub's own PATH, the absolute folders of the saved PATH are searched
// too, so a tool installed while benchhub runs is found without
// restarting it.
func LookPath(name string) (string, error) {
	p, err := exec.LookPath(name)
	if err == nil || strings.ContainsAny(name, `/\`) {
		return p, err
	}
	for _, dir := range savedPath() {
		// As exec.LookPath does: a relative folder would find a tool in
		// benchhub's working directory, and one with % left is a
		// variable that did not expand.
		if !filepath.IsAbs(dir) || strings.Contains(dir, "%") {
			continue
		}
		if q, err2 := exec.LookPath(filepath.Join(dir, name)); err2 == nil {
			return q, nil
		}
	}
	return p, err
}
