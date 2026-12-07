//go:build !windows

package app

import (
	"encoding/json"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/lyx10101010/embedded-benchhub/internal/config"
	"github.com/lyx10101010/embedded-benchhub/internal/fakedev"
	"github.com/lyx10101010/embedded-benchhub/internal/target"
)

// hasEvent reports whether t's timeline has an event of kind whose detail
// contains text.
func hasEvent(t *target.Target, kind, text string) bool {
	evs, _ := t.Events().Since(0)
	for _, e := range evs {
		if e.Kind == kind && strings.Contains(e.Detail, text) {
			return true
		}
	}
	return false
}

// Devices set to connect at start connect in the configuration's order;
// one whose port an earlier one has stays disconnected and says why.
// Devices without the setting stay disconnected.
func TestChosenDevicesConnectAtStart(t *testing.T) {
	b := newDisconnectedBench(t, func(cfg *config.Config, dev *fakedev.Device) {
		cfg.Targets[0].AutoConnect = true
		second := cfg.Targets[0]
		second.Name = "board-02"
		third := cfg.Targets[0]
		third.Name, third.AutoConnect = "board-03", false
		third.Consoles = []config.Console{{Name: "uart0", Driver: "serial", Port: dev.Path + "-other", Baud: 57600}}
		cfg.Targets = append(cfg.Targets, second, third)
	})
	b.app.ConnectAtStart()
	one, _ := b.app.Registry.Get("board-01")
	two, _ := b.app.Registry.Get("board-02")
	three, _ := b.app.Registry.Get("board-03")
	waitConnected(t, one.Status)
	if !one.Connected() || !hasEvent(one, "connection", "connected when benchhub started") {
		t.Fatalf("board-01: connected %v", one.Connected())
	}
	if two.Connected() || !hasEvent(two, "connection", "not connected at start: "+b.dev.Path+" is in use by another device") {
		evs, _ := two.Events().Since(0)
		t.Fatalf("board-02: connected %v, events %+v", two.Connected(), evs)
	}
	if three.Connected() {
		t.Fatal("board-03 connected without the setting")
	}
	if !strings.Contains(b.log.String(), "in_use_by=board-01") {
		t.Fatalf("the log does not name the device that has the port:\n%s", b.log.String())
	}
}

// Turning the setting on is saved and leaves a connected device's ports
// open: the device is not restarted.
func TestTurningAutoConnectOnKeepsTheDeviceConnected(t *testing.T) {
	b := newBench(t)
	tg, _ := b.app.Registry.Get("board-01")
	b.app.mu.Lock()
	before := b.app.runners["board-01"]
	b.app.mu.Unlock()

	code, raw := b.do("GET", "/api/v1/admin/targets/board-01", "", nil)
	var device map[string]any
	if err := json.Unmarshal([]byte(raw), &device); code != http.StatusOK || err != nil {
		t.Fatalf("device: %d %s", code, raw)
	}
	device["auto_connect"] = true
	if code, raw := b.do("PUT", "/api/v1/admin/targets/board-01", "", device); code != http.StatusOK {
		t.Fatalf("saving auto_connect: %d %s", code, raw)
	}
	time.Sleep(200 * time.Millisecond)

	now, _ := b.app.Registry.Get("board-01")
	b.app.mu.Lock()
	after := b.app.runners["board-01"]
	b.app.mu.Unlock()
	if now != tg || after == nil || after != before || !now.Connected() {
		t.Fatalf("the device was restarted: same target %v, same runner %v, connected %v", now == tg, after == before, now.Connected())
	}
	if hasEvent(now, "config", "device settings changed") {
		t.Fatal("the timeline says the device was reconfigured")
	}
	if !b.savedConfig().Targets[0].AutoConnect {
		t.Fatal("auto_connect was not saved")
	}
	code, raw = b.do("GET", "/api/v1/admin/targets/board-01", "", nil)
	if code != http.StatusOK || !strings.Contains(raw, `"auto_connect":true`) {
		t.Fatalf("the editor does not see the setting: %d %s", code, raw)
	}
}
