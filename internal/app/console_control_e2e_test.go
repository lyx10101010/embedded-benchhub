//go:build !windows

package app

import (
	"context"
	"encoding/json"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/coder/websocket"

	"github.com/lyx10101010/embedded-benchhub/internal/config"
	"github.com/lyx10101010/embedded-benchhub/internal/fakedev"
	"github.com/lyx10101010/embedded-benchhub/internal/target"
)

// withShellConsole gives board-01 a second console, shell, on another
// simulated device. The board's consoles are uart0, then shell.
func withShellConsole(t *testing.T) func(*config.Config, *fakedev.Device) {
	return func(cfg *config.Config, _ *fakedev.Device) {
		second, err := fakedev.New(time.Second)
		if err != nil {
			t.Skipf("no pty: %v", err)
		}
		t.Cleanup(func() { _ = second.Close() })
		t0 := &cfg.Targets[0]
		t0.Consoles = append(t0.Consoles, config.Console{Name: "shell", Driver: "serial", Port: second.Path, Baud: 57600, Newline: `\r`})
	}
}

// consoleAt returns the consoles array of a control body.
func consoleAt(t *testing.T, body map[string]any, i int) map[string]any {
	t.Helper()
	cs, _ := body["consoles"].([]any)
	if i >= len(cs) {
		t.Fatalf("no console %d in %v", i, body)
	}
	return cs[i].(map[string]any)
}

// holderName is the name of a control body's or console's holder, or "".
func holderName(m map[string]any) string {
	h, _ := m["holder"].(map[string]any)
	n, _ := h["name"].(string)
	return n
}

// The body of acquire and release names the consoles; no body, an empty
// body and an empty list mean the whole board.
func TestAcquireConsolesBody(t *testing.T) {
	b := newDisconnectedBench(t, withShellConsole(t))
	const base = "/api/v1/targets/board-01/control/"

	code, body := b.rest("POST", base+"acquire", humanSecret, map[string]any{"consoles": []string{"shell"}})
	if code != 200 || body["state"] != "partial" {
		t.Fatalf("acquire shell: %d %v", code, body)
	}
	if holderName(body) != "" || holderName(consoleAt(t, body, 0)) != "" || holderName(consoleAt(t, body, 1)) != "alice" {
		t.Fatalf("holders after acquiring shell: %v", body)
	}

	// Releasing one console leaves the rest, and the answer shows it.
	code, body = b.rest("POST", base+"release", humanSecret, map[string]any{"consoles": []string{"shell"}})
	if code != 200 || body["state"] != "free" {
		t.Fatalf("release shell: %d %v", code, body)
	}

	for name, req := range map[string]any{"no body": nil, "empty object": map[string]any{}, "empty list": map[string]any{"consoles": []string{}}} {
		code, body = b.rest("POST", base+"acquire", humanSecret, req)
		if code != 200 || body["state"] != "human" || holderName(body) != "alice" {
			t.Fatalf("acquire with %s: %d %v", name, code, body)
		}
		if holderName(consoleAt(t, body, 0)) != "alice" || holderName(consoleAt(t, body, 1)) != "alice" {
			t.Fatalf("acquire with %s: consoles %v", name, body)
		}
		if code, body = b.rest("POST", base+"release", humanSecret, req); code != 200 || body["state"] != "free" {
			t.Fatalf("release with %s: %d %v", name, code, body)
		}
	}

	// Naming the board is not naming a console: board comes only with all.
	for _, name := range []string{"nope", "board"} {
		code, body = b.rest("POST", base+"acquire", humanSecret, map[string]any{"consoles": []string{name}})
		if code != http.StatusNotFound || body["code"] != "not_found" {
			t.Fatalf("acquire %q: %d %v", name, code, body)
		}
	}
	// Releasing a typo is as unknown as acquiring one.
	if code, body = b.rest("POST", base+"release", humanSecret, map[string]any{"consoles": []string{"nope"}}); code != http.StatusNotFound || body["code"] != "not_found" {
		t.Fatalf("release nope: %d %v", code, body)
	}
	// A refused acquire changed nothing.
	if c := board(t, b).Control(); c.State != "free" {
		t.Fatalf("control after refused acquires: %+v", c)
	}

	if code, body = b.rest("POST", base+"acquire", humanSecret, map[string]any{"consoles": "shell"}); code != http.StatusBadRequest {
		t.Fatalf("a string for consoles: %d %v", code, body)
	}
}

func board(t *testing.T, b *bench) *target.Target {
	t.Helper()
	tg, err := b.app.Registry.Get("board-01")
	if err != nil {
		t.Fatal(err)
	}
	return tg
}

// A refusal names the resource that is held, not only who holds it.
func TestHeldErrorNamesResource(t *testing.T) {
	b := newDisconnectedBench(t, withShellConsole(t))
	const acquire = "/api/v1/targets/board-01/control/acquire"
	if code, body := b.rest("POST", acquire, humanSecret, map[string]any{"consoles": []string{"shell"}}); code != 200 {
		t.Fatalf("alice acquires shell: %d %v", code, body)
	}
	// claude operates but does not manage: it never takes.
	code, body := b.rest("POST", acquire, agentSecret, map[string]any{"consoles": []string{"shell"}})
	if code != http.StatusConflict || body["code"] != "held" || body["resource"] != "shell" {
		t.Fatalf("claude acquires shell: %d %v", code, body)
	}
	if h, _ := body["holder"].(map[string]any); h["name"] != "alice" {
		t.Fatalf("holder in the refusal: %v", body)
	}
	// The whole board is refused on the console that is in the way.
	code, body = b.rest("POST", acquire, agentSecret, nil)
	if code != http.StatusConflict || body["code"] != "held" || body["resource"] != "shell" {
		t.Fatalf("claude acquires the board: %d %v", code, body)
	}
	// uart0 is free: it is claude's for the asking.
	if code, body = b.rest("POST", acquire, agentSecret, map[string]any{"consoles": []string{"uart0"}}); code != 200 {
		t.Fatalf("claude acquires uart0: %d %v", code, body)
	}
}

// The answer to acquire is Control as the caller may see it: a console the
// caller may not watch does not show its holder.
func TestAcquireAnswerIsFilteredForTheCaller(t *testing.T) {
	b := newDisconnectedBench(t, withShellConsole(t), func(cfg *config.Config, _ *fakedev.Device) {
		cfg.Targets[0].Access = &config.Access{Default: "none", Grants: []config.Grant{
			{User: "alice", Level: "manage"},
			{User: "claude", Level: "operate", Consoles: []string{"shell"}},
		}}
	})
	const acquire = "/api/v1/targets/board-01/control/acquire"
	if code, body := b.rest("POST", acquire, humanSecret, map[string]any{"consoles": []string{"uart0"}}); code != 200 {
		t.Fatalf("alice acquires uart0: %d %v", code, body)
	}
	code, body := b.rest("POST", acquire, agentSecret, map[string]any{"consoles": []string{"shell"}})
	if code != 200 {
		t.Fatalf("claude acquires shell: %d %v", code, body)
	}
	if body["state"] != "partial" || holderName(consoleAt(t, body, 0)) != "" || consoleAt(t, body, 0)["state"] != "human" || holderName(consoleAt(t, body, 1)) != "claude" {
		t.Fatalf("the answer shows more than claude may see: %v", body)
	}
	code, body = b.rest("POST", "/api/v1/targets/board-01/control/release", agentSecret, nil)
	if code != 200 || holderName(consoleAt(t, body, 0)) != "" || consoleAt(t, body, 0)["state"] != "human" {
		t.Fatalf("release answer: %d %v", code, body)
	}
}

// wsStream is an open console stream of the browser protocol.
type wsStream struct {
	t    *testing.T
	ctx  context.Context
	conn *websocket.Conn
}

// stream opens console of board-01 as the user with secret.
func (b *bench) stream(ctx context.Context, secret, console string) *wsStream {
	b.t.Helper()
	_, body := b.rest("POST", "/api/v1/ws-ticket", secret, nil)
	ticket, _ := body["ticket"].(string)
	conn, _, err := websocket.Dial(ctx, "ws"+strings.TrimPrefix(b.srv.URL, "http")+"/ws/targets/board-01/consoles/"+console+"?ticket="+ticket, nil)
	if err != nil {
		b.t.Fatal(err)
	}
	b.t.Cleanup(func() { _ = conn.CloseNow() })
	return &wsStream{t: b.t, ctx: ctx, conn: conn}
}

func (s *wsStream) send(m map[string]any) {
	s.t.Helper()
	j, _ := json.Marshal(m)
	if err := s.conn.Write(s.ctx, websocket.MessageText, j); err != nil {
		s.t.Fatal(err)
	}
}

// message returns the next JSON message of the given type.
func (s *wsStream) message(typ string) map[string]any {
	s.t.Helper()
	for {
		mt, data, err := s.conn.Read(s.ctx)
		if err != nil {
			s.t.Fatalf("waiting for %s: %v", typ, err)
		}
		var m map[string]any
		if mt == websocket.MessageText && json.Unmarshal(data, &m) == nil && m["type"] == typ {
			return m
		}
	}
}

func eventually(t *testing.T, what string, ok func() bool) {
	t.Helper()
	deadline := time.Now().Add(3 * time.Second)
	for !ok() {
		if time.Now().After(deadline) {
			t.Fatalf("never happened: %s", what)
		}
		time.Sleep(10 * time.Millisecond)
	}
}

// take and release on a stream act on its console unless the scope says
// the board.
func TestWSTakeScopes(t *testing.T) {
	b := newDisconnectedBench(t, withShellConsole(t))
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	tg := board(t, b)
	alice := target.Actor{Kind: target.KindHuman, Name: "alice"}
	s := b.stream(ctx, humanSecret, "uart0")
	s.message("hello")

	s.send(map[string]any{"type": "take"})
	eventually(t, "alice holds uart0", func() bool { return tg.Holds(alice, "uart0") })
	if tg.Holds(alice, "shell") || tg.Holds(alice, "") {
		t.Fatalf("take without a scope took more than the stream's console: %+v", tg.Control())
	}
	ev := s.message("event")
	ctl, _ := ev["control"].(map[string]any)
	if ctl["state"] != "partial" || holderName(consoleAt(t, ctl, 0)) != "alice" {
		t.Fatalf("the control event: %v", ev)
	}

	s.send(map[string]any{"type": "take", "scope": "board"})
	eventually(t, "alice holds the board", func() bool { return tg.Holds(alice, "") })

	// release of the console only gives up that console (and the board
	// with it), as in the REST call.
	s.send(map[string]any{"type": "release", "scope": "console"})
	eventually(t, "alice lost uart0", func() bool { return !tg.Holds(alice, "uart0") })
	if !tg.Holds(alice, "shell") || tg.Holds(alice, "") {
		t.Fatalf("release of a console: %+v", tg.Control())
	}

	s.send(map[string]any{"type": "release", "scope": "board"})
	eventually(t, "everything is free", func() bool { return tg.Control().State == "free" })
	if h := tg.Control(); h.Holder != nil || h.Consoles[1].Holder != nil {
		t.Fatalf("something is still held: %+v", h)
	}

	s.send(map[string]any{"type": "take", "scope": "board"})
	eventually(t, "alice holds the board again", func() bool { return tg.Holds(alice, "") })
	s.send(map[string]any{"type": "release"})
	eventually(t, "alice released uart0", func() bool { return !tg.Holds(alice, "uart0") })
	if !tg.Holds(alice, "shell") {
		t.Fatalf("release without a scope took more than the stream's console: %+v", tg.Control())
	}
}

// A refusal on a stream carries the control with its consoles.
func TestWSHeldErrorCarriesControl(t *testing.T) {
	b := newDisconnectedBench(t, withShellConsole(t))
	if err := b.app.connect("board-01", target.Actor{}, false); err != nil {
		t.Fatal(err)
	}
	tg := board(t, b)
	waitConnected(t, tg.Status)
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	alice := target.Actor{Kind: target.KindHuman, Name: "alice"}
	if _, err := tg.Acquire(alice, []string{"uart0"}); err != nil {
		t.Fatal(err)
	}
	s := b.stream(ctx, agentSecret, "uart0")
	hello := s.message("hello")
	if ctl, _ := hello["control"].(map[string]any); ctl["state"] != "partial" || holderName(consoleAt(t, ctl, 0)) != "alice" {
		t.Fatalf("hello: %v", hello)
	}
	// An agent's keys never take a console from anyone.
	s.send(map[string]any{"type": "input", "data": "x"})
	msg := s.message("error")
	ctl, _ := msg["control"].(map[string]any)
	if msg["code"] != "held" || ctl["state"] != "partial" || holderName(consoleAt(t, ctl, 0)) != "alice" {
		t.Fatalf("the refusal: %v", msg)
	}
}

// A terminal answering a query on one pane is not a person typing: holding
// another console does not make it one.
func TestTerminalReportNeedsThatConsole(t *testing.T) {
	b := newDisconnectedBench(t, withShellConsole(t))
	if err := b.app.connect("board-01", target.Actor{}, false); err != nil {
		t.Fatal(err)
	}
	tg := board(t, b)
	waitConnected(t, tg.Status)
	alice := target.Actor{Kind: target.KindHuman, Name: "alice"}
	if _, err := tg.Acquire(alice, []string{"shell"}); err != nil {
		t.Fatal(err)
	}
	uart, _ := tg.Console("uart0")
	before := uart.Status().TXBytes

	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	s := b.stream(ctx, humanSecret, "uart0")
	s.message("hello")
	s.message("live")
	s.send(map[string]any{"type": "input", "data": "\x1b[12;40R"})
	// Messages are handled in order: give the report time to be acted on.
	s.send(map[string]any{"type": "ping"})
	time.Sleep(300 * time.Millisecond)

	if tg.Holds(alice, "uart0") {
		t.Fatalf("a terminal report took uart0: %+v", tg.Control())
	}
	if after := uart.Status().TXBytes; after != before {
		t.Fatalf("a terminal report was written to uart0: tx %d to %d", before, after)
	}
	if !tg.Holds(alice, "shell") {
		t.Fatalf("shell was lost: %+v", tg.Control())
	}
}
