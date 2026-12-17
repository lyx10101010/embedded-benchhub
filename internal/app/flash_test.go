package app

import (
	"errors"
	"testing"
	"time"

	"github.com/lyx10101010/embedded-benchhub/internal/config"
	"github.com/lyx10101010/embedded-benchhub/internal/target"
)

// That esptool was not found is remembered for a while, so a caller
// retrying does not start a search, and Python, each time; once the
// while is over, a tool installed meanwhile is found.
func TestFlasherRemembersAMissingTool(t *testing.T) {
	old := missingFor
	missingFor = 100 * time.Millisecond
	t.Cleanup(func() { missingFor = old })
	looks := 0
	installed := false
	f := &espFlasher{find: func(program, _ string) ([]string, error) {
		if program != "esptool" {
			return []string{program}, nil
		}
		looks++
		if installed {
			return []string{"esptool"}, nil
		}
		return nil, errors.New("esptool not found")
	}}
	for range 5 {
		if f.Ready() == nil {
			t.Fatal("found a missing tool")
		}
	}
	if looks != 1 {
		t.Fatalf("looked %d times", looks)
	}
	// Each program is remembered on its own.
	if err := f.ToolReady("espefuse"); err != nil {
		t.Fatalf("espefuse: %v", err)
	}
	if f.ToolReady("esptool") == nil || looks != 1 {
		t.Fatalf("esptool after espefuse: looked %d times", looks)
	}
	installed = true
	time.Sleep(missingFor + 10*time.Millisecond)
	if err := f.Ready(); err != nil {
		t.Fatalf("after the while: %v", err)
	}
	f.Ready()
	if looks != 3 {
		t.Fatalf("a found tool is looked for each time: looked %d times", looks)
	}
}

// The arguments and file names an agent gives are checked as the
// esptool driver checks them, before the port is touched.
func TestFlasherChecksTheRun(t *testing.T) {
	f := &espFlasher{}
	if got := f.Programs(); len(got) != 2 || got[0] != "esptool" || got[1] != "espefuse" {
		t.Fatalf("programs %v", got)
	}
	if err := f.CheckTool("esptool", []string{"--port", "COM1", "chip_id"}, nil); err == nil {
		t.Fatal("--port accepted")
	}
	if err := f.CheckTool("espefuse", []string{"summary"}, []target.ToolFile{{Name: "../key.bin"}}); err == nil {
		t.Fatal("a path as a file name accepted")
	}
	if err := f.CheckTool("espefuse", []string{"summary"}, []target.ToolFile{{Name: "key.bin"}, {Name: "KEY.bin"}}); err == nil {
		t.Fatal("two files of one name accepted")
	}
	if err := f.CheckTool("espefuse", []string{"burn_key", "BLOCK_KEY0", "key.bin", "XTS_AES_128_KEY"}, []target.ToolFile{{Name: "key.bin"}}); err != nil {
		t.Fatal(err)
	}
}

// A console flashed with esptool keeps its DTR and RTS lines off, since
// they reach the chip's reset and boot pins; other consoles are untouched.
func TestEsptoolConsolesKeepTheirLinesLow(t *testing.T) {
	if !linesLow(config.Console{Flash: &config.Flash{Tool: config.FlashEsptool}}) {
		t.Fatal("an esptool console raises its lines")
	}
	if linesLow(config.Console{}) {
		t.Fatal("a plain console changed")
	}
}
