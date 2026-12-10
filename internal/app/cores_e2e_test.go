//go:build !windows

package app

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"net/http"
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
	// The network core stands by until something needs it.
	waitCore(t, tg, "net", "standby")
	cores := tg.Status().Probe.Cores
	if len(cores) != 2 || cores[0].Name != "main" || cores[1].Name != "net" || cores[0].RTT != "rtt" || cores[1].RTT != "" ||
		cores[0].Device != "nRF5340_xxAA_APP" || cores[1].Device != "nRF5340_xxAA_NET" {
		t.Fatalf("cores: %+v", cores)
	}
	if cores[0].GDBPort == 0 || cores[1].GDBPort == 0 || cores[0].GDBPort == cores[1].GDBPort {
		t.Fatalf("GDB ports: %d %d", cores[0].GDBPort, cores[1].GDBPort)
	}
	if got := consoleNames(tg); got != "rtt" {
		t.Fatalf("consoles: %s", got)
	}
	expectOn(t, tg, "rtt", 0, `app: tick \d+`)
	if _, err := tg.ProbeReadMemory(context.Background(), benchPerson, "net", 0x01000000, 4); err != nil {
		t.Fatalf("read the network core's flash: %v", err)
	}
	// During the network core's turn the main core waits for the probe.
	if st := tg.Status().Probe; st.State != "busy" || !strings.Contains(st.Busy, "core net") {
		t.Fatalf("the main core during the network core's turn: %+v", st)
	}
	// The main core takes it back for its own work.
	if _, err := tg.ProbeReadMemory(context.Background(), benchPerson, "", 0, 4); err != nil {
		t.Fatalf("read the main core after the network core's turn: %v", err)
	}
	waitCore(t, tg, "net", "standby")
	c, _ := tg.Console("rtt")
	_, end := c.Ring().Bounds()
	expectOn(t, tg, "rtt", end, `app: tick \d+`)
}

func TestHeldOffNetCoreLeavesMainWorking(t *testing.T) {
	_, tg := connectedTwoCoreBoard(t, func() {
		if err := fakejlink.HoldOff("nRF5340_xxAA_NET", true); err != nil {
			t.Fatal(err)
		}
	})
	waitCore(t, tg, "net", "standby")
	owner := benchPerson
	if _, err := tg.Acquire(owner, nil); err != nil {
		t.Fatal(err)
	}
	err := tg.ProbeHalt(context.Background(), owner, "net")
	if !errors.Is(err, target.ErrProbeNotReady) || !strings.Contains(err.Error(), "FORCEOFF") {
		t.Fatalf("halt the held-off network core: %v", err)
	}
	expectOn(t, tg, "rtt", 0, `app: tick \d+`)
	if st := tg.Status().Probe; st.State != "ready" {
		t.Fatalf("the main core: %+v", st)
	}
	if err := tg.ProbeHalt(context.Background(), owner, ""); err != nil {
		t.Fatalf("halt the main core: %v", err)
	}
}

func TestRemovingCoresRebuildsTheDevice(t *testing.T) {
	b, tg := connectedTwoCoreBoard(t, nil)
	waitCore(t, tg, "net", "standby")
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
	nc := waitCore(t, tg, "net", "standby")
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
	if main := tg.Status().Probe; st.Debugger == "" || main.Debugger != "" || main.State != "busy" {
		t.Fatalf("net %+v, main %+v", st, main)
	}
}

// uploadFile stores a firmware file for the probe and returns its id.
func (b *emptyBench) uploadFile(board, name, content string) string {
	b.t.Helper()
	req, _ := http.NewRequest("POST", b.srv.URL+"/api/v1/targets/"+board+"/probe/files?name="+name, strings.NewReader(content))
	req.Header.Set("Authorization", "Bearer "+adminSecret)
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		b.t.Fatal(err)
	}
	defer resp.Body.Close()
	var f struct {
		ID string `json:"id"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&f); err != nil || resp.StatusCode != 201 || f.ID == "" {
		b.t.Fatalf("upload: %d %v %+v", resp.StatusCode, err, f)
	}
	return f.ID
}

func TestCoreRoutes(t *testing.T) {
	b, tg := connectedTwoCoreBoard(t, nil)
	waitCore(t, tg, "net", "standby")
	const p = "/api/v1/targets/dk/probe"
	b.json("POST", "/api/v1/targets/dk/control/acquire", "", nil, 200)

	b.json("POST", p+"/cores/net/halt", "", nil, 200)
	if st := b.json("GET", p+"/cores/net", "", nil, 200); st["run"] != "halted" || st["name"] != "net" {
		t.Fatalf("net after halting it: %v", st)
	}
	if st := b.json("GET", p, "", nil, 200); st["run"] != "running" {
		t.Fatalf("main after halting net: %v", st)
	}
	b.json("POST", p+"/cores/net/go", "", nil, 200)

	id := b.uploadFile("dk", "net.bin", "NET-FW")
	b.json("POST", p+"/cores/net/flash", "", map[string]any{"file_id": id, "address": "0x01000000"}, 200)
	// After its flash the core stands by, and the main core has the probe.
	waitCore(t, tg, "main", "ready")
	waitCore(t, tg, "net", "standby")
	if mem := b.json("GET", p+"/cores/net/memory?address=0x01000000&length=6", "", nil, 200); !strings.Contains(mem["dump"].(string), "|NET-FW|") {
		t.Fatalf("the network core's flash: %v", mem)
	}
	if main, err := tg.ProbeReadMemory(context.Background(), benchPerson, "", 0x01000000, 4); err == nil {
		t.Fatalf("the main core reads the network core's flash: %x", main)
	}
	mainLog := b.json("GET", p+"/log", "", nil, 200)["log"]
	if got := b.json("GET", p+"/cores/main/log", "", nil, 200)["log"]; got != mainLog {
		t.Fatal("cores/main/log is not the main core's log")
	}
	if netLog := b.json("GET", p+"/cores/net/log", "", nil, 200)["log"]; netLog == mainLog || !strings.Contains(netLog.(string), "nRF5340_xxAA_NET") {
		t.Fatalf("net's log: %v", netLog)
	}
	if _, ev := b.call("GET", "/api/v1/targets/dk/events", "", nil); !regexp.MustCompile(`flashed net\.bin in [^"]* on core net`).Match(ev) {
		t.Fatalf("the timeline does not name the core: %s", ev)
	}

	// Every other mirrored route, once on the network core.
	for _, c := range []struct {
		method, path string
		body         any
	}{
		{"POST", "/reset", map[string]any{"halt": true}},
		{"GET", "/registers", nil},
		{"POST", "/registers", map[string]any{"name": "r3", "value": "0x1"}},
		{"POST", "/memory", map[string]any{"address": "0x20000000", "data": "efbeadde"}},
		{"POST", "/monitor", map[string]any{"command": "go"}},
		{"POST", "/erase", nil},
	} {
		if code, body := b.call(c.method, p+"/cores/net"+c.path, "", c.body); code != 200 {
			t.Fatalf("%s cores/net%s: %d %s", c.method, c.path, code, body)
		}
	}

	// Core names are exact, and an unknown one never reaches the main core.
	for _, path := range []string{p + "/cores/NET/halt", p + "/cores/net%2F../halt", p + "/cores/nope"} {
		method := "POST"
		if strings.HasSuffix(path, "nope") {
			method = "GET"
		}
		code, body := b.call(method, path, "", nil)
		if code != 404 || !strings.Contains(string(body), `"code":"no_such_core"`) {
			t.Fatalf("%s %s: %d %s", method, path, code, body)
		}
	}
	if st := b.json("GET", p, "", nil, 200); st["run"] != "running" {
		t.Fatalf("an unknown core reached the main core: %v", st)
	}

	// Denials: an agent without control may not erase a core, an agent
	// that may only view may not halt one.
	b.json("POST", "/api/v1/targets/dk/control/release", "", nil, 200)
	b.json("PATCH", "/api/v1/admin/settings", "", map[string]any{"mcp_tools_on": []string{"flash"}}, 200)
	if code, body := b.call("POST", p+"/cores/net/erase", agentSecret, nil); code != 409 || !strings.Contains(string(body), `"code":"not_holder"`) {
		t.Fatalf("erase on net without control: %d %s", code, body)
	}
	device := b.withRev("dk", b.json("GET", "/api/v1/admin/targets/dk", "", nil, 200))
	device["agents"] = "view"
	b.json("PUT", "/api/v1/admin/targets/dk", "", device, 200)
	if code, body := b.call("POST", p+"/cores/net/halt", agentSecret, nil); code != 403 || !strings.Contains(string(body), `"code":"forbidden"`) {
		t.Fatalf("a viewing agent halted net: %d %s", code, body)
	}
}

func TestMCPCoreArgument(t *testing.T) {
	b, tg := connectedTwoCoreBoard(t, nil)
	waitCore(t, tg, "net", "standby")
	b.json("PATCH", "/api/v1/admin/settings", "", map[string]any{"mcp_tools_on": []string{"flash"}}, 200)
	cs := (&bench{t: t, srv: b.srv, app: b.app}).mcp(agentSecret)
	net := func(args map[string]any) map[string]any {
		args["target"], args["core"] = "dk", "net"
		return args
	}
	mustCall := func(tool string, args map[string]any) string {
		t.Helper()
		out, isErr := call(t, cs, tool, args)
		if isErr {
			t.Fatalf("%s %v: %s", tool, args, out)
		}
		return out
	}
	mustCall("acquire_control", map[string]any{"target": "dk"})
	mustCall("probe_halt", net(map[string]any{}))
	if out := mustCall("probe_status", net(map[string]any{})); !strings.Contains(out, `"run": "halted"`) || !strings.Contains(out, `"name": "net"`) {
		t.Fatalf("probe_status of net: %s", out)
	}
	if out := mustCall("probe_status", map[string]any{"target": "dk"}); !strings.Contains(out, `"run": "running"`) || !strings.Contains(out, `"cores"`) {
		t.Fatalf("probe_status of the main core: %s", out)
	}
	fw := base64.StdEncoding.EncodeToString([]byte("NET-FW"))
	if out := mustCall("probe_flash", net(map[string]any{"content_base64": fw, "file_name": "net.bin", "address": "0x01000000"})); !strings.Contains(out, "flashed net.bin") {
		t.Fatalf("probe_flash on net: %s", out)
	}
	waitCore(t, tg, "main", "ready")
	if out := mustCall("probe_read_memory", net(map[string]any{"address": "0x01000000", "length": 6})); !strings.Contains(out, "|NET-FW|") {
		t.Fatalf("probe_read_memory on net: %s", out)
	}
	mustCall("probe_reset", net(map[string]any{"halt": true}))
	mustCall("probe_registers", net(map[string]any{}))
	mustCall("probe_write_register", net(map[string]any{"name": "r3", "value": "0x1"}))
	mustCall("probe_write_memory", net(map[string]any{"address": "0x20000000", "data": "efbeadde"}))
	mustCall("probe_monitor", net(map[string]any{"command": "go"}))
	if out := mustCall("probe_log", net(map[string]any{})); !strings.Contains(out, "nRF5340_xxAA_NET") {
		t.Fatalf("probe_log of net: %s", out)
	}
	mustCall("probe_go", net(map[string]any{}))
	mustCall("probe_erase", net(map[string]any{}))
	out, isErr := call(t, cs, "probe_go", map[string]any{"target": "dk", "core": "nope"})
	if !isErr || !strings.Contains(out, "no_such_core") || !strings.Contains(out, "its cores are: main, net") {
		t.Fatalf("an unknown core: %v %s", isErr, out)
	}
	if out := mustCall("list_targets", map[string]any{}); strings.Contains(out, `rtt-net`) || !strings.Contains(out, `"cores"`) {
		t.Fatalf("list_targets: %s", out)
	}
}

func TestMCPSingleCoreStatusHasNoCores(t *testing.T) {
	tools := fakeJLink(t)
	b := newEmptyBench(t)
	b.json("POST", "/api/v1/admin/targets", "", map[string]any{"name": "nrf-01", "consoles": []any{},
		"probe": map[string]any{"device": "nRF54L10_M33", "tools_dir": tools}}, 201)
	tg, _ := b.app.Registry.Get("nrf-01")
	b.json("POST", "/api/v1/targets/nrf-01/connect", "", nil, 200)
	waitProbe(t, tg, "ready")
	cs := (&bench{t: t, srv: b.srv, app: b.app}).mcp(agentSecret)
	for _, tool := range []string{"probe_status", "list_targets"} {
		if out, _ := call(t, cs, tool, map[string]any{"target": "nrf-01"}); strings.Contains(out, `"cores"`) {
			t.Fatalf("%s shows cores for a single-core probe: %s", tool, out)
		}
	}
}

// Someone who may only watch the board never moves the J-Link: a read of a
// core that does not have it would pause the main core's session and its
// RTT, so it needs the board like an operation. The core that has the
// J-Link can still be read.
func TestAViewerNeverTakesTheJLink(t *testing.T) {
	b, tg := connectedTwoCoreBoard(t, nil)
	waitCore(t, tg, "net", "standby")
	device := b.withRev("dk", b.json("GET", "/api/v1/admin/targets/dk", "", nil, 200))
	device["agents"] = "view"
	b.json("PUT", "/api/v1/admin/targets/dk", "", device, 200)
	tg, _ = b.app.Registry.Get("dk")
	waitProbe(t, tg, "ready")
	waitCore(t, tg, "net", "standby")
	const p = "/api/v1/targets/dk/probe"
	for _, path := range []string{p + "/cores/net/memory?address=0x01000000&length=4", p + "/cores/net/registers"} {
		code, body := b.call("GET", path, agentSecret, nil)
		if code != 403 || !strings.Contains(string(body), `"code":"forbidden"`) || !strings.Contains(string(body), "core net") {
			t.Fatalf("a viewer's GET %s: %d %s", path, code, body)
		}
	}
	if st := tg.Status().Probe; st.State != "ready" || st.Busy != "" {
		t.Fatalf("the main core after a viewer's reads: %+v", st)
	}
	if code, body := b.call("GET", p+"/memory?address=0&length=4", agentSecret, nil); code != 200 {
		t.Fatalf("a viewer's read of the main core: %d %s", code, body)
	}
	// A person who may operate the board takes it on the fly, as for
	// any operation, and so the J-Link.
	if mem := b.json("GET", p+"/cores/net/memory?address=0x01000000&length=4", "", nil, 200); mem["dump"] == nil {
		t.Fatalf("a person's read of the network core: %v", mem)
	}
}

// A halted core keeps the J-Link; using another core says so with its own
// code.
func TestAHaltedCoreKeepsTheJLinkOverREST(t *testing.T) {
	b, tg := connectedTwoCoreBoard(t, nil)
	waitCore(t, tg, "net", "standby")
	const p = "/api/v1/targets/dk/probe"
	b.json("POST", "/api/v1/targets/dk/control/acquire", "", nil, 200)
	b.json("POST", p+"/cores/net/halt", "", nil, 200)
	code, body := b.call("GET", p+"/memory?address=0&length=4", "", nil)
	if code != 409 || !strings.Contains(string(body), `"code":"core_halted"`) || !strings.Contains(string(body), "core net is halted") {
		t.Fatalf("the main core while net is halted: %d %s", code, body)
	}
	b.json("POST", p+"/cores/net/go", "", nil, 200)
	b.json("GET", p+"/memory?address=0&length=4", "", nil, 200)
}
