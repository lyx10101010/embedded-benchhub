//go:build !windows

package app

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/coder/websocket"
	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/lyx10101010/embedded-benchhub/internal/config"
	"github.com/lyx10101010/embedded-benchhub/internal/fakedev"
)

const (
	humanSecret  = "human-secret-0123456789"
	agentSecret  = "agent-secret-0123456789"
	viewerSecret = "viewer-secret-0123456789"
)

type bench struct {
	t   *testing.T
	dev *fakedev.Device
	srv *httptest.Server
	app *App
}

func newBench(t *testing.T) *bench {
	t.Helper()
	dev, err := fakedev.New(1500 * time.Millisecond)
	if err != nil {
		t.Skipf("no pty: %v", err)
	}
	t.Cleanup(func() { _ = dev.Close() })
	cfg := &config.Config{
		Listen: "127.0.0.1:0",
		LogDir: filepath.Join(t.TempDir(), "logs"),
		Tokens: []config.Token{
			{Name: "alice", Role: "human", Secret: humanSecret},
			{Name: "claude", Role: "agent", Secret: agentSecret},
			{Name: "watcher", Role: "viewer", Secret: viewerSecret},
		},
		Targets: []config.Target{{
			Name: "board-01",
			Consoles: []config.Console{{
				Name: "uart0", Driver: "serial", Port: dev.Path, Baud: 57600, Newline: `\r`,
				Prompt: `(?m)^(root@\S+:\S*# |MT7628 # )$`,
			}},
		}},
	}
	a, err := New(cfg, "test", nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(a.Close)
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)
	a.Start(ctx)
	srv := httptest.NewServer(a.Handler())
	t.Cleanup(srv.Close)
	b := &bench{t: t, dev: dev, srv: srv, app: a}
	b.waitConnected()
	return b
}

func (b *bench) waitConnected() {
	tg, _ := b.app.Registry.Get("")
	c, _ := tg.Console("")
	deadline := time.Now().Add(3 * time.Second)
	for !c.Status().Connected {
		if time.Now().After(deadline) {
			b.t.Fatalf("console never connected: %+v", c.Status())
		}
		time.Sleep(10 * time.Millisecond)
	}
}

// rest performs an authenticated REST call and decodes the JSON reply.
func (b *bench) rest(method, path, secret string, body any) (int, map[string]any) {
	b.t.Helper()
	var rd io.Reader
	if body != nil {
		j, _ := json.Marshal(body)
		rd = bytes.NewReader(j)
	}
	req, _ := http.NewRequest(method, b.srv.URL+path, rd)
	if secret != "" {
		req.Header.Set("Authorization", "Bearer "+secret)
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		b.t.Fatal(err)
	}
	defer resp.Body.Close()
	out := map[string]any{}
	data, _ := io.ReadAll(resp.Body)
	_ = json.Unmarshal(data, &out)
	return resp.StatusCode, out
}

type bearer struct {
	secret string
	base   http.RoundTripper
}

func (b bearer) RoundTrip(r *http.Request) (*http.Response, error) {
	r = r.Clone(r.Context())
	r.Header.Set("Authorization", "Bearer "+b.secret)
	return b.base.RoundTrip(r)
}

func (b *bench) mcp(secret string) *mcp.ClientSession {
	b.t.Helper()
	client := mcp.NewClient(&mcp.Implementation{Name: "e2e", Version: "0"}, nil)
	tr := &mcp.StreamableClientTransport{
		Endpoint:   b.srv.URL + "/mcp",
		HTTPClient: &http.Client{Transport: bearer{secret: secret, base: http.DefaultTransport}},
		MaxRetries: -1,
	}
	cs, err := client.Connect(context.Background(), tr, nil)
	if err != nil {
		b.t.Fatalf("mcp connect: %v", err)
	}
	b.t.Cleanup(func() { _ = cs.Close() })
	return cs
}

func call(t *testing.T, cs *mcp.ClientSession, name string, args map[string]any) (string, bool) {
	t.Helper()
	res, err := cs.CallTool(context.Background(), &mcp.CallToolParams{Name: name, Arguments: args})
	if err != nil {
		t.Fatalf("%s: %v", name, err)
	}
	var sb strings.Builder
	for _, c := range res.Content {
		if tc, ok := c.(*mcp.TextContent); ok {
			sb.WriteString(tc.Text)
		}
	}
	return sb.String(), res.IsError
}

func TestAgentInterruptsAutobootAndRunsCommands(t *testing.T) {
	b := newBench(t)
	agent := b.mcp(agentSecret)

	tools, err := agent.ListTools(context.Background(), nil)
	if err != nil {
		t.Fatal(err)
	}
	names := map[string]bool{}
	for _, tl := range tools.Tools {
		names[tl.Name] = true
		if tl.Name == "console_read" {
			schema, _ := json.Marshal(tl.InputSchema)
			for _, prop := range []string{`"target"`, `"console"`, `"since"`} {
				if !strings.Contains(string(schema), prop) {
					t.Errorf("console_read schema lacks %s: %s", prop, schema)
				}
			}
		}
	}
	for _, n := range []string{"list_targets", "acquire_control", "console_read", "console_write", "console_expect",
		"console_expect_send", "console_exec", "console_break", "console_set_lines", "console_config", "get_log"} {
		if !names[n] {
			t.Errorf("tool %s missing", n)
		}
	}

	// Writing without control is refused.
	if out, isErr := call(t, agent, "console_write", map[string]any{"data": `\r`}); !isErr || !strings.Contains(out, "not_holder") {
		t.Fatalf("write without control: %v %s", isErr, out)
	}
	if out, isErr := call(t, agent, "acquire_control", nil); isErr {
		t.Fatalf("acquire: %s", out)
	}

	// Arm the autoboot interrupt, then power the board on.
	type result struct {
		out   string
		isErr bool
	}
	armed := make(chan result, 1)
	go func() {
		out, isErr := call(t, agent, "console_expect_send", map[string]any{
			"pattern": "Hit any key to stop autoboot", "send": "4", "timeout_ms": 10000,
		})
		armed <- result{out, isErr}
	}()
	time.Sleep(200 * time.Millisecond)
	b.dev.Start()
	r := <-armed
	if r.isErr {
		t.Fatalf("expect_send: %s", r.out)
	}

	out, isErr := call(t, agent, "console_expect", map[string]any{"pattern": `MT7628 # $`, "since": 0, "timeout_ms": 5000})
	if isErr {
		t.Fatalf("bootloader prompt: %s", out)
	}
	out, isErr = call(t, agent, "console_exec", map[string]any{"cmd": "printenv"})
	if isErr || !strings.Contains(out, "bootdelay=2") || strings.Contains(out, "printenv") {
		t.Fatalf("printenv: %v %s", isErr, out)
	}

	// Reboot and let it boot into the shell; the colored prompt must still match.
	if out, isErr := call(t, agent, "console_write", map[string]any{"data": `reset\r`}); isErr {
		t.Fatalf("reset: %s", out)
	}
	if out, isErr := call(t, agent, "console_expect", map[string]any{"pattern": `root@OpenWrt:/# $`, "timeout_ms": 8000}); isErr {
		t.Fatalf("shell prompt: %s", out)
	}
	out, isErr = call(t, agent, "console_exec", map[string]any{"cmd": "uname -a"})
	if isErr || !strings.Contains(out, "Linux OpenWrt 5.4.238") {
		t.Fatalf("uname: %v %s", isErr, out)
	}
	out, isErr = call(t, agent, "console_exec", map[string]any{"cmd": "seq"})
	if isErr || strings.Count(out, strings.Repeat("x", 70)) != 200 {
		t.Fatalf("long output: %v (%d lines)", isErr, strings.Count(out, "\n"))
	}

	// Reading without since returns the latest output with a cursor.
	out, isErr = call(t, agent, "console_read", map[string]any{"max_bytes": 200})
	if isErr || !strings.Contains(out, "next=") || !strings.Contains(out, "root@OpenWrt:/# ") || strings.Contains(out, "\x1b") {
		t.Fatalf("read: %v %q", isErr, out)
	}

	// The session log records who sent what.
	out, isErr = call(t, agent, "get_log", map[string]any{"limit": 500})
	if isErr || !strings.Contains(out, "agent:claude") || !strings.Contains(out, "expect_send") {
		t.Fatalf("log: %v %s", isErr, out)
	}
}

func TestHumanTakesControlBack(t *testing.T) {
	b := newBench(t)
	b.dev.Start()
	agent := b.mcp(agentSecret)
	if out, isErr := call(t, agent, "acquire_control", map[string]any{"target": "board-01"}); isErr {
		t.Fatal(out)
	}
	pending := make(chan string, 1)
	go func() {
		out, _ := call(t, agent, "console_expect_send", map[string]any{"pattern": "never appears", "send": "x", "timeout_ms": 20000})
		pending <- out
	}()
	time.Sleep(200 * time.Millisecond)

	status, body := b.rest("POST", "/api/v1/targets/board-01/control/acquire", humanSecret, nil)
	if status != 200 || body["state"] != "human" {
		t.Fatalf("human acquire: %d %v", status, body)
	}
	select {
	case out := <-pending:
		if !strings.Contains(out, "[revoked]") {
			t.Fatalf("pending call ended with %q", out)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("agent call was not revoked")
	}
	if out, isErr := call(t, agent, "acquire_control", nil); !isErr || !strings.Contains(out, "[held]") {
		t.Fatalf("agent re-acquire while human holds: %v %s", isErr, out)
	}
	if out, isErr := call(t, agent, "console_write", map[string]any{"data": "x"}); !isErr || !strings.Contains(out, "[held]") {
		t.Fatalf("agent write while human holds: %v %s", isErr, out)
	}
	status, body = b.rest("POST", "/api/v1/targets/board-01/control/release", humanSecret, nil)
	if status != 200 || body["state"] != "free" {
		t.Fatalf("release: %d %v", status, body)
	}
}

func TestRESTAuthAndRoles(t *testing.T) {
	b := newBench(t)
	if status, _ := b.rest("GET", "/api/v1/targets", "", nil); status != 401 {
		t.Fatalf("no token: %d", status)
	}
	if status, _ := b.rest("GET", "/api/v1/targets", "wrong-secret-0123456789", nil); status != 401 {
		t.Fatalf("bad token: %d", status)
	}
	if status, _ := b.rest("GET", "/api/v1/targets/nope", viewerSecret, nil); status != 404 {
		t.Fatalf("unknown target: %d", status)
	}
	status, body := b.rest("POST", "/api/v1/targets/board-01/consoles/uart0/write", viewerSecret, map[string]any{"data": "x"})
	if status != 403 || body["code"] != "read_only" {
		t.Fatalf("viewer write: %d %v", status, body)
	}
	status, body = b.rest("POST", "/api/v1/targets/board-01/consoles/uart0/write", agentSecret, map[string]any{"data": "x"})
	if status != 409 || body["code"] != "not_holder" {
		t.Fatalf("agent write without control: %d %v", status, body)
	}
	status, body = b.rest("POST", "/api/v1/targets/board-01/consoles/uart0/expect", viewerSecret,
		map[string]any{"pattern": "never", "timeout_ms": 100})
	if status != 408 || body["code"] != "timeout" {
		t.Fatalf("expect timeout: %d %v", status, body)
	}
	if status, _ := b.rest("POST", "/mcp", "", map[string]any{}); status != 401 {
		t.Fatalf("mcp without token: %d", status)
	}
	if resp, err := http.Get(b.srv.URL + "/"); err != nil || resp.StatusCode != 200 || !strings.Contains(resp.Header.Get("Content-Security-Policy"), "default-src 'self'") {
		t.Fatalf("web UI: %v %v", resp, err)
	}
}

func TestBrowserWebSocket(t *testing.T) {
	b := newBench(t)
	b.dev.Start()
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()

	// Tickets are single use.
	_, body := b.rest("POST", "/api/v1/ws-ticket", humanSecret, nil)
	ticket, _ := body["ticket"].(string)
	wsURL := "ws" + strings.TrimPrefix(b.srv.URL, "http") + "/ws/targets/board-01/consoles/uart0?ticket=" + ticket
	conn, _, err := websocket.Dial(ctx, wsURL, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.CloseNow()
	if _, _, err := websocket.Dial(ctx, wsURL, nil); err == nil {
		t.Fatal("ticket was accepted twice")
	}

	var gotHello, gotBoot, gotLive bool
	var screen bytes.Buffer
	read := func(until func() bool) {
		for !until() {
			typ, data, err := conn.Read(ctx)
			if err != nil {
				t.Fatalf("ws read: %v (screen so far %q)", err, screen.String())
			}
			if typ == websocket.MessageBinary {
				screen.Write(data)
				continue
			}
			var m map[string]any
			_ = json.Unmarshal(data, &m)
			switch m["type"] {
			case "hello":
				gotHello = true
			case "live":
				gotLive = true
			}
		}
	}
	read(func() bool {
		gotBoot = strings.Contains(screen.String(), "root@OpenWrt")
		return gotHello && gotBoot && gotLive
	})

	// A terminal's automatic answer (here a cursor position report) is not
	// typing: it must neither take control nor reach the device.
	tg, _ := b.app.Registry.Get("board-01")
	con, _ := tg.Console("")
	txBefore := con.Status().TXBytes
	report, _ := json.Marshal(map[string]string{"type": "input", "data": "\x1b[6;14R"})
	if err := conn.Write(ctx, websocket.MessageText, report); err != nil {
		t.Fatal(err)
	}
	time.Sleep(200 * time.Millisecond)
	if c := tg.Control(); c.State != "free" || con.Status().TXBytes != txBefore {
		t.Fatalf("terminal report took control or was sent: %+v tx %d→%d", c, txBefore, con.Status().TXBytes)
	}

	// A human typing on a free target takes control on the fly.
	msg, _ := json.Marshal(map[string]string{"type": "input", "data": "echo hi\r"})
	if err := conn.Write(ctx, websocket.MessageText, msg); err != nil {
		t.Fatal(err)
	}
	read(func() bool { return strings.Contains(screen.String(), "echo hi\r\nhi\r\n") })
	if c := tg.Control(); c.Holder == nil || c.Holder.Name != "alice" {
		t.Fatalf("control after typing: %+v", c)
	}
}

// TestWriteReportsOffsetBeforeWrite guards the "since" returned by the REST
// write: a fast reply (here the shell's echo and prompt) must still be found
// by an expect that starts later from that offset.
func TestWriteReportsOffsetBeforeWrite(t *testing.T) {
	b := newBench(t)
	b.dev.Start()
	if status, body := b.rest("GET", "/api/v1/targets/board-01", agentSecret, nil); status != 200 {
		t.Fatalf("status: %d %v", status, body)
	} else if ctl := body["control"].(map[string]any); ctl["since"] != nil {
		t.Fatalf("free target reports a since time: %v", ctl)
	}
	status, body := b.rest("POST", "/api/v1/targets/board-01/consoles/uart0/expect", agentSecret,
		map[string]any{"pattern": `root@OpenWrt:/# $`, "since": 0, "timeout_ms": 8000})
	if status != 200 {
		t.Fatalf("shell never came up: %d %v", status, body)
	}
	if status, body := b.rest("POST", "/api/v1/targets/board-01/control/acquire", agentSecret, nil); status != 200 {
		t.Fatalf("acquire: %d %v", status, body)
	}
	status, body = b.rest("POST", "/api/v1/targets/board-01/consoles/uart0/write", agentSecret, map[string]any{"data": `echo marker\r`})
	if status != 200 {
		t.Fatalf("write: %d %v", status, body)
	}
	since := body["since"]
	time.Sleep(300 * time.Millisecond) // the reply is already there
	status, body = b.rest("POST", "/api/v1/targets/board-01/consoles/uart0/expect", agentSecret,
		map[string]any{"pattern": `(?m)^marker$`, "since": since, "timeout_ms": 2000})
	if status != 200 {
		t.Fatalf("expect from the write's offset missed the reply: %d %v", status, body)
	}
}

// TestExecWhenOutputLacksNewline uses the web UI's default prompt preset,
// which matches the prompt at the end of the output, so a command whose
// output does not end with a newline still completes.
func TestExecWhenOutputLacksNewline(t *testing.T) {
	b := newBench(t)
	b.dev.Start()
	if status, body := b.rest("POST", "/api/v1/targets/board-01/consoles/uart0/expect", agentSecret,
		map[string]any{"pattern": `root@OpenWrt:/# $`, "since": 0, "timeout_ms": 8000}); status != 200 {
		t.Fatalf("shell never came up: %d %v", status, body)
	}
	b.rest("POST", "/api/v1/targets/board-01/control/acquire", agentSecret, nil)
	status, body := b.rest("POST", "/api/v1/targets/board-01/consoles/uart0/exec", agentSecret, map[string]any{
		"cmd": "printf abc", "prompt": `(\S+@[^:\s]+:[^#$]*[#$] |[\w.-]+ # |=> )$`, "timeout_ms": 3000,
	})
	if status != 200 || body["output"] != "abc" {
		t.Fatalf("exec printf: %d %v", status, body)
	}
}
