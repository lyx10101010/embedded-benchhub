// Command notices writes THIRD-PARTY-NOTICES.md: the license of every
// module compiled into a released benchhub, on any platform the release
// builds, and of the vendored web code. With -check it only compares the
// file with what it would write and fails when they differ, so a new or
// updated dependency cannot ship without its notice.
//
//	go run ./scripts/notices          # rewrite THIRD-PARTY-NOTICES.md
//	go run ./scripts/notices -check   # make check
package main

import (
	"bytes"
	"encoding/json"
	"flag"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
)

// platforms are the release builds (scripts/package.sh, the release
// workflow) and the cgo setting each is built with.
var platforms = []struct{ goos, goarch, cgo string }{
	{"linux", "amd64", "0"}, {"linux", "arm64", "0"},
	{"windows", "amd64", "0"}, {"windows", "arm64", "0"},
	{"darwin", "amd64", "1"}, {"darwin", "arm64", "1"},
}

// licenseFiles are the files of a module that carry its license terms,
// in the order they are printed.
var licenseFiles = regexp.MustCompile(`(?i)^(licen[cs]e|copying|notice|patents)(\.(txt|md))?$`)

// vendored is the web code under internal/webui/static/vendor: name, the
// variable of scripts/update-web-vendor.sh that holds its version, source
// and license file.
var vendored = []struct{ name, versionVar, source, file string }{
	{"@xterm/xterm", "XTERM_VERSION", "https://github.com/xtermjs/xterm.js", "LICENSE.xterm"},
	{"@xterm/addon-fit", "FIT_VERSION", "https://github.com/xtermjs/xterm.js", "LICENSE.addon-fit"},
	{"@xterm/addon-search", "SEARCH_VERSION", "https://github.com/xtermjs/xterm.js", "LICENSE.addon-search"},
	{"Symbols Nerd Font Mono", "SYMBOLS_VERSION", "https://github.com/ryanoasis/nerd-fonts", "LICENSE.symbols"},
}

// vendorVersion reads the version scripts/update-web-vendor.sh vendors
// by default, from its line NAME=${1:-VERSION}.
func vendorVersion(script, name string) (string, error) {
	m := regexp.MustCompile(`(?m)^` + name + `=\$\{[0-9]:-([^}]+)\}`).FindStringSubmatch(script)
	if m == nil {
		return "", fmt.Errorf("scripts/update-web-vendor.sh sets no %s", name)
	}
	return m[1], nil
}

const out = "THIRD-PARTY-NOTICES.md"

// goLicense is the LICENSE file of the Go distribution (BSD-3-Clause), as
// of Go 1.25. It is kept here rather than read from the local toolchain,
// whose copy may differ in wording from one Go version to the next: the
// check would then fail for whoever builds with another Go. Update it if
// Go's license itself changes.
const goLicense = `Copyright 2009 The Go Authors.

Redistribution and use in source and binary forms, with or without
modification, are permitted provided that the following conditions are
met:

   * Redistributions of source code must retain the above copyright
notice, this list of conditions and the following disclaimer.
   * Redistributions in binary form must reproduce the above
copyright notice, this list of conditions and the following disclaimer
in the documentation and/or other materials provided with the
distribution.
   * Neither the name of Google LLC nor the names of its
contributors may be used to endorse or promote products derived from
this software without specific prior written permission.

THIS SOFTWARE IS PROVIDED BY THE COPYRIGHT HOLDERS AND CONTRIBUTORS
"AS IS" AND ANY EXPRESS OR IMPLIED WARRANTIES, INCLUDING, BUT NOT
LIMITED TO, THE IMPLIED WARRANTIES OF MERCHANTABILITY AND FITNESS FOR
A PARTICULAR PURPOSE ARE DISCLAIMED. IN NO EVENT SHALL THE COPYRIGHT
OWNER OR CONTRIBUTORS BE LIABLE FOR ANY DIRECT, INDIRECT, INCIDENTAL,
SPECIAL, EXEMPLARY, OR CONSEQUENTIAL DAMAGES (INCLUDING, BUT NOT
LIMITED TO, PROCUREMENT OF SUBSTITUTE GOODS OR SERVICES; LOSS OF USE,
DATA, OR PROFITS; OR BUSINESS INTERRUPTION) HOWEVER CAUSED AND ON ANY
THEORY OF LIABILITY, WHETHER IN CONTRACT, STRICT LIABILITY, OR TORT
(INCLUDING NEGLIGENCE OR OTHERWISE) ARISING IN ANY WAY OUT OF THE USE
OF THIS SOFTWARE, EVEN IF ADVISED OF THE POSSIBILITY OF SUCH DAMAGE.
`

func main() {
	check := flag.Bool("check", false, "fail when "+out+" is not what this command writes")
	flag.Parse()
	text, err := notices()
	if err != nil {
		fmt.Fprintln(os.Stderr, "notices:", err)
		os.Exit(1)
	}
	if *check {
		have, err := os.ReadFile(out)
		if err != nil || !bytes.Equal(have, text) {
			fmt.Fprintf(os.Stderr, "notices: %s is out of date; run make notices and commit it\n", out)
			os.Exit(1)
		}
		return
	}
	if err := os.WriteFile(out, text, 0o644); err != nil {
		fmt.Fprintln(os.Stderr, "notices:", err)
		os.Exit(1)
	}
}

type module struct{ path, version string }

// modules lists the modules compiled into benchhub on any release
// platform.
func modules() ([]module, error) {
	seen := map[module]bool{}
	for _, p := range platforms {
		cmd := exec.Command("go", "list", "-deps", "-f", "{{with .Module}}{{if not .Main}}{{.Path}} {{.Version}}{{end}}{{end}}", "./cmd/benchhub")
		cmd.Env = append(os.Environ(), "GOOS="+p.goos, "GOARCH="+p.goarch, "CGO_ENABLED="+p.cgo)
		cmd.Stderr = os.Stderr
		b, err := cmd.Output()
		if err != nil {
			return nil, fmt.Errorf("go list for %s/%s: %w", p.goos, p.goarch, err)
		}
		for _, line := range strings.Split(strings.TrimSpace(string(b)), "\n") {
			if path, version, ok := strings.Cut(line, " "); ok {
				seen[module{path, version}] = true
			}
		}
	}
	list := make([]module, 0, len(seen))
	for m := range seen {
		list = append(list, m)
	}
	sort.Slice(list, func(i, j int) bool { return list[i].path < list[j].path })
	return list, nil
}

// dir returns the module cache directory of m, downloading it if needed.
func dir(m module) (string, error) {
	b, err := exec.Command("go", "mod", "download", "-json", m.path+"@"+m.version).Output()
	if err != nil {
		return "", fmt.Errorf("go mod download %s@%s: %w", m.path, m.version, err)
	}
	var info struct{ Dir string }
	if err := json.Unmarshal(b, &info); err != nil || info.Dir == "" {
		return "", fmt.Errorf("go mod download %s@%s: no directory", m.path, m.version)
	}
	return info.Dir, nil
}

// kinds names the licenses text t holds, as far as a few phrases tell.
// A file may hold several, as yaml.v3's holds MIT and Apache-2.0.
func kinds(t string) []string {
	var out []string
	if strings.Contains(t, "Mozilla Public License") && strings.Contains(t, "2.0") {
		out = append(out, "MPL-2.0")
	}
	if strings.Contains(t, "Apache License") && strings.Contains(t, "Version 2.0") {
		out = append(out, "Apache-2.0")
	}
	if strings.Contains(t, "Permission is hereby granted, free of charge") {
		out = append(out, "MIT")
	}
	if strings.Contains(t, "Redistribution and use in source and binary forms") {
		if strings.Contains(strings.ToLower(t), "neither the name") {
			out = append(out, "BSD-3-Clause")
		} else {
			out = append(out, "BSD-2-Clause")
		}
	}
	if strings.Contains(t, "Permission to use, copy, modify, and") && strings.Contains(t, "distribute this software for any") {
		out = append(out, "ISC")
	}
	return out
}

// source is where m's code can be read.
func source(m module) string {
	return "https://pkg.go.dev/" + m.path + "@" + m.version
}

func notices() ([]byte, error) {
	mods, err := modules()
	if err != nil {
		return nil, err
	}
	var b strings.Builder
	b.WriteString("# Third-party notices\n\n")
	b.WriteString("benchhub is released under the MIT License (see `LICENSE`). The benchhub program includes the following third-party software, each under its own license. It is used unmodified and compiled into the program (the web terminal is served by it); the source code of each version is available at the address given.\n\n")
	b.WriteString("This file is written by `make notices` (`scripts/notices`) from the modules a release build compiles in; `make check` fails when it is out of date.\n")

	section := func(name, version, src string, texts []string) {
		names := []string{}
		for _, t := range texts {
			for _, k := range kinds(t) {
				if !contains(names, k) {
					names = append(names, k)
				}
			}
		}
		if len(names) == 0 {
			names = []string{"see the license text"}
		}
		fmt.Fprintf(&b, "\n## %s\n\n- Version: %s\n- Source: %s\n- License: %s\n", name, version, src, strings.Join(names, ", "))
		for _, t := range texts {
			fmt.Fprintf(&b, "\n```text\n%s\n```\n", strings.TrimRight(strings.ReplaceAll(t, "\r\n", "\n"), "\n"))
		}
	}

	section("Go standard library and runtime", "the Go release benchhub is built with", "https://go.dev/", []string{goLicense})

	for _, m := range mods {
		d, err := dir(m)
		if err != nil {
			return nil, err
		}
		entries, err := os.ReadDir(d)
		if err != nil {
			return nil, err
		}
		var texts []string
		for _, e := range entries {
			if e.Type().IsRegular() && licenseFiles.MatchString(e.Name()) {
				t, err := os.ReadFile(filepath.Join(d, e.Name()))
				if err != nil {
					return nil, err
				}
				texts = append(texts, string(t))
			}
		}
		if len(texts) == 0 {
			return nil, fmt.Errorf("%s@%s has no license file; add its notice by hand to this command", m.path, m.version)
		}
		section(m.path, m.version, source(m), texts)
	}

	script, err := os.ReadFile("scripts/update-web-vendor.sh")
	if err != nil {
		return nil, err
	}
	for _, v := range vendored {
		version, err := vendorVersion(string(script), v.versionVar)
		if err != nil {
			return nil, err
		}
		t, err := os.ReadFile(filepath.Join("internal/webui/static/vendor", v.file))
		if err != nil {
			return nil, err
		}
		section(v.name+" (web terminal)", version, v.source, []string{string(t)})
	}
	return []byte(b.String()), nil
}

func contains(list []string, s string) bool {
	for _, x := range list {
		if x == s {
			return true
		}
	}
	return false
}
