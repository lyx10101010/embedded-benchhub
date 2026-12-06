//go:build !windows

package app

import (
	"fmt"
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

// Stopping benchhub stops esptool rather than leaving it writing the chip
// with nobody to watch it, and the flash's caller and the timeline hear
// that the chip may be half-written.
func TestStoppingBenchhubStopsASerialFlash(t *testing.T) {
	setup, _ := withEsptool(t)
	t.Setenv(fakedev.EnvEsptoolWait, "1m")
	b := newBench(t, setup)
	board := "/api/v1/targets/board-01"
	if code, got := b.rest("POST", board+"/control/acquire", humanSecret, nil); code != http.StatusOK {
		t.Fatalf("control: %d %v", code, got)
	}
	type result struct {
		code int
		got  map[string]any
	}
	done := make(chan result, 1)
	go func() {
		code, got := b.rest("POST", board+"/consoles/uart0/flash", humanSecret, map[string]any{"erase_all": true})
		done <- result{code, got}
	}()
	tg, _ := b.app.Registry.Get("board-01")
	deadline := time.Now().Add(3 * time.Second)
	for what, _ := tg.Flashing(); what == ""; what, _ = tg.Flashing() {
		if time.Now().After(deadline) {
			t.Fatal("the flash did not start")
		}
		time.Sleep(10 * time.Millisecond)
	}
	time.Sleep(300 * time.Millisecond) // esptool has the port
	b.stop()
	select {
	case r := <-done:
		if r.code == http.StatusOK || !strings.Contains(fmt.Sprint(r.got["error"]), "half-written") {
			t.Fatalf("the flash at shutdown: %d %v", r.code, r.got)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("esptool was not stopped")
	}
	evs, _ := tg.Events().Since(0)
	if e := evs[len(evs)-1]; e.Kind != "flash" || !strings.Contains(e.Detail, "half-written") {
		t.Fatalf("timeline: %+v", e)
	}
}

// Installing an update restarts benchhub, which would stop a serial flash
// halfway: it is refused until the flash is done.
func TestUpdateWaitsForAFlash(t *testing.T) {
	b := newUpdateBench(t, "v0.1.0")
	prog, _ := fakeEsptool(t)
	t.Setenv(fakedev.EnvEsptoolWait, "1500ms")
	dev, err := fakedev.New(0)
	if err != nil {
		t.Skipf("no pty: %v", err)
	}
	defer dev.Close()
	b.json("POST", "/api/v1/admin/targets", "", map[string]any{"name": "esp-01", "consoles": []map[string]any{{
		"name": "uart0", "port": dev.Path, "baud": 115200,
		"flash": map[string]any{"tool": "esptool", "chip": "esp32c3", "program": prog},
	}}}, 201)
	b.json("POST", "/api/v1/targets/esp-01/connect", "", nil, 200)
	tg, _ := b.app.Registry.Get("esp-01")
	waitConnected(t, tg.Status)
	b.json("POST", "/api/v1/targets/esp-01/control/acquire", "", nil, 200)
	b.json("POST", "/api/v1/admin/update/check", "", nil, 200)
	done := make(chan int, 1)
	go func() {
		status, _ := b.call("POST", "/api/v1/targets/esp-01/consoles/uart0/flash", "", map[string]any{"erase_all": true})
		done <- status
	}()
	deadline := time.Now().Add(3 * time.Second)
	for what, _ := tg.Flashing(); what == ""; what, _ = tg.Flashing() {
		if time.Now().After(deadline) {
			t.Fatal("the flash did not start")
		}
		time.Sleep(10 * time.Millisecond)
	}
	status, body := b.call("POST", "/api/v1/admin/update/install", "", nil)
	if status != http.StatusConflict || !strings.Contains(string(body), "cannot_update") || !strings.Contains(string(body), "being flashed") {
		t.Fatalf("install during a flash: %d %s", status, body)
	}
	if got := b.program(); got != "benchhub v0.1.0" {
		t.Fatalf("the program is %q after a refused update", got)
	}
	if status := <-done; status != http.StatusOK {
		t.Fatalf("the flash: %d", status)
	}
	b.json("POST", "/api/v1/admin/update/install", "", nil, 200)
	select {
	case <-b.restarted:
	case <-time.After(5 * time.Second):
		t.Fatal("benchhub did not restart after the flash")
	}
	// From the install on, until benchhub restarts, no flash starts: the
	// restart would stop it halfway.
	status, body = b.call("POST", "/api/v1/targets/esp-01/consoles/uart0/flash", "", map[string]any{"erase_all": true})
	if status != http.StatusConflict || !strings.Contains(string(body), `"updating"`) {
		t.Fatalf("flash after the install: %d %s", status, body)
	}
}
