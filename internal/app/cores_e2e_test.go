//go:build !windows

package app

import (
	"context"
	"fmt"
	"net"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/lyx10101010/embedded-benchhub/internal/fakejlink"
	"github.com/lyx10101010/embedded-benchhub/internal/stream"
	"github.com/lyx10101010/embedded-benchhub/internal/target"
)

// twoCoreDevice is an nRF5340-DK as the web UI saves it: the application
// core as the probe's device, the network core as the core "net".
func twoCoreDevice(tools string) map[string]any {
	return map[string]any{"name": "dk", "consoles": []any{},
		"probe": map[string]any{"device": "nRF5340_xxAA_APP", "serial": "000000123", "tools_dir": tools,
			"cores": []any{map[string]any{"name": "net", "device": "nRF5340_xxAA_NET"}}}}
}

// connectedTwoCoreBoard adds the two-core device, connects it and waits
// until both cores are ready.
func connectedTwoCoreBoard(t *testing.T, before func()) (*emptyBench, *target.Target) {
	t.Helper()
	tools := fakeJLink(t)
	if before != nil {
		before()
	}
	b := newEmptyBench(t)
	b.json("POST", "/api/v1/admin/targets", "", twoCoreDevice(tools), 201)
	tg, err := b.app.Registry.Get("dk")
	if err != nil {
		t.Fatal(err)
	}
	b.json("POST", "/api/v1/targets/dk/connect", "", nil, 200)
	b.json("POST", "/api/v1/targets/dk/control/release", "", nil, 200)
	waitProbe(t, tg, "ready")
	return b, tg
}

// waitCore waits until a core of tg's probe is in state.
func waitCore(t *testing.T, tg *target.Target, core, state string) target.CoreStatus {
	t.Helper()
	deadline := time.Now().Add(15 * time.Second)
	for {
		if st := tg.Status().Probe; st != nil {
			for _, c := range st.Cores {
				if c.Name == core && c.State == state {
					return c
				}
			}
		}
		if time.Now().After(deadline) {
			t.Fatalf("core %s never reached %q: %+v", core, state, tg.Status().Probe)
		}
		time.Sleep(20 * time.Millisecond)
	}
}

// expectOn waits for re on a console of tg, from offset since.
func expectOn(t *testing.T, tg *target.Target, console string, since int64, re string) {
	t.Helper()
	c, err := tg.Console(console)
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if _, err := stream.Expect(ctx, c.Ring(), since, regexp.MustCompile(re)); err != nil {
		t.Fatalf("no %q on %s: %v", re, console, err)
	}
}

// benchPerson is a person of this hub, who owns its boards.
var benchPerson = target.Actor{Kind: target.KindHuman, Name: "ada"}

func consoleNames(tg *target.Target) string {
	var names []string
	for _, c := range tg.Status().Consoles {
		names = append(names, c.Name)
	}
	return strings.Join(names, " ")
}

func TestTwoCoreBoard(t *testing.T) {
	b, tg := connectedTwoCoreBoard(t, nil)
	saved := b.savedTargets()[0]
	if saved.Probe == nil || len(saved.Probe.Cores) != 1 || saved.Probe.Cores[0].Name != "net" {
		t.Fatalf("saved probe: %+v", saved.Probe)
	}
	waitCore(t, tg, "net", "ready")
	cores := tg.Status().Probe.Cores
	if len(cores) != 2 || cores[0].Name != "main" || cores[1].Name != "net" || cores[0].RTT != "rtt" || cores[1].RTT != "rtt-net" ||
		cores[0].Device != "nRF5340_xxAA_APP" || cores[1].Device != "nRF5340_xxAA_NET" {
		t.Fatalf("cores: %+v", cores)
	}
	if cores[0].GDBPort == 0 || cores[1].GDBPort == 0 || cores[0].GDBPort == cores[1].GDBPort {
		t.Fatalf("GDB ports: %d %d", cores[0].GDBPort, cores[1].GDBPort)
	}
	if got := consoleNames(tg); got != "rtt rtt-net" {
		t.Fatalf("consoles: %s", got)
	}
	expectOn(t, tg, "rtt", 0, `app: tick \d+`)
	expectOn(t, tg, "rtt-net", 0, `net: tick \d+`)
	if _, err := tg.ProbeReadMemory(context.Background(), benchPerson, "net", 0x01000000, 4); err != nil {
		t.Fatalf("read the network core's flash: %v", err)
	}
}

func TestHeldOffNetCoreLeavesMainWorking(t *testing.T) {
	_, tg := connectedTwoCoreBoard(t, func() {
		if err := fakejlink.HoldOff("nRF5340_xxAA_NET", true); err != nil {
			t.Fatal(err)
		}
	})
	nc := waitCore(t, tg, "net", "error")
	if !strings.Contains(nc.LastError, "Could not connect to target") {
		t.Fatalf("the held-off core: %+v", nc)
	}
	expectOn(t, tg, "rtt", 0, `app: tick \d+`)
	time.Sleep(4 * time.Second) // past a retry of the network core
	c, _ := tg.Console("rtt")
	_, end := c.Ring().Bounds()
	expectOn(t, tg, "rtt", end, `app: tick \d+`)
	if st := tg.Status().Probe; st.State != "ready" {
		t.Fatalf("the main core: %+v", st)
	}
	for _, cs := range tg.Status().Consoles {
		if cs.Name == "rtt-net" && cs.Connected {
			t.Fatalf("rtt-net connected to a core that cannot be reached: %+v", cs)
		}
	}
	owner := benchPerson
	if _, err := tg.Acquire(owner, nil); err != nil {
		t.Fatal(err)
	}
	if err := tg.ProbeHalt(context.Background(), owner, ""); err != nil {
		t.Fatalf("halt the main core: %v", err)
	}
}

func TestRemovingCoresRebuildsTheDevice(t *testing.T) {
	b, tg := connectedTwoCoreBoard(t, nil)
	waitCore(t, tg, "net", "ready")
	device := b.withRev("dk", b.json("GET", "/api/v1/admin/targets/dk", "", nil, 200))
	delete(device["probe"].(map[string]any), "cores")
	b.json("PUT", "/api/v1/admin/targets/dk", "", device, 200)
	tg2, err := b.app.Registry.Get("dk")
	if err != nil {
		t.Fatal(err)
	}
	st := waitProbe(t, tg2, "ready")
	if st.Cores != nil {
		t.Fatalf("cores after removing them: %+v", st.Cores)
	}
	if got := consoleNames(tg2); got != "rtt" {
		t.Fatalf("consoles after removing the cores: %s", got)
	}
	if saved := b.savedTargets()[0]; saved.Probe.Cores != nil {
		t.Fatalf("saved cores: %+v", saved.Probe.Cores)
	}
	_ = tg
}

func TestSingleCoreStatusHasNoCores(t *testing.T) {
	tools := fakeJLink(t)
	b := newEmptyBench(t)
	b.json("POST", "/api/v1/admin/targets", "", map[string]any{"name": "nrf-01", "consoles": []any{},
		"probe": map[string]any{"device": "nRF54L10_M33", "tools_dir": tools}}, 201)
	tg, _ := b.app.Registry.Get("nrf-01")
	b.json("POST", "/api/v1/targets/nrf-01/connect", "", nil, 200)
	waitProbe(t, tg, "ready")
	for _, path := range []string{"/api/v1/targets/nrf-01/probe", "/api/v1/targets/nrf-01"} {
		if _, body := b.call("GET", path, "", nil); strings.Contains(string(body), `"cores"`) {
			t.Fatalf("GET %s shows cores for a single-core probe: %s", path, body)
		}
	}
}

func TestGDBPortPerCore(t *testing.T) {
	_, tg := connectedTwoCoreBoard(t, nil)
	nc := waitCore(t, tg, "net", "ready")
	conn, err := net.Dial("tcp", fmt.Sprintf("127.0.0.1:%d", nc.GDBPort))
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	g := newGDB(t, conn)
	if got, err := g.ask("m01000000,4"); err != nil || len(got) != 8 {
		t.Fatalf("the debugger on net read %q, %v", got, err)
	}
	st := waitCore(t, tg, "net", "ready")
	if st.Debugger == "" || tg.Status().Probe.Debugger != "" {
		t.Fatalf("debuggers: net %q, main %q", st.Debugger, tg.Status().Probe.Debugger)
	}
}
