package webui

import (
	"os"
	"regexp"
	"strings"
	"testing"
)

// TestPromptPresets checks the prompt presets offered by the web UI with
// Go's regexp engine, which is the one that runs them: they must compile and
// match real prompts at the end of the output, including after output that
// has no trailing newline.
func TestPromptPresets(t *testing.T) {
	src, err := os.ReadFile("static/app.js")
	if err != nil {
		t.Fatal(err)
	}
	block := string(src)
	start := strings.Index(block, "const PROMPTS = {")
	end := strings.Index(block[start:], "};")
	if start < 0 || end < 0 {
		t.Fatal("PROMPTS block not found in app.js")
	}
	presets := map[string]*regexp.Regexp{}
	for _, m := range regexp.MustCompile("(\\w+): String\\.raw`([^`]*)`").FindAllStringSubmatch(block[start:start+end], -1) {
		re, err := regexp.Compile(m[2])
		if err != nil {
			t.Fatalf("preset %s does not compile in Go: %v", m[1], err)
		}
		presets[m[1]] = re
	}
	cases := []struct {
		preset, text string
		want         bool
	}{
		{"auto", "uname -a\nLinux\nroot@OpenWrt:~# ", true},
		{"auto", "printf abc\nabcroot@OpenWrt:~# ", true},
		{"auto", "printenv\nbootdelay=2\nMT7628 # ", true},
		{"auto", "version\nU-Boot 2023.04\n=> ", true},
		{"auto", "user@host:/tmp$ ", true},
		{"auto", "still printing a line\n", false},
		{"linux", "ls\nbin etc\nroot@OpenWrt:/etc/config# ", true},
		{"linux", "MT7628 # ", false},
		{"uboot", "MT7628 # ", true},
		{"uboot", "=> ", true},
		{"uboot", "root@OpenWrt:~# ", false},
	}
	for _, c := range cases {
		re := presets[c.preset]
		if re == nil {
			t.Fatalf("preset %q missing", c.preset)
		}
		if got := re.MatchString(c.text); got != c.want {
			t.Errorf("%s on %q = %v, want %v", c.preset, c.text, got, c.want)
		}
	}
}
