//go:build !windows

package app

import (
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/lyx10101010/embedded-benchhub/internal/fakedev"
)

// A serial flash runs to completion when a person takes control. Until it
// is done, nothing may close, reopen or hand over its port: not a
// disconnect, not a sibling profile of the same port connected with
// take_over, and not editing or removing the device. Each would put a
// console on the port under esptool.
func TestNothingTakesThePortDuringASerialFlash(t *testing.T) {
	setup, _ := withEsptool(t)
	t.Setenv(fakedev.EnvEsptoolWait, "1500ms")
	b := newBench(t, setup)
	if code, got := b.admin("POST", "/api/v1/admin/targets", map[string]any{"name": "board-02", "access": benchAccess,
		"consoles": []map[string]any{{"name": "uart0", "port": b.dev.Path, "baud": 57600}}}); code != http.StatusCreated {
		t.Fatalf("adding a second profile of the port: %d %v", code, got)
	}
	if code, got := b.admin("PATCH", "/api/v1/admin/settings", map[string]any{"mcp_tools_on": []string{"serial_flash"}}); code != http.StatusOK {
		t.Fatalf("turning serial_flash on: %d %v", code, got)
	}
	board := "/api/v1/targets/board-01"
	if code, got := b.rest("POST", board+"/control/acquire", agentSecret, nil); code != http.StatusOK {
		t.Fatalf("agent control: %d %v", code, got)
	}
	type result struct {
		code int
		got  map[string]any
	}
	done := make(chan result, 1)
	go func() {
		code, got := b.rest("POST", board+"/consoles/uart0/flash", agentSecret, map[string]any{"erase_all": true})
		done <- result{code, got}
	}()
	tg, _ := b.app.Registry.Get("board-01")
	deadline := time.Now().Add(3 * time.Second)
	for st := tg.Status().Consoles[0]; st.Transfer == nil; st = tg.Status().Consoles[0] {
		if time.Now().After(deadline) {
			t.Fatal("the flash did not start")
		}
		time.Sleep(10 * time.Millisecond)
	}

	// alice takes control from the agent; the flash runs on.
	if code, got := b.rest("POST", board+"/control/acquire", humanSecret, nil); code != http.StatusOK {
		t.Fatalf("alice takes control: %d %v", code, got)
	}
	refused := func(what string, code int, got map[string]any) {
		t.Helper()
		if code != http.StatusConflict || got["code"] != "flash_running" {
			t.Errorf("%s during a serial flash: %d %v", what, code, got)
		}
	}
	code, got := b.rest("POST", board+"/disconnect", humanSecret, nil)
	refused("disconnect", code, got)
	code, got = b.rest("POST", "/api/v1/targets/board-02/connect", humanSecret, map[string]any{"take_over": true})
	refused("take_over by a sibling profile", code, got)
	code, got = b.admin("PUT", "/api/v1/admin/targets/board-01", map[string]any{"name": "board-01", "access": benchAccess,
		"consoles": []map[string]any{{"name": "uart0", "port": b.dev.Path, "baud": 115200}}})
	refused("editing the device", code, got)
	code, got = b.admin("DELETE", "/api/v1/admin/targets/board-01", nil)
	refused("removing the device", code, got)
	if !tg.Connected() {
		t.Fatal("board-01 was disconnected during the flash")
	}
	if other, _ := b.app.Registry.Get("board-02"); other.Connected() {
		t.Fatal("board-02 opened the port during the flash")
	}

	select {
	case r := <-done:
		if r.code != http.StatusOK || !strings.Contains(r.got["log"].(string), "Chip erase completed") {
			t.Fatalf("the flash: %d %v", r.code, r.got)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("the flash did not finish")
	}
	// Once it is done, the port may change hands.
	if code, got := b.rest("POST", "/api/v1/targets/board-02/connect", humanSecret, map[string]any{"take_over": true}); code != http.StatusOK {
		t.Fatalf("take_over after the flash: %d %v", code, got)
	}
	if tg.Connected() {
		t.Fatal("board-01 kept the port after the take_over")
	}
}
