package esptool

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestArgs(t *testing.T) {
	c := Config{Port: "COM7"}
	parts := []Part{{File: "boot.bin", Address: 0}, {File: "app.bin", Address: 0x10000}}
	for _, tc := range []struct {
		name  string
		cfg   Config
		parts []Part
		erase bool
		want  string
	}{
		{"defaults", c, parts, false, "--chip auto --port COM7 --baud 460800 --before default_reset --after no_reset write_flash 0x0 boot.bin 0x10000 app.bin"},
		{"chip, speed and erase", Config{Port: "/dev/ttyACM0", Chip: "esp32s3", Baud: 921600}, parts[1:], true,
			"--chip esp32s3 --port /dev/ttyACM0 --baud 921600 --before default_reset --after no_reset write_flash --erase-all 0x10000 app.bin"},
		{"erase only", c, nil, true, "--chip auto --port COM7 --baud 460800 --before default_reset --after no_reset erase_flash"},
	} {
		got, err := tc.cfg.Args(tc.parts, tc.erase)
		if err != nil || strings.Join(got, " ") != tc.want {
			t.Errorf("%s:\n got %s (%v)\nwant %s", tc.name, strings.Join(got, " "), err, tc.want)
		}
	}
	// The chip must be left for benchhub to reset: it does so once the
	// console is open again, so the boot log starts at its first line.
	for name, bad := range map[string]func() ([]string, error){
		"no port":      func() ([]string, error) { return Config{}.Args(parts, false) },
		"nothing":      func() ([]string, error) { return c.Args(nil, false) },
		"file no path": func() ([]string, error) { return c.Args([]Part{{Address: 4}}, false) },
	} {
		if _, err := bad(); err == nil {
			t.Errorf("%s: no error", name)
		}
	}
}

func TestFind(t *testing.T) {
	old := lookPath
	t.Cleanup(func() { lookPath = old })
	lookPath = func(name string) (string, error) {
		if name == "esptool.py" || name == "python3" {
			return "/opt/bin/" + name, nil
		}
		return "", errors.New("not found")
	}
	if got, err := Find(""); err != nil || strings.Join(got, " ") != "/opt/bin/esptool.py" {
		t.Fatalf("from PATH: %v, %v", got, err)
	}
	dir := t.TempDir()
	exe, script := filepath.Join(dir, "esptool"), filepath.Join(dir, "esptool.py")
	for _, f := range []string{exe, script} {
		if err := os.WriteFile(f, nil, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	if got, err := Find(exe); err != nil || len(got) != 1 || got[0] != exe {
		t.Fatalf("configured program: %v, %v", got, err)
	}
	if got, err := Find(script); err != nil || strings.Join(got, " ") != "/opt/bin/python3 "+script {
		t.Fatalf("configured script: %v, %v", got, err)
	}
	if _, err := Find(filepath.Join(dir, "missing")); err == nil {
		t.Fatal("a missing program was accepted")
	}
	lookPath = func(string) (string, error) { return "", errors.New("not found") }
	if _, err := Find(""); !errors.Is(err, ErrNotFound) {
		t.Fatalf("nothing installed: %v", err)
	}
}

func TestCleanKeepsTheLastStateOfRedrawnLines(t *testing.T) {
	in := "Connecting....\r\nWriting at 0x00010000... (50 %)\rWriting at 0x00010000... (100 %)\rWrote 1024 bytes\r\nHash of data verified.\r\n"
	want := "Connecting....\nWrote 1024 bytes\nHash of data verified."
	if got := clean(in); got != want {
		t.Fatalf("got %q", got)
	}
}

// Without a terminal, esptool 5 prints each progress step on a line of
// its own; only the last of a run is worth keeping.
func TestCleanKeepsTheLastProgressLineOfARun(t *testing.T) {
	in := "Compressed 3072 bytes\n" +
		"Writing at 0x00008000 [          ]   0.0% 0/103 bytes...\n" +
		"Writing at 0x00008c00 ==========> 100.0% 103/103 bytes...\n" +
		"Wrote 3072 bytes at 0x00008000\n" +
		"Writing at 0x00800000 [      ]   0.0%\n" +
		"Writing at 0x009b1844 ====== 100.0% 1.04MB/1.04MB [7s]\n" +
		"Wrote 1775684 bytes at 0x00800000\n"
	want := "Compressed 3072 bytes\n" +
		"Writing at 0x00008c00 ==========> 100.0% 103/103 bytes...\n" +
		"Wrote 3072 bytes at 0x00008000\n" +
		"Writing at 0x009b1844 ====== 100.0% 1.04MB/1.04MB [7s]\n" +
		"Wrote 1775684 bytes at 0x00800000"
	if got := clean(in); got != want {
		t.Fatalf("got %q", got)
	}
}

// esptool's hard reset: pulse RTS with DTR released.
func TestReset(t *testing.T) {
	var seen []string
	set := func(dtr, rts *bool) error {
		s := ""
		if dtr != nil {
			s += map[bool]string{true: "DTR", false: "dtr"}[*dtr]
		}
		if rts != nil {
			s += map[bool]string{true: "RTS", false: "rts"}[*rts]
		}
		seen = append(seen, s)
		return nil
	}
	if err := Reset(set); err != nil || strings.Join(seen, ",") != "dtrRTS,dtrrts" {
		t.Fatalf("lines %v, %v", seen, err)
	}
	boom := errors.New("no modem lines")
	if err := Reset(func(_, _ *bool) error { return boom }); !errors.Is(err, boom) {
		t.Fatalf("got %v", err)
	}
}

// esptool 5 renamed its commands and choices and warns about the old
// names on every run; a later version may drop them.
func TestArgsUseTheNamesOfEsptool5(t *testing.T) {
	c := Config{Port: "COM13", Chip: "esp32s3", major: 5}
	got, err := c.Args([]Part{{File: "app.bin", Address: 0x20000}}, true)
	want := "--chip esp32s3 --port COM13 --baud 460800 --before default-reset --after no-reset write-flash --erase-all 0x20000 app.bin"
	if err != nil || strings.Join(got, " ") != want {
		t.Fatalf("got %s (%v)", strings.Join(got, " "), err)
	}
	got, _ = c.Args(nil, true)
	if s := strings.Join(got, " "); !strings.HasSuffix(s, "--after no-reset erase-flash") {
		t.Fatalf("erase: %s", s)
	}
}

func TestMajorVersion(t *testing.T) {
	for out, want := range map[string]int{
		"esptool v5.7.0\n5.7.0\n":    5,
		"esptool.py v4.8.1\n4.8.1\n": 4,
		"esptool v10.0.0":            10,
		"something else":             0,
		"":                           0,
	} {
		if got := majorVersion(out); got != want {
			t.Errorf("%q: got %d, want %d", out, got, want)
		}
	}
}
