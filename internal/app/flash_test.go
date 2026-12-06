package app

import (
	"errors"
	"testing"
	"time"

	"github.com/lyx10101010/embedded-benchhub/internal/config"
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
	f := &espFlasher{find: func(string) ([]string, error) {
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
