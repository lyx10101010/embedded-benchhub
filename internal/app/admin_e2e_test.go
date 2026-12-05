//go:build !windows

package app

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"maps"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/coder/websocket"

	"github.com/lyx10101010/embedded-benchhub/internal/config"
	"github.com/lyx10101010/embedded-benchhub/internal/drivers/serial"
	"github.com/lyx10101010/embedded-benchhub/internal/fakedev"
	"github.com/lyx10101010/embedded-benchhub/internal/fakessh"
	"github.com/lyx10101010/embedded-benchhub/internal/target"
)

// emptyBench starts benchhub from a configuration file that does not exist
// yet, as a first start would.
type emptyBench struct {
	t    *testing.T
	app  *App
	srv  *httptest.Server
	path string
}

func newEmptyBench(t *testing.T) *emptyBench {
	t.Helper()
	return newEmptyBenchVersion(t, "test")
}

// newEmptyBenchVersion is newEmptyBench running version.
func newEmptyBenchVersion(t *testing.T, version string) *emptyBench {
	t.Helper()
	path := filepath.Join(t.TempDir(), "benchhub.yaml")
	cfg, created, err := config.LoadOrCreate(path)
	if err != nil || !created {
		t.Fatalf("first start: created=%v err=%v", created, err)
	}
	// A first start has no users; add the harness's.
	cfg.Users = benchUsers()
	if err := cfg.Save(); err != nil {
		t.Fatal(err)
	}
	a, err := New(cfg, version, nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(a.Close)
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)
	a.Start(ctx)
	srv := httptest.NewServer(a.Handler())
	t.Cleanup(srv.Close)
	return &emptyBench{t: t, app: a, srv: srv, path: path}
}

// call sends a request with a bearer token, or as the administrator ada
// when secret is "".
func (b *emptyBench) call(method, path, secret string, body any) (int, []byte) {
	b.t.Helper()
	var rd io.Reader
	if body != nil {
		j, _ := json.Marshal(body)
		rd = bytes.NewReader(j)
	}
	req, _ := http.NewRequest(method, b.srv.URL+path, rd)
	if secret == "" {
		secret = adminSecret
	}
	req.Header.Set("Authorization", "Bearer "+secret)
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		b.t.Fatal(err)
	}
	defer resp.Body.Close()
	data, _ := io.ReadAll(resp.Body)
	return resp.StatusCode, data
}

// withRev adds the revision of device name's access to an edit of the
// device, as the web UI sends the one it loaded with the device.
func (b *emptyBench) withRev(name string, device map[string]any) map[string]any {
	b.t.Helper()
	saved := b.json("GET", "/api/v1/admin/targets/"+name, "", nil, 200)
	rev, _ := saved["access_revision"].(string)
	if rev == "" {
		b.t.Fatalf("%s has no access revision: %v", name, saved)
	}
	out := maps.Clone(device)
	out["access_revision"] = rev
	return out
}

func (b *emptyBench) json(method, path, secret string, body any, want int) map[string]any {
	b.t.Helper()
	status, data := b.call(method, path, secret, body)
	if status != want {
		b.t.Fatalf("%s %s: status %d, want %d: %s", method, path, status, want, data)
	}
	out := map[string]any{}
	_ = json.Unmarshal(data, &out)
	return out
}

func (b *emptyBench) savedTargets() []config.Target {
	b.t.Helper()
	c, err := config.Load(b.path)
	if err != nil {
		b.t.Fatal(err)
	}
	return c.Targets
}

func TestFirstStartAddUseEditRemoveDevice(t *testing.T) {
	b := newEmptyBench(t)
	dev, err := fakedev.New(800 * time.Millisecond)
	if err != nil {
		t.Skipf("no pty: %v", err)
	}
	defer dev.Close()

	// The local browser needs no token and is an administrator.
	me := b.json("GET", "/api/v1/whoami", "", nil, 200)
	if me["admin"] != true {
		t.Fatalf("whoami %v", me)
	}
	st := b.json("GET", "/api/v1/admin/settings", "", nil, 200)
	if st["idle_release"] != "10m0s" || st["agent_idle_release"] != "10m0s" {
		t.Fatalf("settings %v", st)
	}
	if _, ok := st["agent_token"]; ok {
		t.Fatalf("settings show a token: %v", st)
	}
	agentToken := agentSecret

	// Add a device from the web UI.
	device := map[string]any{"name": "router-01", "consoles": []map[string]any{{
		"name": "uart0", "port": dev.Path, "baud": 57600, "prompt": `(?m)^(root@\S+:\S*# |MT7628 # )$`,
	}}, "access": benchAccess}
	b.json("POST", "/api/v1/admin/targets", "", device, 201)
	if status, _ := b.call("POST", "/api/v1/admin/targets", "", device); status != 400 {
		t.Fatalf("duplicate device accepted: %d", status)
	}
	if saved := b.savedTargets(); len(saved) != 1 || saved[0].Consoles[0].Port != dev.Path || saved[0].Consoles[0].Baud != 57600 {
		t.Fatalf("saved %+v", saved)
	}
	tg, err := b.app.Registry.Get("router-01")
	if err != nil {
		t.Fatal(err)
	}
	if tg.Status().Connected {
		t.Fatal("a new device connected on its own")
	}
	if st := b.json("POST", "/api/v1/targets/router-01/connect", "", nil, 200); st["connected"] != true {
		t.Fatalf("connect: %v", st)
	}
	b.json("POST", "/api/v1/targets/router-01/control/release", "", nil, 200)
	waitConnected(t, tg.Status)
	dev.Start()

	// The agent uses it with the generated token.
	b.json("POST", "/api/v1/targets/router-01/consoles/uart0/expect", agentToken,
		map[string]any{"pattern": `root@OpenWrt:/# $`, "since": 0, "timeout_ms": 8000}, 200)
	b.json("POST", "/api/v1/targets/router-01/control/acquire", agentToken, nil, 200)
	out := b.json("POST", "/api/v1/targets/router-01/consoles/uart0/exec", agentToken, map[string]any{"cmd": "uname -a"}, 200)
	if !strings.Contains(out["output"].(string), "Linux OpenWrt") {
		t.Fatalf("exec %v", out)
	}
	list := b.call
	_, raw := list("GET", "/api/v1/targets", agentToken, nil)
	if !strings.Contains(string(raw), `"port":"`+dev.Path+`"`) || !strings.Contains(string(raw), `"baud":57600`) {
		t.Fatalf("listing lacks port info: %s", raw)
	}

	// A browser watching the device is told to reload when it changes.
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	ticket := b.json("POST", "/api/v1/ws-ticket", "", nil, 200)["ticket"].(string)
	conn, _, err := websocket.Dial(ctx, "ws"+strings.TrimPrefix(b.srv.URL, "http")+"/ws/targets/router-01/consoles/uart0?ticket="+ticket, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.CloseNow()
	reload := make(chan bool, 1)
	go func() {
		for {
			typ, data, err := conn.Read(ctx)
			if err != nil {
				reload <- false
				return
			}
			if typ == websocket.MessageText && strings.Contains(string(data), `"type":"reload"`) {
				reload <- true
				return
			}
		}
	}()

	// Rename and change speed. The agent's control ends with the old device.
	device["name"] = "router-02"
	device["consoles"].([]map[string]any)[0]["baud"] = 115200
	b.json("PUT", "/api/v1/admin/targets/router-01", "", b.withRev("router-01", device), 200)
	if !<-reload {
		t.Fatal("browser was not told to reload")
	}
	if saved := b.savedTargets(); len(saved) != 1 || saved[0].Name != "router-02" || saved[0].Consoles[0].Baud != 115200 {
		t.Fatalf("saved after edit %+v", saved)
	}
	if status, _ := b.call("GET", "/api/v1/targets/router-01", agentToken, nil); status != 404 {
		t.Fatalf("old name still answers: %d", status)
	}
	tg2, err := b.app.Registry.Get("router-02")
	if err != nil {
		t.Fatal(err)
	}
	waitConnected(t, tg2.Status) // an edited device stays connected
	if c := tg2.Control(); c.State != "free" {
		t.Fatalf("control after edit %+v", c)
	}
	cfg := b.json("GET", "/api/v1/admin/targets/router-02", "", nil, 200)
	if cfg["name"] != "router-02" {
		t.Fatalf("device config %v", cfg)
	}

	// Only administrators may manage the bench; alice is not one.
	for _, secret := range []string{humanSecret, agentToken} {
		if status, _ := b.call("GET", "/api/v1/admin/settings", secret, nil); status != 403 {
			t.Fatalf("admin settings with a token: %d", status)
		}
		if status, _ := b.call("DELETE", "/api/v1/admin/targets/router-02", secret, nil); status != 403 {
			t.Fatalf("delete with a token: %d", status)
		}
	}
	// This machine without a credential is nobody, with or without the
	// header that once made its browser the administrator.
	for _, header := range []bool{false, true} {
		req, _ := http.NewRequest("GET", b.srv.URL+"/api/v1/admin/settings", nil)
		if header {
			req.Header.Set("X-Benchhub-Local", "1")
		}
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		_ = resp.Body.Close()
		if resp.StatusCode != http.StatusUnauthorized {
			t.Fatalf("a request from this machine without a credential (header %v): %d", header, resp.StatusCode)
		}
	}

	// Settings: plain numbers are minutes.
	st = b.json("PATCH", "/api/v1/admin/settings", "", map[string]any{"idle_release": "3"}, 200)
	if st["idle_release"] != "3m0s" {
		t.Fatalf("idle release %v", st["idle_release"])
	}
	if status, _ := b.call("PATCH", "/api/v1/admin/settings", "", map[string]any{"idle_release": "soon"}); status != 400 {
		t.Fatalf("bad idle release accepted: %d", status)
	}
	st = b.json("PATCH", "/api/v1/admin/settings", "", map[string]any{"agent_idle_release": "5"}, 200)
	if st["agent_idle_release"] != "5m0s" || st["idle_release"] != "3m0s" {
		t.Fatalf("agent idle release %v", st)
	}
	if status, _ := b.call("PATCH", "/api/v1/admin/settings", "", map[string]any{"agent_idle_release": "soon"}); status != 400 {
		t.Fatalf("bad agent idle release accepted: %d", status)
	}
	if c, err := config.Load(b.path); err != nil || c.AgentIdleRelease != "5m" {
		t.Fatalf("agent idle release not saved: %+v %v", c, err)
	}

	// Delete.
	if status, _ := b.call("DELETE", "/api/v1/admin/targets/router-02", "", nil); status != 204 {
		t.Fatalf("delete: %d", status)
	}
	if saved := b.savedTargets(); len(saved) != 0 {
		t.Fatalf("saved after delete %+v", saved)
	}
	if all := b.app.Registry.All(); len(all) != 0 {
		t.Fatalf("registry after delete has %d", len(all))
	}
}

func TestIdleHumanControlIsReleasedForTheAgent(t *testing.T) {
	b := newEmptyBench(t)
	dev, err := fakedev.New(300 * time.Millisecond)
	if err != nil {
		t.Skipf("no pty: %v", err)
	}
	defer dev.Close()
	b.json("POST", "/api/v1/admin/targets", "", map[string]any{"name": "b1", "consoles": []map[string]any{{"port": dev.Path}}, "access": benchAccess}, 201)
	b.json("PATCH", "/api/v1/admin/settings", "", map[string]any{"idle_release": "400ms"}, 200)
	agent := agentSecret

	b.json("POST", "/api/v1/targets/b1/control/acquire", "", nil, 200) // the local human
	if status, _ := b.call("POST", "/api/v1/targets/b1/control/acquire", agent, nil); status != 409 {
		t.Fatalf("agent took control from an active human: %d", status)
	}
	deadline := time.Now().Add(3 * time.Second)
	for {
		status, _ := b.call("POST", "/api/v1/targets/b1/control/acquire", agent, nil)
		if status == 200 {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("idle human control was never released")
		}
		time.Sleep(100 * time.Millisecond)
	}
}

// An agent that forgets to release control loses it after its own idle
// time, which is separate from people's.
func TestIdleAgentControlIsReleased(t *testing.T) {
	b := newEmptyBench(t)
	dev, err := fakedev.New(300 * time.Millisecond)
	if err != nil {
		t.Skipf("no pty: %v", err)
	}
	defer dev.Close()
	b.json("POST", "/api/v1/admin/targets", "", map[string]any{"name": "b1", "consoles": []map[string]any{{"port": dev.Path}}, "access": benchAccess}, 201)
	b.json("PATCH", "/api/v1/admin/settings", "", map[string]any{"agent_idle_release": "400ms", "idle_release": "0"}, 200)
	b.json("POST", "/api/v1/targets/b1/control/acquire", agentSecret, nil, 200)
	tg, _ := b.app.Registry.Get("b1")
	deadline := time.Now().Add(3 * time.Second)
	for tg.Control().State != "free" {
		if time.Now().After(deadline) {
			t.Fatal("idle agent control was never released")
		}
		time.Sleep(50 * time.Millisecond)
	}

	// People's idle time does not apply to agents, nor theirs to people.
	b.json("PATCH", "/api/v1/admin/settings", "", map[string]any{"agent_idle_release": "0", "idle_release": "300ms"}, 200)
	b.json("POST", "/api/v1/targets/b1/control/acquire", agentSecret, nil, 200)
	time.Sleep(800 * time.Millisecond)
	if c := tg.Control(); c.State == "free" {
		t.Fatal("the agent lost control after people's idle time")
	}
}

// Who may do what on a device comes from its access in the configuration.
func TestDeviceAccessFromTheConfiguration(t *testing.T) {
	b := newEmptyBench(t)
	dev, err := fakedev.New(300 * time.Millisecond)
	if err != nil {
		t.Skipf("no pty: %v", err)
	}
	defer dev.Close()
	con := []map[string]any{{"name": "uart0", "port": dev.Path}}

	// Without access everyone watches and nobody else does more.
	b.json("POST", "/api/v1/admin/targets", "", map[string]any{"name": "open", "consoles": con}, 201)
	if code, body := b.call("POST", "/api/v1/targets/open/control/acquire", agentSecret, nil); code != 403 {
		t.Fatalf("agent acquired a device without a grant: %d %s", code, body)
	}
	b.json("GET", "/api/v1/targets/open", viewerSecret, nil, 200)

	// A device nobody may see but whom it grants.
	b.json("PUT", "/api/v1/admin/targets/open", "", b.withRev("open", map[string]any{"name": "open", "consoles": con,
		"access": map[string]any{"default": "none", "grants": []map[string]any{{"user": "claude", "level": "operate", "consoles": []string{"uart0"}}}}}), 200)
	if code, _ := b.call("GET", "/api/v1/targets/open", viewerSecret, nil); code != 404 {
		t.Fatalf("watcher sees a device with default none: %d", code)
	}
	// One console's grant gives that console, not the whole board.
	if code, body := b.call("POST", "/api/v1/targets/open/control/acquire", agentSecret, nil); code != 403 {
		t.Fatalf("agent with one console's grant acquired the whole board: %d %s", code, body)
	}
	tgOpen, _ := b.app.Registry.Get("open")
	if _, err := tgOpen.Acquire(claudeActor, []string{"uart0"}); err != nil {
		t.Fatalf("agent acquires its console: %v", err)
	}

	// An agent may not manage, and a grant must name consoles the device has.
	for name, access := range map[string]map[string]any{
		"agent manages":   {"grants": []map[string]any{{"user": "claude", "level": "manage"}}},
		"missing console": {"grants": []map[string]any{{"user": "alice", "level": "operate", "consoles": []string{"uart9"}}}},
		"bad level":       {"default": "admin"},
	} {
		if code, body := b.call("POST", "/api/v1/admin/targets", "", map[string]any{"name": "other", "consoles": con, "access": access}); code != 400 {
			t.Errorf("%s: add answered %d %s", name, code, body)
		}
		if code, body := b.call("PUT", "/api/v1/admin/targets/open", "", b.withRev("open", map[string]any{"name": "open", "consoles": con, "access": access})); code != 400 {
			t.Errorf("%s: edit answered %d %s", name, code, body)
		}
	}
	// Renaming the console a grant names is refused, not silently changed.
	renamed := []map[string]any{{"name": "uart1", "port": dev.Path, "renamed_from": "uart0"}}
	code, body := b.call("PUT", "/api/v1/admin/targets/open", "", b.withRev("open", map[string]any{"name": "open", "consoles": renamed,
		"access": map[string]any{"default": "none", "grants": []map[string]any{{"user": "claude", "level": "operate", "consoles": []string{"uart0"}}}}}))
	if code != 400 || !strings.Contains(string(body), `user \"claude\" is granted console \"uart0\"`) {
		t.Fatalf("renaming a granted console: %d %s", code, body)
	}
}

func waitConnected(t *testing.T, status func() target.Status) {
	t.Helper()
	deadline := time.Now().Add(3 * time.Second)
	for {
		st := status()
		if len(st.Consoles) > 0 && st.Consoles[0].Connected {
			return
		}
		if time.Now().After(deadline) {
			t.Fatalf("console never connected: %+v", st)
		}
		time.Sleep(10 * time.Millisecond)
	}
}

func TestSSHDeviceFromTheWebUI(t *testing.T) {
	b := newEmptyBench(t)
	srv, err := fakessh.Start("root", "board-pw")
	if err != nil {
		t.Fatal(err)
	}
	defer srv.Close()
	agent := agentSecret

	device := map[string]any{"name": "pi-01", "consoles": []map[string]any{{
		"name": "shell", "driver": "ssh", "address": srv.Addr, "user": "root", "password": "board-pw",
		"prompt": `(\S+@[^:\s]+:[^#$]*[#$] |[\w.-]+ # |=> )$`,
	}}, "access": benchAccess}
	added := b.json("POST", "/api/v1/admin/targets", "", device, 201)
	if strings.Contains(fmt.Sprint(added), "board-pw") {
		t.Fatalf("password echoed back: %v", added)
	}
	tg, err := b.app.Registry.Get("pi-01")
	if err != nil {
		t.Fatal(err)
	}
	b.json("POST", "/api/v1/targets/pi-01/control/acquire", agent, nil, 200)
	b.json("POST", "/api/v1/targets/pi-01/connect", agent, nil, 200)
	waitConnected(t, tg.Status)
	if st := tg.Status(); st.Consoles[0].Driver != "ssh" || st.Consoles[0].Port != "root@"+srv.Addr {
		t.Fatalf("status %+v", st.Consoles[0])
	}

	b.json("POST", "/api/v1/targets/pi-01/control/acquire", agent, nil, 200)
	out := b.json("POST", "/api/v1/targets/pi-01/consoles/shell/exec", agent, map[string]any{"cmd": "uname -a"}, 200)
	if !strings.Contains(out["output"].(string), "Linux sshdev") {
		t.Fatalf("exec over ssh: %v", out)
	}

	// The host key was pinned on first use, and the password is never shown.
	deadline := time.Now().Add(3 * time.Second)
	for b.savedTargets()[0].Consoles[0].HostKey == "" {
		if time.Now().After(deadline) {
			t.Fatal("host key was not pinned")
		}
		time.Sleep(20 * time.Millisecond)
	}
	if got := b.savedTargets()[0].Consoles[0].HostKey; got != srv.Fingerprint {
		t.Fatalf("pinned %q, server %q", got, srv.Fingerprint)
	}
	cfg := b.json("GET", "/api/v1/admin/targets/pi-01", "", nil, 200)
	con := cfg["consoles"].([]any)[0].(map[string]any)
	if con["password"] != nil || con["password_set"] != true {
		t.Fatalf("device config leaks or loses the password: %v", con)
	}

	// Editing without retyping the password keeps it.
	b.json("PUT", "/api/v1/admin/targets/pi-01", "", b.withRev("pi-01", map[string]any{"name": "pi-01", "access": benchAccess, "description": "edited", "consoles": []any{con}}), 200)
	if saved := b.savedTargets()[0].Consoles[0]; saved.Password != "board-pw" || saved.HostKey != srv.Fingerprint {
		t.Fatalf("edit lost the password or pin: %+v", saved)
	}
	tg, _ = b.app.Registry.Get("pi-01")
	waitConnected(t, tg.Status)
}

func TestTwoProfilesShareOneSerialPort(t *testing.T) {
	b := newEmptyBench(t)
	dev, err := fakedev.New(800 * time.Millisecond)
	if err != nil {
		t.Skipf("no pty: %v", err)
	}
	defer dev.Close()
	agent := agentSecret
	for _, name := range []string{"board-a", "board-b"} {
		b.json("POST", "/api/v1/admin/targets", "", map[string]any{"name": name, "consoles": []map[string]any{{
			"name": "uart0", "port": dev.Path, "baud": 57600}}, "access": benchAccess}, 201)
	}
	a, _ := b.app.Registry.Get("board-a")
	bb, _ := b.app.Registry.Get("board-b")
	b.json("POST", "/api/v1/targets/board-a/connect", "", nil, 200)
	waitConnected(t, a.Status)
	if c := a.Control(); c.State != "free" {
		t.Fatalf("connecting took control: %+v", c)
	}
	b.json("POST", "/api/v1/targets/board-a/control/acquire", "", nil, 200)

	// The port is in use: the reply names the device that has it.
	b.json("POST", "/api/v1/targets/board-b/control/acquire", agent, nil, 200)
	status, body := b.call("POST", "/api/v1/targets/board-b/connect", agent, nil)
	if status != 409 || !strings.Contains(string(body), `"code":"in_use"`) || !strings.Contains(string(body), `"device":"board-a"`) ||
		!strings.Contains(string(body), dev.Path) {
		t.Fatalf("connect on a port in use: %d %s", status, body)
	}
	// Taking over fails while someone else holds the other device...
	status, body = b.call("POST", "/api/v1/targets/board-b/connect", agent, map[string]any{"take_over": true})
	if status != 409 || !strings.Contains(string(body), `"code":"held"`) {
		t.Fatalf("take over a device someone holds: %d %s", status, body)
	}
	// ...and works once it is free.
	b.json("POST", "/api/v1/targets/board-a/control/release", "", nil, 200)
	if st := b.json("POST", "/api/v1/targets/board-b/connect", agent, map[string]any{"take_over": true}, 200); st["connected"] != true {
		t.Fatalf("take over: %v", st)
	}
	waitConnected(t, bb.Status)
	if a.Connected() {
		t.Fatal("board-a still connected after the take-over")
	}
	evs, _ := a.Events().Since(0)
	last := evs[len(evs)-1]
	if last.Kind != "connection" || last.Actor == nil || last.Actor.Kind != target.KindAgent ||
		last.Detail != "disconnected so that another device can use "+dev.Path {
		t.Fatalf("board-a timeline: %+v", last)
	}

	// Editing a disconnected device leaves it disconnected; editing a
	// connected one reconnects it.
	b.json("PUT", "/api/v1/admin/targets/board-a", "", b.withRev("board-a", map[string]any{"name": "board-a", "access": benchAccess, "description": "spare", "consoles": []map[string]any{{
		"name": "uart0", "port": dev.Path, "baud": 115200}}}), 200)
	a, _ = b.app.Registry.Get("board-a")
	b.json("PUT", "/api/v1/admin/targets/board-b", "", b.withRev("board-b", map[string]any{"name": "board-b", "access": benchAccess, "description": "main", "consoles": []map[string]any{{
		"name": "uart0", "port": dev.Path, "baud": 57600}}}), 200)
	bb, _ = b.app.Registry.Get("board-b")
	waitConnected(t, bb.Status)
	time.Sleep(200 * time.Millisecond)
	if a.Connected() {
		t.Fatal("editing a disconnected device connected it")
	}
}

// TestSerialPortFoundByUSBSerialNumber adds a device whose port name is out
// of date. Connecting finds the adapter by its serial number, and the new
// name is saved and shown; an adapter that is not plugged in is reported
// instead of opening whatever has the old name.
func TestSerialPortFoundByUSBSerialNumber(t *testing.T) {
	dev, err := fakedev.New(time.Second)
	if err != nil {
		t.Skipf("no pty: %v", err)
	}
	defer dev.Close()
	plugged := true
	var mu sync.Mutex
	old := listPorts
	listPorts = func() ([]serial.PortInfo, error) {
		mu.Lock()
		defer mu.Unlock()
		if !plugged {
			return nil, nil
		}
		return []serial.PortInfo{{Name: dev.Path, IsUSB: true, SerialNumber: "A50285BI"}}, nil
	}
	defer func() { listPorts = old }()

	b := newEmptyBench(t)
	b.json("POST", "/api/v1/admin/targets", "", map[string]any{"name": "b1", "consoles": []map[string]any{{
		"name": "uart0", "port": "/dev/ttyUSB-old", "usb_serial": "A50285BI", "baud": 57600}}}, 201)
	b.json("POST", "/api/v1/targets/b1/connect", "", nil, 200)
	tg, _ := b.app.Registry.Get("b1")
	deadline := time.Now().Add(3 * time.Second)
	for !tg.Status().Consoles[0].Connected || b.savedTargets()[0].Consoles[0].Port != dev.Path {
		if time.Now().After(deadline) {
			t.Fatalf("not found by serial number: %+v, saved %+v", tg.Status().Consoles[0], b.savedTargets()[0].Consoles[0])
		}
		time.Sleep(10 * time.Millisecond)
	}
	if got := tg.Status().Consoles[0].Port; got != dev.Path {
		t.Fatalf("status shows port %q, want %q", got, dev.Path)
	}
	if saved := b.savedTargets()[0].Consoles[0]; saved.USBSerial != "A50285BI" {
		t.Fatalf("serial number lost: %+v", saved)
	}
	evs, _ := tg.Events().Since(0)
	found := false
	for _, e := range evs {
		found = found || e.Detail == "USB adapter A50285BI is now "+dev.Path+" (was /dev/ttyUSB-old)"
	}
	if !found {
		t.Fatalf("timeline does not say the adapter moved: %+v", evs)
	}

	b.json("POST", "/api/v1/targets/b1/disconnect", "", nil, 200)
	mu.Lock()
	plugged = false
	mu.Unlock()
	b.json("POST", "/api/v1/targets/b1/connect", "", nil, 200)
	deadline = time.Now().Add(3 * time.Second)
	for !strings.Contains(tg.Status().Consoles[0].LastError, "A50285BI is not plugged in") {
		if time.Now().After(deadline) {
			t.Fatalf("unplugged adapter: %+v", tg.Status().Consoles[0])
		}
		time.Sleep(10 * time.Millisecond)
	}
}

// One board, two ways in: its serial console and an SSH shell. They are one
// device, under one control, not two profiles to switch between.
func TestOneDeviceWithSerialAndSSHConsoles(t *testing.T) {
	b := newEmptyBench(t)
	dev, err := fakedev.New(200 * time.Millisecond)
	if err != nil {
		t.Skipf("no pty: %v", err)
	}
	defer dev.Close()
	dev.Start()
	srv, err := fakessh.Start("root", "board-pw")
	if err != nil {
		t.Fatal(err)
	}
	defer srv.Close()
	agent, human := agentSecret, humanSecret
	prompt := `(\S+@[^:\s]+:[^#$]*[#$] |[\w.-]+ # |=> )$`
	serial := map[string]any{"name": "uart0", "driver": "serial", "port": dev.Path, "baud": 57600, "prompt": prompt}
	ssh := map[string]any{"name": "shell", "driver": "ssh", "address": srv.Addr, "user": "root", "password": "board-pw", "prompt": prompt}
	b.json("POST", "/api/v1/admin/targets", "", map[string]any{"name": "gw-01", "consoles": []any{serial, ssh}, "access": benchAccess}, 201)

	base := "/api/v1/targets/gw-01"
	b.json("POST", base+"/control/acquire", agent, nil, 200)
	b.json("POST", base+"/connect", agent, nil, 200)
	tg, _ := b.app.Registry.Get("gw-01")
	deadline := time.Now().Add(5 * time.Second)
	for {
		cs := tg.Status().Consoles
		if len(cs) == 2 && cs[0].Connected && cs[1].Connected {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("both consoles should be open: %+v", cs)
		}
		time.Sleep(10 * time.Millisecond)
	}
	b.json("POST", base+"/consoles/uart0/expect", agent, map[string]any{"pattern": "root@OpenWrt:/# $", "since": 0, "timeout_ms": 5000}, 200)
	// The first console is the default; the other is named.
	if out := b.json("POST", base+"/consoles/uart0/exec", agent, map[string]any{"cmd": "uname -a"}, 200); !strings.Contains(out["output"].(string), "Linux OpenWrt") {
		t.Fatalf("serial console: %v", out)
	}
	if out := b.json("POST", base+"/consoles/shell/exec", agent, map[string]any{"cmd": "uname -a"}, 200); !strings.Contains(out["output"].(string), "Linux sshdev") {
		t.Fatalf("ssh console: %v", out)
	}
	// One control covers both: a person who takes the board takes both.
	b.json("POST", base+"/control/acquire", human, nil, 200)
	for _, c := range []string{"uart0", "shell"} {
		if code, _ := b.call("POST", base+"/consoles/"+c+"/write", agent, map[string]any{"data": "x"}); code != http.StatusConflict {
			t.Fatalf("the agent typed on %s while a person held the board: %d", c, code)
		}
	}
	b.json("POST", base+"/control/release", human, nil, 200)

	// Editing one console as the web UI does (no password sent) keeps the
	// other's password, and both histories.
	cfg := b.json("GET", "/api/v1/admin/targets/gw-01", "", nil, 200)
	cons := cfg["consoles"].([]any)
	cons[0].(map[string]any)["baud"] = 115200
	b.json("PUT", "/api/v1/admin/targets/gw-01", "", b.withRev("gw-01", map[string]any{"name": "gw-01", "access": benchAccess, "consoles": cons}), 200)
	saved := b.savedTargets()[0].Consoles
	if len(saved) != 2 || saved[0].Baud != 115200 || saved[1].Password != "board-pw" {
		t.Fatalf("after the edit: %+v", saved)
	}
	if out := b.json("GET", base+"/consoles/shell/read?since=0", agent, nil, 200); !strings.Contains(out["data"].(string), "Linux sshdev") {
		t.Fatalf("the ssh console lost its history: %v", out)
	}

	// Removing the SSH console leaves the serial one, with its history.
	b.json("PUT", "/api/v1/admin/targets/gw-01", "", b.withRev("gw-01", map[string]any{"name": "gw-01", "access": benchAccess, "consoles": cons[:1]}), 200)
	tg, _ = b.app.Registry.Get("gw-01")
	if cs := tg.Status().Consoles; len(cs) != 1 || cs[0].Name != "uart0" {
		t.Fatalf("consoles after removing one: %+v", cs)
	}
	if out := b.json("GET", base+"/consoles/uart0/read?since=0", agent, nil, 200); !strings.Contains(out["data"].(string), "Linux OpenWrt") {
		t.Fatalf("the serial console lost its history: %v", out)
	}

	// Two consoles cannot share one serial port or one name.
	twin := map[string]any{"name": "uart1", "driver": "serial", "port": dev.Path}
	if code, body := b.call("PUT", "/api/v1/admin/targets/gw-01", "", b.withRev("gw-01", map[string]any{"name": "gw-01", "access": benchAccess, "consoles": []any{cons[0], twin}})); code != http.StatusBadRequest || !strings.Contains(string(body), "both use") {
		t.Fatalf("two consoles on one port: %d %s", code, body)
	}
	twin["name"], twin["port"] = "uart0", "/dev/ttyUSB9"
	if code, _ := b.call("PUT", "/api/v1/admin/targets/gw-01", "", b.withRev("gw-01", map[string]any{"name": "gw-01", "access": benchAccess, "consoles": []any{cons[0], twin}})); code != http.StatusBadRequest {
		t.Fatalf("two consoles with one name: %d", code)
	}
}

// Renaming a console keeps what belongs to it: its history, its saved
// password and its pinned host key go by the console, not by its name.
func TestRenamingAConsoleKeepsItsHistoryAndPassword(t *testing.T) {
	b := newEmptyBench(t)
	dev, err := fakedev.New(200 * time.Millisecond)
	if err != nil {
		t.Skipf("no pty: %v", err)
	}
	defer dev.Close()
	dev.Login = &fakedev.Credentials{User: "root", Password: "console-pw"}
	dev.Start()
	srv, err := fakessh.Start("root", "board-pw")
	if err != nil {
		t.Fatal(err)
	}
	defer srv.Close()
	agent := agentSecret
	prompt := `(\S+@[^:\s]+:[^#$]*[#$] |[\w.-]+ # |=> )$`
	serial := map[string]any{"name": "uart0", "driver": "serial", "port": dev.Path, "baud": 57600, "prompt": prompt,
		"login": map[string]any{"wake_prompt": "Please press Enter", "user_prompt": "login: $", "user": "root", "password_prompt": "Password: $", "password": "console-pw"}}
	ssh := map[string]any{"name": "shell", "driver": "ssh", "address": srv.Addr, "user": "root", "password": "board-pw", "prompt": prompt}
	b.json("POST", "/api/v1/admin/targets", "", map[string]any{"name": "gw-01", "consoles": []any{serial, ssh}, "access": benchAccess}, 201)
	base := "/api/v1/targets/gw-01"
	b.json("POST", base+"/control/acquire", agent, nil, 200)
	b.json("POST", base+"/connect", agent, nil, 200)
	b.json("POST", base+"/consoles/uart0/expect", agent, map[string]any{"pattern": "root@OpenWrt:/# $", "since": 0, "timeout_ms": 8000}, 200)
	b.json("POST", base+"/consoles/shell/expect", agent, map[string]any{"pattern": `[#$] $`, "since": 0, "timeout_ms": 8000}, 200)
	b.json("POST", base+"/consoles/shell/exec", agent, map[string]any{"cmd": "uname -a"}, 200)

	// The web UI sends the settings back without the passwords, with the
	// new names and where each came from.
	cfg := b.json("GET", "/api/v1/admin/targets/gw-01", "", nil, 200)
	cons := cfg["consoles"].([]any)
	for i, to := range []string{"debug", "ssh"} {
		c := cons[i].(map[string]any)
		c["renamed_from"], c["name"] = c["name"], to
	}
	saved := b.json("PUT", "/api/v1/admin/targets/gw-01", "", b.withRev("gw-01", map[string]any{"name": "gw-01", "access": benchAccess, "consoles": cons}), 200)
	if strings.Contains(fmt.Sprint(saved), "renamed_from") {
		t.Fatalf("renamed_from was saved: %v", saved)
	}
	got := b.savedTargets()[0].Consoles
	if got[0].Name != "debug" || got[1].Name != "ssh" {
		t.Fatalf("names after the rename: %s, %s", got[0].Name, got[1].Name)
	}
	if got[1].Password != "board-pw" || got[1].HostKey != srv.Fingerprint {
		t.Fatalf("the SSH console lost its password or host key: %+v", got[1])
	}
	if got[0].Login == nil || got[0].Login.Password != "console-pw" {
		t.Fatalf("the serial console lost its login password: %+v", got[0].Login)
	}
	if out := b.json("GET", base+"/consoles/ssh/read?since=0", agent, nil, 200); !strings.Contains(out["data"].(string), "Linux sshdev") {
		t.Fatalf("the renamed SSH console lost its history: %v", out)
	}
	if out := b.json("GET", base+"/consoles/debug/read?since=0", agent, nil, 200); !strings.Contains(out["data"].(string), "root@OpenWrt") {
		t.Fatalf("the renamed serial console lost its history: %v", out)
	}
	// It still works: the SSH console logs in again with the kept password.
	b.json("POST", base+"/control/acquire", agent, nil, 200)
	tg, _ := b.app.Registry.Get("gw-01")
	deadline := time.Now().Add(5 * time.Second)
	for !tg.Status().Consoles[1].Connected {
		if time.Now().After(deadline) {
			t.Fatalf("the renamed SSH console did not reconnect: %+v", tg.Status().Consoles[1])
		}
		time.Sleep(10 * time.Millisecond)
	}
	if out := b.json("POST", base+"/consoles/ssh/exec", agent, map[string]any{"cmd": "uname -a"}, 200); !strings.Contains(out["output"].(string), "Linux sshdev") {
		t.Fatalf("exec on the renamed console: %v", out)
	}
	if code, _ := b.call("GET", base+"/consoles/shell/read", agent, nil); code != http.StatusNotFound {
		t.Fatalf("the old name still answers: %d", code)
	}
	evs, _ := tg.Events().Since(0)
	found := false
	for _, e := range evs {
		if strings.Contains(e.Detail, "console shell is now ssh") {
			found = true
		}
	}
	if !found {
		t.Fatal("the timeline does not mention the rename")
	}

	// A rename cannot claim a console that does not exist, and two
	// consoles cannot come from one.
	cons[0].(map[string]any)["renamed_from"] = "nowhere"
	if code, _ := b.call("PUT", "/api/v1/admin/targets/gw-01", "", b.withRev("gw-01", map[string]any{"name": "gw-01", "access": benchAccess, "consoles": cons})); code != http.StatusBadRequest {
		t.Fatalf("renamed from an unknown console: %d", code)
	}
	cons[0].(map[string]any)["renamed_from"] = "ssh"
	cons[1].(map[string]any)["renamed_from"] = "ssh"
	cons[1].(map[string]any)["name"] = "ssh2"
	if code, _ := b.call("PUT", "/api/v1/admin/targets/gw-01", "", b.withRev("gw-01", map[string]any{"name": "gw-01", "access": benchAccess, "consoles": cons})); code != http.StatusBadRequest {
		t.Fatalf("two consoles renamed from one: %d", code)
	}
}
