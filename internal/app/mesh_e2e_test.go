//go:build !windows

package app

import (
	"bytes"
	"context"
	"crypto/ed25519"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/coder/websocket"

	"github.com/lyx10101010/embedded-benchhub/internal/api"
	"github.com/lyx10101010/embedded-benchhub/internal/audit"
	"github.com/lyx10101010/embedded-benchhub/internal/config"
	"github.com/lyx10101010/embedded-benchhub/internal/fakedev"
	"github.com/lyx10101010/embedded-benchhub/internal/target"
)

// remoteBoard is lab-c's board as the REST API of another hub names it.
const remoteBoard = "/api/v1/targets/lab-c%2Fboard-01"

// meshHub is one hub of a meshBench: a bench whose app can be stopped and
// started again on the same address.
type meshHub struct {
	key  string
	addr string
	// ln is the listener of the first start, open from the beginning so
	// the address stays this hub's.
	ln     net.Listener
	cfg    *config.Config // as each start gets it, cloned
	dev    *fakedev.Device
	b      *bench
	cancel context.CancelFunc
}

// meshBench is a few hubs on loopback, linked as a test says.
type meshBench struct {
	t    *testing.T
	keys []string
	hubs map[string]*meshHub
}

// newMeshBenches starts one hub per name in links, each a bench with its
// own simulated board-01, connected, and the harness users, linked by
// links. A hub's name is its key unless its setup renames it (two hubs of
// one name); the setup runs before the links are made, so it cannot set
// them. In each pair the first hub dials and the second accepts. lab-c's
// board lets users of other hubs see nothing unless granted.
func newMeshBenches(t *testing.T, links [][2]string, setup map[string]func(*config.Config, *fakedev.Device)) *meshBench {
	t.Helper()
	mb := &meshBench{t: t, hubs: map[string]*meshHub{}}
	for _, l := range links {
		for _, k := range l {
			if mb.hubs[k] != nil {
				continue
			}
			ln, err := net.Listen("tcp", "127.0.0.1:0")
			if err != nil {
				t.Fatal(err)
			}
			h := &meshHub{key: k, addr: ln.Addr().String(), ln: ln}
			t.Cleanup(func() {
				if h.ln != nil {
					_ = h.ln.Close()
				}
			})
			mb.hubs[k] = h
			mb.keys = append(mb.keys, k)
		}
	}
	for _, k := range mb.keys {
		h := mb.hubs[k]
		dev, err := fakedev.New(1500 * time.Millisecond)
		if err != nil {
			t.Skipf("no pty: %v", err)
		}
		t.Cleanup(func() { _ = dev.Close() })
		h.dev = dev
		access := harnessAccess()
		// alice and claude of every other hub get what the harness
		// users get here.
		access.Grants = append(access.Grants,
			config.Grant{User: "alice@*", Level: "manage"},
			config.Grant{User: "claude@*", Level: "operate"})
		if k == "lab-c" {
			access.Mesh = "none"
		}
		h.cfg = &config.Config{
			Path:   filepath.Join(t.TempDir(), "benchhub.yaml"),
			Listen: h.addr,
			LogDir: filepath.Join(t.TempDir(), "logs"),
			Users:  benchUsers(),
			Mesh:   &config.Mesh{Name: k, Key: config.NewMeshKey()},
			Targets: []config.Target{{
				Name:   "board-01",
				Access: access,
				Consoles: []config.Console{{
					Name: "uart0", Driver: "serial", Port: dev.Path, Baud: 57600, Newline: `\r`,
					Prompt: `(?m)^(root@\S+:\S*# |MT7628 # )$`,
				}},
			}},
		}
		if f := setup[k]; f != nil {
			f(h.cfg, dev)
		}
	}
	// Links are made by ID only, as people make them: each hub learns
	// and saves the other's name when the link comes up.
	for _, l := range links {
		a, b := mb.hubs[l[0]], mb.hubs[l[1]]
		a.cfg.Mesh.Links = append(a.cfg.Mesh.Links, config.Link{ID: hubIDOf(t, b.cfg), Address: b.addr})
		b.cfg.Mesh.Links = append(b.cfg.Mesh.Links, config.Link{ID: hubIDOf(t, a.cfg)})
	}
	for _, k := range mb.keys {
		mb.start(mb.hubs[k])
	}
	mb.waitMesh()
	return mb
}

// hubIDOf is the hub ID of cfg's mesh key.
func hubIDOf(t *testing.T, cfg *config.Config) string {
	t.Helper()
	key, _, err := cfg.Mesh.Identity()
	if err != nil {
		t.Fatal(err)
	}
	return config.HubIDOf(key.Public().(ed25519.PublicKey))
}

// start runs a hub's app on its address and connects its board.
func (mb *meshBench) start(h *meshHub) {
	t := mb.t
	t.Helper()
	ln := h.ln
	h.ln = nil
	deadline := time.Now().Add(5 * time.Second)
	for ln == nil {
		var err error
		if ln, err = net.Listen("tcp", h.addr); err == nil {
			break
		}
		if !errors.Is(err, syscall.EADDRINUSE) || time.Now().After(deadline) {
			t.Fatal(err)
		}
		time.Sleep(50 * time.Millisecond)
	}
	logs := &syncBuffer{}
	a, err := New(h.cfg.Clone(), "test", slog.New(slog.NewTextHandler(logs, nil)))
	if err != nil {
		_ = ln.Close()
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	a.Start(ctx)
	srv := httptest.NewUnstartedServer(a.Handler())
	_ = srv.Listener.Close()
	srv.Listener = ln
	srv.Start()
	h.b = &bench{t: t, dev: h.dev, srv: srv, app: a, log: logs}
	h.cancel = cancel
	name := h.key
	t.Cleanup(func() {
		if t.Failed() {
			t.Logf("log of %s:\n%s", name, logs.String())
		}
		mb.stopHub(h)
	})
	if err := a.connect("board-01", target.Actor{}, false); err != nil {
		t.Fatal(err)
	}
	h.b.waitConnected()
}

// stopHub closes a hub's app and server, if they run.
func (mb *meshBench) stopHub(h *meshHub) {
	if h.cancel == nil {
		return
	}
	h.cancel()
	h.cancel = nil
	h.b.app.Close()
	h.b.srv.CloseClientConnections()
	h.b.srv.Close()
}

// hub is the bench of the hub with key k, as it runs now.
func (mb *meshBench) hub(k string) *bench { return mb.hubs[k].b }

// stop stops hub k.
func (mb *meshBench) stop(k string) { mb.stopHub(mb.hubs[k]) }

// restart starts hub k again, on the same address and board.
func (mb *meshBench) restart(k string) {
	mb.t.Helper()
	mb.start(mb.hubs[k])
}

// waitMesh waits until every hub knows the name of every other hub.
func (mb *meshBench) waitMesh() {
	mb.t.Helper()
	deadline := time.Now().Add(15 * time.Second)
	for _, k := range mb.keys {
		h := mb.hubs[k]
		for _, o := range mb.keys {
			name := mb.hubs[o].cfg.Mesh.Name
			if name == h.cfg.Mesh.Name {
				continue
			}
			for !knows(h.b.app, name) {
				if time.Now().After(deadline) {
					mb.t.Fatalf("%s never heard of %s: %+v", k, name, h.b.app.node.Hubs())
				}
				time.Sleep(20 * time.Millisecond)
			}
		}
	}
}

// knows reports whether a's mesh lists a hub called name.
func knows(a *App, name string) bool {
	for _, h := range a.node.Hubs() {
		if h.Name == name {
			return true
		}
	}
	return false
}

// line3 is lab-a — lab-b — lab-c.
var line3 = [][2]string{{"lab-a", "lab-b"}, {"lab-b", "lab-c"}}

// bootShell powers a hub's board on and waits for its shell.
func bootShell(t *testing.T, b *bench) {
	t.Helper()
	b.dev.Start()
	c, err := board(t, b).Console("uart0")
	if err != nil {
		t.Fatal(err)
	}
	deadline := time.Now().Add(8 * time.Second)
	for {
		data, _, _ := c.Ring().ReadFrom(0, 1<<20)
		if strings.Contains(string(data), "root@OpenWrt") {
			return
		}
		if time.Now().After(deadline) {
			t.Fatalf("no shell: %q", data)
		}
		time.Sleep(20 * time.Millisecond)
	}
}

// setMeshLevel gives users of other hubs level on b's board-01, as the
// device editor does.
func setMeshLevel(t *testing.T, b *bench, level string) {
	t.Helper()
	code, raw := b.do("GET", "/api/v1/admin/targets/board-01", "", nil)
	var device map[string]any
	if err := json.Unmarshal([]byte(raw), &device); code != http.StatusOK || err != nil {
		t.Fatalf("device: %d %s", code, raw)
	}
	acc, _ := device["access"].(map[string]any)
	acc["mesh"] = level
	if code, raw := b.do("PUT", "/api/v1/admin/targets/board-01", "", device); code != http.StatusOK {
		t.Fatalf("saving mesh %s: %d %s", level, code, raw)
	}
	b.waitConnected()
}

// received reads what the simulated board gets from the host for wait.
func received(dev *fakedev.Device, wait time.Duration) string {
	var got []byte
	end := time.Now().Add(wait)
	for time.Now().Before(end) {
		c, err := dev.Next(context.Background(), 20*time.Millisecond)
		if err == nil {
			got = append(got, c)
		}
	}
	return string(got)
}

// sessionLog is what b's session log of board-01 holds today.
func sessionLog(t *testing.T, b *bench) []audit.Entry {
	t.Helper()
	es, err := b.app.LogFor("board-01").Read(audit.Query{Limit: 10000})
	if err != nil {
		t.Fatal(err)
	}
	return es
}

func TestGraceText(t *testing.T) {
	for d, want := range map[time.Duration]string{
		2 * time.Minute:  "2m",
		90 * time.Second: "1m30s",
		time.Hour:        "1h",
		time.Second:      "1s",
		2 * time.Second:  "2s",
		90 * time.Minute: "1h30m",
	} {
		if got := graceText(d); got != want {
			t.Errorf("graceText(%v) = %q, want %q", d, got, want)
		}
	}
}

func TestMeshAgentTwoHops(t *testing.T) {
	mb := newMeshBenches(t, line3, nil)
	a, c := mb.hub("lab-a"), mb.hub("lab-c")
	c.dev.Start()
	cs := a.mcp(agentSecret)
	const tgt = "lab-c/board-01"

	eventually(t, "claude on lab-a lists lab-c/board-01", func() bool {
		out, _ := call(t, cs, "list_targets", nil)
		return strings.Contains(out, `"lab-c/board-01"`)
	})
	if out, isErr := call(t, cs, "acquire_control", map[string]any{"target": tgt, "consoles": []string{"uart0"}}); isErr {
		t.Fatalf("acquire: %s", out)
	}
	if out, isErr := call(t, cs, "console_expect", map[string]any{"target": tgt, "pattern": `root@OpenWrt:/# $`, "since": 0, "timeout_ms": 8000}); isErr {
		t.Fatalf("shell prompt: %s", out)
	}
	out, isErr := call(t, cs, "console_exec", map[string]any{"target": tgt, "cmd": "echo hi"})
	if isErr || !strings.HasSuffix(out, "---\nhi") {
		t.Fatalf("echo hi: %v %q", isErr, out)
	}

	// Arm the autoboot interrupt, then reboot the board a little later.
	type result struct {
		out   string
		isErr bool
	}
	armed := make(chan result, 1)
	go func() {
		out, isErr := call(t, cs, "console_expect_send", map[string]any{
			"target": tgt, "pattern": "Hit any key to stop autoboot", "send": "4", "timeout_ms": 10000,
		})
		armed <- result{out, isErr}
	}()
	time.Sleep(time.Second)
	c.dev.SetPower(false)
	c.dev.SetPower(true)
	r := <-armed
	if r.isErr {
		t.Fatalf("expect_send: %s", r.out)
	}
	if out, isErr := call(t, cs, "console_expect", map[string]any{"target": tgt, "pattern": `MT7628 # $`, "since": 0, "timeout_ms": 5000}); isErr {
		t.Fatalf("bootloader prompt: %s", out)
	}

	// The owner's session log is the record, and names the hub.
	found := false
	for _, e := range sessionLog(t, c) {
		found = found || e.Actor == "agent:claude@lab-a"
	}
	if !found {
		t.Fatalf("lab-c's session log has no entry by agent:claude@lab-a: %+v", sessionLog(t, c))
	}
}

func TestMeshNamesakeBoards(t *testing.T) {
	mb := newMeshBenches(t, line3, nil)
	a, c := mb.hub("lab-a"), mb.hub("lab-c")
	for _, base := range []string{"/api/v1/targets/board-01", remoteBoard} {
		if code, body := a.rest("POST", base+"/control/acquire", humanSecret, map[string]any{"consoles": []string{"uart0"}}); code != http.StatusOK {
			t.Fatalf("alice acquires %s: %d %v", base, code, body)
		}
	}
	if code, body := a.rest("POST", "/api/v1/targets/board-01/consoles/uart0/write", humanSecret, map[string]any{"data": "mark-a"}); code != http.StatusOK {
		t.Fatalf("write to board-01: %d %v", code, body)
	}
	if got := received(a.dev, 500*time.Millisecond); got != "mark-a" {
		t.Fatalf("lab-a's board got %q", got)
	}
	if got := received(c.dev, 200*time.Millisecond); got != "" {
		t.Fatalf("lab-c's board got %q", got)
	}
	if code, body := a.rest("POST", remoteBoard+"/consoles/uart0/write", humanSecret, map[string]any{"data": "mark-c"}); code != http.StatusOK {
		t.Fatalf("write to lab-c/board-01: %d %v", code, body)
	}
	if got := received(c.dev, 500*time.Millisecond); got != "mark-c" {
		t.Fatalf("lab-c's board got %q", got)
	}
	if got := received(a.dev, 200*time.Millisecond); got != "" {
		t.Fatalf("lab-a's board got %q", got)
	}
}

func TestMeshAccessLevels(t *testing.T) {
	mb := newMeshBenches(t, line3, nil)
	a, c := mb.hub("lab-a"), mb.hub("lab-c")
	eventually(t, "alice on lab-a lists lab-c/board-01", func() bool {
		_, raw := a.do("GET", "/api/v1/targets", humanSecret, nil)
		return strings.Contains(raw, `"lab-c/board-01"`)
	})
	if code, raw := a.do("GET", "/api/v1/targets", viewerSecret, nil); code != http.StatusOK || strings.Contains(raw, "lab-c/") {
		t.Fatalf("watcher's list: %d %s", code, raw)
	}
	if code, body := a.rest("GET", remoteBoard, viewerSecret, nil); code != http.StatusNotFound || body["code"] != "not_found" {
		t.Fatalf("watcher gets lab-c/board-01: %d %v", code, body)
	}
	if code, body := a.rest("GET", remoteBoard+"/consoles/uart0/read", viewerSecret, nil); code != http.StatusNotFound || body["code"] != "not_found" {
		t.Fatalf("watcher reads lab-c/board-01: %d %v", code, body)
	}

	setMeshLevel(t, c, "view")
	if code, body := a.rest("GET", remoteBoard+"/consoles/uart0/read", viewerSecret, nil); code != http.StatusOK {
		t.Fatalf("watcher reads with mesh view: %d %v", code, body)
	}
	if code, body := a.rest("POST", remoteBoard+"/consoles/uart0/write", viewerSecret, map[string]any{"data": "x"}); code != http.StatusForbidden || body["code"] != "forbidden" {
		t.Fatalf("watcher writes with mesh view: %d %v", code, body)
	}
	if code, body := a.rest("POST", remoteBoard+"/control/acquire", viewerSecret, nil); code != http.StatusForbidden || body["code"] != "forbidden" {
		t.Fatalf("watcher acquires with mesh view: %d %v", code, body)
	}
}

func TestMeshManagerTakesOver(t *testing.T) {
	mb := newMeshBenches(t, line3, nil)
	a, c := mb.hub("lab-a"), mb.hub("lab-c")
	bootShell(t, c)
	cs := a.mcp(agentSecret)
	const tgt = "lab-c/board-01"
	if out, isErr := call(t, cs, "acquire_control", map[string]any{"target": tgt, "consoles": []string{"uart0"}}); isErr {
		t.Fatalf("acquire: %s", out)
	}
	done := make(chan string, 1)
	go func() {
		out, _ := call(t, cs, "console_exec", map[string]any{"target": tgt, "cmd": "sleep 5", "timeout_ms": 15000})
		done <- out
	}()
	tg := board(t, c)
	claude := target.Actor{Kind: target.KindAgent, Name: "claude", Origin: "lab-a"}
	// Wait until the exec runs at the owner.
	eventually(t, "the exec reached lab-c", func() bool {
		data, _, _ := tg.Consoles()[0].Ring().ReadFrom(0, 1<<20)
		return strings.Contains(string(data), "sleep 5")
	})
	if !tg.Holds(claude, "uart0") {
		t.Fatalf("claude does not hold uart0: %+v", tg.Control())
	}
	if code, body := a.rest("POST", remoteBoard+"/control/acquire", humanSecret, map[string]any{"consoles": []string{"uart0"}}); code != http.StatusOK {
		t.Fatalf("alice takes uart0: %d %v", code, body)
	}
	select {
	case out := <-done:
		if !strings.HasPrefix(out, "[revoked]") {
			t.Fatalf("claude's exec: %q", out)
		}
	case <-time.After(4 * time.Second):
		t.Fatal("claude's exec still runs")
	}
	if h := holderOfConsole(tg, "uart0"); h == nil || h.Name != "alice" || h.Origin != "lab-a" {
		t.Fatalf("uart0 holder: %+v", h)
	}
}

// holderOfConsole is who holds a console of tg, or nil.
func holderOfConsole(tg *target.Target, console string) *target.Actor {
	for _, cc := range tg.Control().Consoles {
		if cc.Name == console {
			return cc.Holder
		}
	}
	return nil
}

func TestMeshBrowserWebSocket(t *testing.T) {
	mb := newMeshBenches(t, line3, map[string]func(*config.Config, *fakedev.Device){
		"lab-c": func(cfg *config.Config, dev *fakedev.Device) { withBootedShell(t)(cfg, dev) },
	})
	a, c := mb.hub("lab-a"), mb.hub("lab-c")
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	code, body := a.rest("POST", "/api/v1/ws-ticket", humanSecret, nil)
	ticket, _ := body["ticket"].(string)
	if code != http.StatusOK || ticket == "" {
		t.Fatalf("ticket: %d %v", code, body)
	}
	url := "ws" + strings.TrimPrefix(a.srv.URL, "http") + "/ws/targets/lab-c%2Fboard-01/consoles/uart0?ticket=" + ticket
	conn, _, err := websocket.Dial(ctx, url, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.CloseNow()
	s := &wsStream{t: t, ctx: ctx, conn: conn}
	s.message("hello")

	c.dev.Start()
	var out []byte
	for !bytes.Contains(out, []byte("U-Boot")) {
		mt, data, err := conn.Read(ctx)
		if err != nil {
			t.Fatalf("waiting for output: %v (got %q)", err, out)
		}
		if mt == websocket.MessageBinary {
			out = append(out, data...)
		}
	}

	tg := board(t, c)
	alice := target.Actor{Kind: target.KindHuman, Name: "alice", Origin: "lab-a"}
	s.send(map[string]any{"type": "input", "data": "x"})
	eventually(t, "alice's typing takes uart0", func() bool { return tg.Holds(alice, "uart0") })
	if h := holderOfConsole(tg, "uart0"); h == nil || h.Name != "alice" || h.Origin != "lab-a" {
		t.Fatalf("uart0 holder: %+v", h)
	}
	if tg.Holds(alice, "shell") || tg.Holds(alice, "") {
		t.Fatalf("typing took more than uart0: %+v", tg.Control())
	}
	s.send(map[string]any{"type": "take", "scope": "board"})
	eventually(t, "alice holds the board", func() bool { return tg.Holds(alice, "") })
	if h := tg.Control().Holder; h == nil || h.Origin != "lab-a" {
		t.Fatalf("board holder: %+v", h)
	}
}

// lab-a's administrator reaches lab-c's board as an ordinary user of lab-a:
// the board's mesh level decides, and being an administrator, even of the
// same name on lab-c, gives nothing there.
func TestMeshAdministratorArrivesAsUser(t *testing.T) {
	mb := newMeshBenches(t, line3, nil)
	a, c := mb.hub("lab-a"), mb.hub("lab-c")
	if code, body := a.admin("GET", remoteBoard, nil); code != http.StatusNotFound || body["code"] != "not_found" {
		t.Fatalf("lab-a's administrator with mesh none: %d %v", code, body)
	}
	if code, body := a.admin("POST", remoteBoard+"/control/acquire", map[string]any{"consoles": []string{"uart0"}}); code != http.StatusNotFound {
		t.Fatalf("lab-a's administrator acquires with mesh none: %d %v", code, body)
	}
	setMeshLevel(t, c, "operate")
	if code, body := a.admin("POST", remoteBoard+"/control/acquire", map[string]any{"consoles": []string{"uart0"}}); code != http.StatusOK {
		t.Fatalf("lab-a's administrator acquires with mesh operate: %d %v", code, body)
	}
	code, st := c.admin("GET", "/api/v1/targets/board-01", nil)
	ctl, _ := st["control"].(map[string]any)
	if code != http.StatusOK || ctl == nil {
		t.Fatalf("lab-c's status: %d %v", code, st)
	}
	h, _ := consoleAt(t, ctl, 0)["holder"].(map[string]any)
	if h["name"] != adminName || h["origin"] != "lab-a" || h["kind"] != "human" {
		t.Fatalf("lab-c's holder of uart0: %v", ctl)
	}
	if _, ok := h["admin"]; ok {
		t.Fatalf("lab-a's administrator is an administrator on lab-c: %v", h)
	}
	if code, who := a.admin("GET", "/api/v1/whoami", nil); code != http.StatusOK || who["hub"] != "lab-a" {
		t.Fatalf("whoami on lab-a: %d %v", code, who)
	}
}

// claudeAt is the agent claude of lab-a, as lab-c knows it.
var claudeAt = target.Actor{Kind: target.KindAgent, Name: "claude", Origin: "lab-a"}

func TestMeshLinkDropKeepsControlForGrace(t *testing.T) {
	t.Run("released after the grace", testGraceRunsOut)
	t.Run("kept when the link is back within the grace", testLinkBackWithinGrace)
}

// testGraceRunsOut: lab-b stops while lab-a's claude runs a command on
// lab-c. The command fails at once; the console stays claude's for the
// grace, then is released. lab-c's own claude keeps what it holds.
func testGraceRunsOut(t *testing.T) {
	mb := newMeshBenches(t, line3, map[string]func(*config.Config, *fakedev.Device){
		"lab-c": func(cfg *config.Config, dev *fakedev.Device) {
			cfg.Mesh.HolderGrace = "2s"
			withBootedShell(t)(cfg, dev)
		},
	})
	a, c := mb.hub("lab-a"), mb.hub("lab-c")
	bootShell(t, c)
	tg := board(t, c)
	// lab-c's own claude holds shell: the same name, another hub's
	// user. It keeps what it holds when lab-a's claude loses its.
	localClaude := target.Actor{Kind: target.KindAgent, Name: "claude"}
	if code, body := c.rest("POST", "/api/v1/targets/board-01/control/acquire", agentSecret, map[string]any{"consoles": []string{"shell"}}); code != http.StatusOK {
		t.Fatalf("lab-c's claude acquires shell: %d %v", code, body)
	}
	cs := a.mcp(agentSecret)
	const tgt = "lab-c/board-01"
	if out, isErr := call(t, cs, "acquire_control", map[string]any{"target": tgt, "consoles": []string{"uart0"}}); isErr {
		t.Fatalf("acquire: %s", out)
	}
	if h := holderOfConsole(tg, "uart0"); h == nil || h.Origin != "lab-a" {
		t.Fatalf("uart0 holder: %+v", h)
	}
	done := make(chan string, 1)
	go func() {
		out, _ := call(t, cs, "console_exec", map[string]any{"target": tgt, "cmd": "sleep 10", "timeout_ms": 20000})
		done <- out
	}()
	eventually(t, "the exec reached lab-c", func() bool {
		data, _, _ := tg.Consoles()[0].Ring().ReadFrom(0, 1<<20)
		return strings.Contains(string(data), "sleep 10")
	})
	mb.stop("lab-b")
	select {
	case out := <-done:
		if !strings.HasPrefix(out, "[mesh_unreachable]") {
			t.Fatalf("claude's exec when lab-b stopped: %q", out)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("claude's exec still runs after lab-b stopped")
	}
	stopped := time.Now()
	time.Sleep(time.Second)
	if !tg.Holds(claudeAt, "uart0") {
		t.Fatalf("lab-a's claude lost uart0 within the grace: %+v", tg.Control())
	}
	for holderOfConsole(tg, "uart0") != nil {
		if time.Since(stopped) > 5*time.Second {
			t.Fatalf("uart0 still held 5 s after lab-b stopped: %+v", tg.Control())
		}
		time.Sleep(20 * time.Millisecond)
	}
	if h := holderOfConsole(tg, "shell"); h == nil || !h.Same(localClaude) || h.Origin != "" {
		t.Fatalf("lab-c's claude lost shell: %+v", tg.Control())
	}
	// The holder goes before the release's entries are written: wait for
	// them.
	var release *target.Event
	eventually(t, "a timeline entry for the release", func() bool {
		evs, _ := tg.Events().Since(0)
		for _, e := range evs {
			if e.Kind == "control" && e.Detail == "control released: lab-a unreachable for 2s" {
				release = &e
				return true
			}
		}
		return false
	})
	if release.Actor == nil || release.Actor.Origin != "lab-a" {
		t.Errorf("the release names %+v", release.Actor)
	}
	const want = "released holders of lab-a on board-01"
	eventually(t, "lab-c's mesh activity has "+want, func() bool {
		acts, _ := c.app.meshEvents.Since(0)
		return slices.ContainsFunc(acts, func(e target.Event) bool { return e.Kind == "mesh" && e.Detail == want })
	})
	eventually(t, "lab-c's _mesh log has "+want, func() bool {
		es, err := c.app.meshLog.Read(audit.Query{Limit: 10000})
		return err == nil && slices.ContainsFunc(es, func(e audit.Entry) bool { return e.Data == want })
	})
	if _, err := os.Stat(filepath.Join(c.app.cfg.ResolvedLogDir(), meshLogName)); err != nil {
		t.Fatalf("no %s folder: %v", meshLogName, err)
	}
}

// testLinkBackWithinGrace: lab-b stops and starts again well within
// lab-c's grace, and lab-a's claude still holds the console.
func testLinkBackWithinGrace(t *testing.T) {
	mb := newMeshBenches(t, line3, map[string]func(*config.Config, *fakedev.Device){
		"lab-c": func(cfg *config.Config, _ *fakedev.Device) { cfg.Mesh.HolderGrace = "30s" },
	})
	a, c := mb.hub("lab-a"), mb.hub("lab-c")
	cs := a.mcp(agentSecret)
	if out, isErr := call(t, cs, "acquire_control", map[string]any{"target": "lab-c/board-01", "consoles": []string{"uart0"}}); isErr {
		t.Fatalf("acquire: %s", out)
	}
	tg := board(t, c)
	mb.stop("lab-b")
	eventually(t, "lab-c lost lab-a", func() bool { return !c.app.node.Reachable("lab-a") })
	time.Sleep(time.Second)
	mb.restart("lab-b")
	deadline := time.Now().Add(15 * time.Second)
	// Both ways: the release below goes from lab-a to lab-c.
	for !c.app.node.Reachable("lab-a") || !a.app.node.Reachable("lab-c") {
		if time.Now().After(deadline) {
			t.Fatal("lab-a and lab-c never reached each other again")
		}
		time.Sleep(20 * time.Millisecond)
	}
	if !tg.Holds(claudeAt, "uart0") {
		t.Fatalf("lab-a's claude lost uart0 though lab-a came back within the grace: %+v", tg.Control())
	}
	if out, isErr := call(t, cs, "release_control", map[string]any{"target": "lab-c/board-01"}); isErr {
		t.Fatalf("release after the link came back: %s", out)
	}
	if tg.Control().State != "free" {
		t.Fatalf("control after the release: %+v", tg.Control())
	}
}

// When the owner narrows a link's users, a holder from that hub who is
// no longer allowed is released at once, not left to the idle release.
// Everyone else keeps what they hold: lab-c's own user of the same name,
// the same name from another hub, and users of a link that allows all.
func TestNarrowedLinkReleasesHolder(t *testing.T) {
	mb := newMeshBenches(t, [][2]string{{"lab-b", "lab-c"}}, map[string]func(*config.Config, *fakedev.Device){
		"lab-c": func(cfg *config.Config, _ *fakedev.Device) {
			for _, name := range []string{"local", "same-name", "open-link"} {
				dev, err := fakedev.New(100 * time.Millisecond)
				if err != nil {
					t.Skipf("no pty: %v", err)
				}
				t.Cleanup(func() { _ = dev.Close() })
				cfg.Targets[0].Consoles = append(cfg.Targets[0].Consoles, config.Console{
					Name: name, Driver: "serial", Port: dev.Path, Baud: 57600, Newline: `\r`,
				})
			}
		},
	})
	b, c := mb.hub("lab-b"), mb.hub("lab-c")
	// lab-c's link to lab-b was made by ID; lab-b's name is the one it
	// presented, learned and saved.
	if l, ok := savedMesh(t, c).LinkByID(hubIDOf(t, mb.hubs["lab-b"].cfg)); !ok || l.Name != "lab-b" {
		t.Fatalf("lab-c's saved link to lab-b: %+v", l)
	}
	claudeB := target.Actor{Kind: target.KindAgent, Name: "claude", Origin: "lab-b"}
	if out, isErr := call(t, b.mcp(agentSecret), "acquire_control", map[string]any{"target": "lab-c/board-01", "consoles": []string{"uart0"}}); isErr {
		t.Fatalf("acquire: %s", out)
	}
	tg := board(t, c)
	// lab-a has a link to lab-c that allows everyone; it need not be up.
	if _, err := c.app.changeMesh(func(cfg *config.Config) error {
		cfg.Mesh.Links = append(cfg.Mesh.Links, config.Link{ID: "00000000000000000000000000000001", Name: "lab-a"})
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	kept := map[string]target.Actor{
		"local":     {Kind: target.KindAgent, Name: "claude"},
		"same-name": claudeAt,
		"open-link": {Kind: target.KindHuman, Name: "alice", Origin: "lab-a"},
	}
	for console, a := range kept {
		if _, err := tg.Acquire(a, []string{console}); err != nil {
			t.Fatalf("%s acquires %s: %v", a, console, err)
		}
	}
	// An empty list allows everyone, and so does a list that still holds
	// claude.
	for _, users := range [][]string{{}, {"claude", "alice"}} {
		if _, err := c.app.UpdateLink("lab-b", api.LinkUpdate{Users: &users}); err != nil {
			t.Fatal(err)
		}
		if !tg.Holds(claudeB, "uart0") {
			t.Fatalf("claude lost uart0 to users %v, which allow it: %+v", users, tg.Control())
		}
	}
	if _, err := c.app.UpdateLink("lab-b", api.LinkUpdate{Users: &[]string{"alice"}}); err != nil {
		t.Fatal(err)
	}
	if h := holderOfConsole(tg, "uart0"); h != nil {
		t.Fatalf("uart0 still held by %+v after lab-b may no longer speak for claude", h)
	}
	for console, a := range kept {
		if !tg.Holds(a, console) {
			t.Errorf("%s lost %s when lab-b's link narrowed: %+v", a, console, tg.Control())
		}
	}
	evs, _ := tg.Events().Since(0)
	const want = "control released: lab-b may no longer speak for claude here"
	if !slices.ContainsFunc(evs, func(e target.Event) bool {
		return e.Kind == "control" && e.Detail == want && e.Actor != nil && e.Actor.Same(claudeB)
	}) {
		t.Fatalf("no timeline entry %q: %+v", want, evs)
	}
	if n := len(slices.DeleteFunc(evs, func(e target.Event) bool {
		return e.Kind != "control" || !strings.HasPrefix(e.Detail, "control released")
	})); n != 1 {
		t.Fatalf("%d releases, want 1: %+v", n, evs)
	}
}

// A narrowed link releases the holders of the hub on it by the name that
// hub presents on the live link, not by a saved name that went stale: a
// holder of the stale name, another hub, keeps its console.
func TestNarrowedLinkUsesLiveName(t *testing.T) {
	mb := newMeshBenches(t, [][2]string{{"lab-b", "lab-c"}}, map[string]func(*config.Config, *fakedev.Device){
		"lab-c": func(cfg *config.Config, _ *fakedev.Device) {
			dev, err := fakedev.New(100 * time.Millisecond)
			if err != nil {
				t.Skipf("no pty: %v", err)
			}
			t.Cleanup(func() { _ = dev.Close() })
			cfg.Targets[0].Consoles = append(cfg.Targets[0].Consoles, config.Console{
				Name: "other", Driver: "serial", Port: dev.Path, Baud: 57600, Newline: `\r`,
			})
		},
	})
	c := mb.hub("lab-c")
	idB := hubIDOf(t, mb.hubs["lab-b"].cfg)
	waitUntil(t, 5*time.Second, "lab-b's name saved", func() bool {
		l, ok := savedMesh(t, c).LinkByID(idB)
		return ok && l.Name == "lab-b"
	})
	// The saved name goes stale; the live link still presents lab-b.
	if _, err := c.app.changeMesh(func(cfg *config.Config) error {
		l, _ := cfg.Mesh.LinkByID(idB)
		l.Name = "lab-old"
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	tg := board(t, c)
	claudeB := target.Actor{Kind: target.KindAgent, Name: "claude", Origin: "lab-b"}
	claudeOld := target.Actor{Kind: target.KindAgent, Name: "claude", Origin: "lab-old"}
	if _, err := tg.Acquire(claudeB, []string{"uart0"}); err != nil {
		t.Fatal(err)
	}
	if _, err := tg.Acquire(claudeOld, []string{"other"}); err != nil {
		t.Fatal(err)
	}
	if _, err := c.app.UpdateLink(idB, api.LinkUpdate{Users: &[]string{"alice"}}); err != nil {
		t.Fatal(err)
	}
	if tg.Holds(claudeB, "uart0") {
		t.Errorf("claude of lab-b kept uart0: %+v", tg.Control())
	}
	if !tg.Holds(claudeOld, "other") {
		t.Errorf("claude of lab-old lost its console: %+v", tg.Control())
	}
}

// Links made by ID learn and save the name the other hub presents, and
// saving it does not restart them.
func TestLearnedNameDoesNotRestartLink(t *testing.T) {
	mb := newMeshBenches(t, [][2]string{{"lab-a", "lab-b"}}, nil)
	a, b := mb.hub("lab-a"), mb.hub("lab-b")
	idA, idB := hubIDOf(t, mb.hubs["lab-a"].cfg), hubIDOf(t, mb.hubs["lab-b"].cfg)
	waitUntil(t, 5*time.Second, "both names saved", func() bool {
		la, okA := savedMesh(t, a).LinkByID(idB)
		lb, okB := savedMesh(t, b).LinkByID(idA)
		return okA && okB && la.Name == "lab-b" && lb.Name == "lab-a"
	})
	time.Sleep(300 * time.Millisecond)
	for k, h := range map[string]*bench{"lab-a": a, "lab-b": b} {
		var ups, downs int
		for _, e := range h.app.MeshActivity() {
			switch {
			case strings.Contains(e.Detail, " up ("):
				ups++
			case strings.Contains(e.Detail, " down"):
				downs++
			}
		}
		if ups != 1 || downs != 0 {
			t.Errorf("%s: %d links up, %d down: %+v", k, ups, downs, h.app.MeshActivity())
		}
	}
	// The saved name names the link.
	if _, err := b.app.UpdateLink("lab-a", api.LinkUpdate{}); err != nil {
		t.Fatalf("the link by its learned name: %v", err)
	}
}

// Editing a link's users, narrower or wider, keeps it up: the users are
// checked per request.
func TestUsersEditDoesNotRestartLink(t *testing.T) {
	mb := newMeshBenches(t, [][2]string{{"lab-a", "lab-b"}}, nil)
	b := mb.hub("lab-b")
	ups := func() int {
		n := 0
		for _, e := range b.app.MeshActivity() {
			if strings.Contains(e.Detail, " up (") {
				n++
			}
		}
		return n
	}
	waitUntil(t, 5*time.Second, "lab-b logs the link up", func() bool { return ups() == 1 })
	var since time.Time
	for _, l := range b.app.node.Links() {
		since = l.Since
	}
	for _, users := range [][]string{{"alice"}, {"alice", "claude"}, {}} {
		info, err := b.app.UpdateLink("lab-a", api.LinkUpdate{Users: &users})
		if err != nil {
			t.Fatal(err)
		}
		if info.State != "connected" || !info.Since.Equal(since) {
			t.Fatalf("after users %v: %+v", users, info)
		}
	}
	time.Sleep(300 * time.Millisecond)
	for _, e := range b.app.MeshActivity() {
		if strings.Contains(e.Detail, " down") {
			t.Fatalf("the link went down: %+v", b.app.MeshActivity())
		}
	}
	if n := ups(); n != 1 {
		t.Fatalf("%d links up", n)
	}
}

// meshHubs is GET /api/v1/mesh/hubs on b as alice.
func meshHubs(t *testing.T, b *bench) map[string]map[string]any {
	t.Helper()
	code, raw := b.do("GET", "/api/v1/mesh/hubs", humanSecret, nil)
	var hubs []map[string]any
	if err := json.Unmarshal([]byte(raw), &hubs); code != http.StatusOK || err != nil {
		t.Fatalf("mesh hubs: %d %s", code, raw)
	}
	out := map[string]map[string]any{}
	for _, h := range hubs {
		name, _ := h["name"].(string)
		out[name] = h
	}
	return out
}

// pathOf is a hub's path as GET /api/v1/mesh/hubs gives it, joined.
func pathOf(h map[string]any) string {
	var parts []string
	ps, _ := h["path"].([]any)
	for _, p := range ps {
		s, _ := p.(string)
		parts = append(parts, s)
	}
	return strings.Join(parts, ",")
}

func TestMeshTriangle(t *testing.T) {
	mb := newMeshBenches(t, [][2]string{{"lab-a", "lab-b"}, {"lab-b", "lab-c"}, {"lab-a", "lab-c"}}, nil)
	a := mb.hub("lab-a")
	eventually(t, "lab-a reaches lab-c directly", func() bool { return pathOf(meshHubs(t, a)["lab-c"]) == "lab-c" })

	a.app.mu.Lock()
	m := a.app.cfg.Mesh.Clone()
	a.app.mu.Unlock()
	l, err := m.FindLink("lab-c")
	if err != nil {
		t.Fatal(err)
	}
	l.Off = true
	if err := a.app.node.SetConfig(*m); err != nil {
		t.Fatal(err)
	}
	eventually(t, "lab-a reaches lab-c through lab-b", func() bool { return pathOf(meshHubs(t, a)["lab-c"]) == "lab-b,lab-c" })
	if code, body := a.rest("GET", remoteBoard+"/consoles/uart0/read", humanSecret, nil); code != http.StatusOK {
		t.Fatalf("alice reads lab-c/board-01 through lab-b: %d %v", code, body)
	}
}

func TestMeshSameNameConflict(t *testing.T) {
	mb := newMeshBenches(t, [][2]string{{"lab-a", "lab-b"}, {"lab-a", "lab-d"}, {"lab-b", "lab-c"}, {"lab-d", "lab-c2"}},
		map[string]func(*config.Config, *fakedev.Device){
			"lab-c2": func(cfg *config.Config, _ *fakedev.Device) { cfg.Mesh.Name = "lab-c" },
		})
	a := mb.hub("lab-a")
	eventually(t, "lab-a sees two hubs called lab-c", func() bool { return meshHubs(t, a)["lab-c"]["state"] == "conflict" })
	if code, body := a.rest("GET", remoteBoard, humanSecret, nil); code != http.StatusConflict || body["code"] != "mesh_conflict" {
		t.Fatalf("lab-c/board-01 on lab-a: %d %v", code, body)
	}
	acts, _ := a.app.meshEvents.Since(0)
	if !slices.ContainsFunc(acts, func(e target.Event) bool { return strings.Contains(e.Detail, `two hubs are called "lab-c"`) }) {
		t.Fatalf("lab-a's mesh activity: %+v", acts)
	}
}

func TestMeshFlashPowerSerialFlash(t *testing.T) {
	tools := fakeJLink(t)
	esptool, state := withEsptool(t)
	mb := newMeshBenches(t, line3, map[string]func(*config.Config, *fakedev.Device){
		"lab-c": func(cfg *config.Config, dev *fakedev.Device) {
			withRelay(t)(cfg, dev)
			esptool(cfg, dev)
			cfg.Targets[0].Probe = &config.Probe{Device: "nRF54L10_M33", ToolsDir: tools}
			if err := config.NormalizeTarget(&cfg.Targets[0]); err != nil {
				t.Fatal(err)
			}
		},
	})
	a, c := mb.hub("lab-a"), mb.hub("lab-c")
	tg := board(t, c)
	waitProbe(t, tg, "ready")
	c.dev.Start()
	upload := func(path, name, body string) map[string]any {
		t.Helper()
		req, _ := http.NewRequest("POST", a.srv.URL+path+"?name="+name, strings.NewReader(body))
		req.Header.Set("Authorization", "Bearer "+humanSecret)
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer resp.Body.Close()
		data, _ := io.ReadAll(resp.Body)
		m := map[string]any{}
		_ = json.Unmarshal(data, &m)
		if resp.StatusCode != http.StatusCreated || m["id"] == nil {
			t.Fatalf("upload to %s: %d %s", path, resp.StatusCode, data)
		}
		return m
	}
	if code, body := a.rest("POST", remoteBoard+"/control/acquire", humanSecret, nil); code != http.StatusOK {
		t.Fatalf("alice acquires: %d %v", code, body)
	}

	f := upload(remoteBoard+"/probe/files", "app.bin", "FIRMWARE-MESH")
	if code, body := a.rest("POST", remoteBoard+"/probe/flash", humanSecret, map[string]any{"file_id": f["id"], "address": "0x2000"}); code != http.StatusOK || body["ok"] != true {
		t.Fatalf("probe flash: %d %v", code, body)
	}
	if code, body := a.rest("GET", remoteBoard+"/probe/memory?address=0x2000&length=13", humanSecret, nil); code != http.StatusOK || body["hex"] != "4649524d574152452d4d455348" {
		t.Fatalf("memory after the flash: %d %v", code, body)
	}

	if code, body := a.rest("POST", remoteBoard+"/power/cycle", humanSecret, map[string]any{"off_ms": 200}); code != http.StatusOK || body["state"] != "on" {
		t.Fatalf("power cycle: %d %v", code, body)
	}

	boot := upload(remoteBoard+"/files", "bootloader.bin", "BOOTLOADER")
	flash := map[string]any{"files": []any{map[string]any{"file_id": boot["id"], "address": "0x0"}}}
	if code, body := a.rest("POST", remoteBoard+"/consoles/uart0/flash", humanSecret, flash); code != http.StatusOK {
		t.Fatalf("serial flash: %d %v", code, body)
	}
	if got, _ := os.ReadFile(filepath.Join(state, "flash-0x0.bin")); string(got) != "BOOTLOADER" {
		t.Fatalf("esptool wrote %q", got)
	}

	// The power cycle with a reply to the countdown is the agent's; lab-a
	// has no relay and offers the power tools for lab-c's.
	if code, body := a.rest("POST", remoteBoard+"/control/release", humanSecret, nil); code != http.StatusOK {
		t.Fatalf("alice releases: %d %v", code, body)
	}
	cs := a.mcp(agentSecret)
	const tgt = "lab-c/board-01"
	if out, isErr := call(t, cs, "acquire_control", map[string]any{"target": tgt}); isErr {
		t.Fatalf("claude acquires: %s", out)
	}
	out, isErr := call(t, cs, "power_cycle", map[string]any{
		"target": tgt, "off_ms": 200, "expect": "Hit any key to stop autoboot", "send": "4", "timeout_ms": 5000,
	})
	if isErr || !strings.Contains(out, `"state": "on"`) || !strings.Contains(out, "matched") {
		t.Fatalf("power_cycle with expect: %s", out)
	}
	if out, isErr := call(t, cs, "console_expect", map[string]any{"target": tgt, "pattern": `MT7628 # $`, "since": 0, "timeout_ms": 5000}); isErr {
		t.Fatalf("no bootloader prompt: %s", out)
	}
}

func TestMeshForwardedMCP(t *testing.T) {
	mb := newMeshBenches(t, line3, map[string]func(*config.Config, *fakedev.Device){
		// lab-a offers the power tools for its own relay.
		"lab-a": func(cfg *config.Config, dev *fakedev.Device) { withRelay(t)(cfg, dev) },
		"lab-c": func(cfg *config.Config, dev *fakedev.Device) {
			withRelay(t)(cfg, dev)
			cfg.MCPToolsOff = []string{"power"}
		},
	})
	a := mb.hub("lab-a")
	cs := a.mcp(agentSecret)
	out, isErr := call(t, cs, "power_cycle", map[string]any{"target": "lab-c/board-01"})
	if !isErr || out != "[tool_off] lab-c does not offer the power tools to agents" {
		t.Fatalf("power_cycle on lab-c: %v %q", isErr, out)
	}
	out, isErr = call(t, cs, "ble_scan", map[string]any{"target": "lab-c/board-01"})
	if !isErr || !strings.HasPrefix(out, "[bad_request]") {
		t.Fatalf("ble_scan on lab-c: %v %q", isErr, out)
	}
}

func TestEdgeOffersGroupsOfLinkedHubs(t *testing.T) {
	mb := newMeshBenches(t, line3, map[string]func(*config.Config, *fakedev.Device){
		"lab-c": func(cfg *config.Config, dev *fakedev.Device) { withRelay(t)(cfg, dev) },
	})
	a := mb.hub("lab-a")
	if slices.Contains(a.app.localGroups(), "power") {
		t.Fatalf("lab-a has no relay but offers power itself: %v", a.app.localGroups())
	}
	eventually(t, "claude on lab-a is offered power_cycle", func() bool {
		names, _ := a.toolNamesAs(agentSecret)
		return slices.Contains(names, "power_cycle")
	})
	if code, body := a.admin("PATCH", "/api/v1/admin/settings", map[string]any{"mcp_tools_off": []string{"power"}}); code != http.StatusOK {
		t.Fatalf("turning power off on lab-a: %d %v", code, body)
	}
	if names, _ := a.toolNamesAs(agentSecret); slices.Contains(names, "power_cycle") {
		t.Fatalf("power_cycle offered though lab-a turned power off: %v", names)
	}
	out, isErr := call(t, a.mcp(agentSecret), "power_cycle", map[string]any{"target": "lab-c/board-01"})
	if !isErr || !strings.HasPrefix(out, "[tool_off] the power tools are turned off for agents on this hub") {
		t.Fatalf("power_cycle on lab-c with power off on lab-a: %v %q", isErr, out)
	}
}

// The MCP server that serves users of other hubs is never on the public
// port: there /mcp still needs a token, and keeps the SDK's check of the
// Host header against DNS rebinding.
func TestPublicMCPIsNotTheMeshOne(t *testing.T) {
	mb := newMeshBenches(t, [][2]string{{"lab-a", "lab-c"}}, nil)
	a := mb.hub("lab-a")
	initialize := `{"jsonrpc":"2.0","id":1,"method":"initialize","params":{"protocolVersion":"2025-06-18","capabilities":{},"clientInfo":{"name":"t","version":"0"}}}`
	post := func(host, token string, hdr map[string]string) (int, string) {
		req, _ := http.NewRequest("POST", a.srv.URL+"/mcp", strings.NewReader(initialize))
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("Accept", "application/json, text/event-stream")
		if host != "" {
			req.Host = host
		}
		if token != "" {
			req.Header.Set("Authorization", "Bearer "+token)
		}
		for k, v := range hdr {
			req.Header.Set(k, v)
		}
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer resp.Body.Close()
		data, _ := io.ReadAll(resp.Body)
		return resp.StatusCode, string(data)
	}
	if code, raw := post("", agentSecret, nil); code != http.StatusOK {
		t.Fatalf("claude's initialize: %d %s", code, raw)
	}
	if code, raw := post("rebound.example:80", agentSecret, nil); code != http.StatusForbidden || !strings.Contains(raw, "Host") {
		t.Fatalf("initialize with a foreign Host: %d %s", code, raw)
	}
	claim := map[string]string{
		"Benchhub-Mesh-To": "lab-a", "Benchhub-Mesh-User": "alice", "Benchhub-Mesh-Kind": "human",
		"Benchhub-Mesh-Origin": "lab-c", "Benchhub-Mesh-Via": "lab-c",
	}
	if code, raw := post("", "", claim); code != http.StatusUnauthorized {
		t.Fatalf("initialize with mesh headers and no token: %d %s", code, raw)
	}
}

// A hub in no mesh has no other hubs: a board named hub/board is not
// found, as any unknown board, over REST and MCP alike.
func TestNoMeshHasNoOtherHubs(t *testing.T) {
	b := newBench(t)
	if code, body := b.rest("GET", remoteBoard, humanSecret, nil); code != http.StatusNotFound || body["code"] != "not_found" {
		t.Fatalf("lab-c/board-01 on a hub in no mesh: %d %v", code, body)
	}
	if out, isErr := call(t, b.mcp(agentSecret), "status", map[string]any{"target": "lab-c/board-01"}); !isErr || !strings.Contains(out, "not_found") {
		t.Fatalf("status of lab-c/board-01 on a hub in no mesh: %v %s", isErr, out)
	}
	if code, raw := b.do("GET", "/api/v1/mesh/hubs", humanSecret, nil); code != http.StatusOK || strings.TrimSpace(raw) != "[]" {
		t.Fatalf("mesh hubs on a hub in no mesh: %d %s", code, raw)
	}
	if code, _ := b.do("GET", "/mesh/v1/link", "", nil); code == http.StatusSwitchingProtocols || code == http.StatusOK {
		t.Fatalf("a hub in no mesh accepts links: %d", code)
	}
}
