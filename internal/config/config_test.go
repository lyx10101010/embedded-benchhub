package config

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestStarterLoads(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "benchhub.yaml")
	if err := WriteStarter(path, "/dev/ttyUSB0"); err != nil {
		t.Fatal(err)
	}
	if err := WriteStarter(path, ""); err == nil {
		t.Fatal("WriteStarter overwrote an existing file")
	}
	c, err := Load(path)
	if err != nil {
		t.Fatal(err)
	}
	if c.Listen != "127.0.0.1:7300" || len(c.Tokens) != 3 || c.Targets[0].Consoles[0].Port != "/dev/ttyUSB0" {
		t.Fatalf("unexpected config %+v", c)
	}
	if c.LogDir != filepath.Join(dir, "logs") {
		t.Fatalf("log dir = %q", c.LogDir)
	}
	if c.Targets[0].Consoles[0].Newline != `\r` {
		t.Fatalf("newline default = %q", c.Targets[0].Consoles[0].Newline)
	}
	if !strings.HasPrefix(c.Tokens[0].Secret, "bh_") || c.Tokens[0].Secret == c.Tokens[1].Secret {
		t.Fatal("secrets are not fresh")
	}
}

func TestValidation(t *testing.T) {
	cases := map[string]string{
		"no tokens":      "targets: [{name: a, consoles: [{port: x}]}]",
		"bad role":       "tokens: [{name: a, role: root, secret: 0123456789abcdef}]\ntargets: [{name: a, consoles: [{port: x}]}]",
		"short secret":   "tokens: [{name: a, role: agent, secret: short}]\ntargets: [{name: a, consoles: [{port: x}]}]",
		"no targets":     "tokens: [{name: a, role: agent, secret: 0123456789abcdef}]",
		"bad prompt":     "tokens: [{name: a, role: agent, secret: 0123456789abcdef}]\ntargets: [{name: a, consoles: [{port: x, prompt: '('}]}]",
		"unknown driver": "tokens: [{name: a, role: agent, secret: 0123456789abcdef}]\ntargets: [{name: a, consoles: [{port: x, driver: jlink}]}]",
		"unknown field":  "tokens: [{name: a, role: agent, secret: 0123456789abcdef}]\ntargets: [{name: a, consoles: [{port: x, speed: 9}]}]",
		"dup secret":     "tokens: [{name: a, role: agent, secret: 0123456789abcdef}, {name: b, role: human, secret: 0123456789abcdef}]\ntargets: [{name: a, consoles: [{port: x}]}]",
	}
	for name, body := range cases {
		path := filepath.Join(t.TempDir(), "c.yaml")
		if err := os.WriteFile(path, []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
		if _, err := Load(path); err == nil {
			t.Errorf("%s: expected an error", name)
		}
	}
}

// TestExamplesParse keeps the example configurations valid. Placeholder
// secrets are long enough to pass validation on purpose.
func TestExamplesParse(t *testing.T) {
	paths, err := filepath.Glob("../../examples/targets/*.yaml")
	if err != nil || len(paths) == 0 {
		t.Fatalf("no examples found: %v", err)
	}
	for _, p := range paths {
		if _, err := Load(p); err != nil {
			t.Errorf("%s: %v", p, err)
		}
	}
}
