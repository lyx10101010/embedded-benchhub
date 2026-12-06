//go:build !windows

package app

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/coder/websocket"
	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/lyx10101010/embedded-benchhub/internal/config"
	"github.com/lyx10101010/embedded-benchhub/internal/fakedev"
	"github.com/lyx10101010/embedded-benchhub/internal/target"
)

type bench struct {
	t   *testing.T
	dev *fakedev.Device
	srv *httptest.Server
	app *App
	// log is what the app logged.
	log *syncBuffer
	// stop cancels the app's context, as stopping benchhub does.
	stop context.CancelFunc
}

// syncBuffer is a buffer that the app's goroutines may log to at once.
type syncBuffer struct {
	mu  sync.Mutex
	buf bytes.Buffer
}

func (b *syncBuffer) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.Write(p)
}

func (b *syncBuffer) String() string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.String()
}

// newBench starts benchhub with one fake board, connected.
func newBench(t *testing.T, setup ...func(*config.Config, *fakedev.Device)) *bench {
	t.Helper()
	b := newDisconnectedBench(t, setup...)
	if err := b.app.connect("board-01", target.Actor{}, false); err != nil {
		t.Fatal(err)
	}
	b.waitConnected()
	return b
}

// newDisconnectedBench starts benchhub with one fake board, as a fresh
// start leaves it: disconnected.
func newDisconnectedBench(t *testing.T, setup ...func(*config.Config, *fakedev.Device)) *bench {
	t.Helper()
	dev, err := fakedev.New(1500 * time.Millisecond)
	if err != nil {
		t.Skipf("no pty: %v", err)
	}
	t.Cleanup(func() { _ = dev.Close() })
	cfg := &config.Config{
		// Uploads live next to the configuration; keep them out of the
		// source tree.
		Path:   filepath.Join(t.TempDir(), "benchhub.yaml"),
		Listen: "127.0.0.1:0",
		LogDir: filepath.Join(t.TempDir(), "logs"),
		Owner:  benchOwner(),
		Agents: benchAgents(),
		Targets: []config.Target{{
			Name: "board-01",
			Consoles: []config.Console{{
				Name: "uart0", Driver: "serial", Port: dev.Path, Baud: 57600, Newline: `\r`,
				Prompt: `(?m)^(root@\S+:\S*# |MT7628 # )$`,
			}},
		}},
	}
	for _, f := range setup {
		f(cfg, dev)
	}
	logs := &syncBuffer{}
	a, err := New(cfg, "test", slog.New(slog.NewTextHandler(io.MultiWriter(os.Stderr, logs), nil)))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(a.Close)
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)
	a.Start(ctx)
	srv := httptest.NewServer(a.Handler())
	t.Cleanup(srv.Close)
	return &bench{t: t, dev: dev, srv: srv, app: a, log: logs, stop: cancel}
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
	// An offset is never negative: it is not output that was lost.
	if out, isErr = call(t, agent, "console_read", map[string]any{"since": -5}); !isErr || strings.Contains(out, "lost") {
		t.Fatalf("read since -5: %v %q", isErr, out)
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
	b.agentsAt("view")
	status, body := b.rest("POST", "/api/v1/targets/board-01/consoles/uart0/write", viewerSecret, map[string]any{"data": "x"})
	if status != 403 || body["code"] != "forbidden" {
		t.Fatalf("viewer write: %d %v", status, body)
	}
	b.agentsAt("")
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
	// Every answer names the version, refusals included, so that an open
	// page notices an update on its next request and loads itself again.
	for _, path := range []string{"/api/v1/targets", "/api/v1/whoami", "/"} {
		resp, err := http.Get(b.srv.URL + path)
		if err != nil {
			t.Fatal(err)
		}
		resp.Body.Close()
		if v := resp.Header.Get("X-Benchhub-Version"); v != "test" {
			t.Fatalf("%s: version header %q (status %d)", path, v, resp.StatusCode)
		}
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

func TestDevicesConnectOnlyWhenAsked(t *testing.T) {
	b := newDisconnectedBench(t)
	b.dev.Start()
	const base = "/api/v1/targets/board-01"
	time.Sleep(300 * time.Millisecond)
	tg, _ := b.app.Registry.Get("board-01")
	if st := tg.Status(); st.Connected || st.Consoles[0].Connected || st.Consoles[0].State != "closed" {
		t.Fatalf("connected at start: %+v", st)
	}
	status, body := b.rest("POST", base+"/consoles/uart0/write", humanSecret, map[string]any{"data": "x"})
	if status != 409 || body["code"] != "disconnected" {
		t.Fatalf("write while disconnected: %d %v", status, body)
	}

	// Same rules as typing: viewers never, agents only with control.
	b.agentsAt("view")
	if status, body := b.rest("POST", base+"/connect", viewerSecret, nil); status != 403 || body["code"] != "forbidden" {
		t.Fatalf("viewer connect: %d %v", status, body)
	}
	b.agentsAt("")
	if status, body := b.rest("POST", base+"/connect", agentSecret, nil); status != 409 || body["code"] != "not_holder" {
		t.Fatalf("agent connect without control: %d %v", status, body)
	}
	b.rest("POST", base+"/control/acquire", agentSecret, nil)
	status, body = b.rest("POST", base+"/connect", agentSecret, nil)
	if status != 200 || body["connected"] != true {
		t.Fatalf("agent connect: %d %v", status, body)
	}
	// From the moment connect answers, the port is on its way: a page
	// must never see it closed in between.
	if cs, _ := body["consoles"].([]any); len(cs) == 0 || !slices.Contains([]any{"connecting", "open"}, cs[0].(map[string]any)["state"]) {
		t.Fatalf("console right after connect: %v", body["consoles"])
	}
	b.waitConnected()
	if status, body := b.rest("POST", base+"/consoles/uart0/expect", agentSecret,
		map[string]any{"pattern": "Hit any key", "since": 0, "timeout_ms": 5000}); status != 200 {
		t.Fatalf("output after connecting: %d %v", status, body)
	}
	// A person must take control before disconnecting the agent's board.
	if status, body := b.rest("POST", base+"/disconnect", humanSecret, nil); status != 409 || body["code"] != "held" {
		t.Fatalf("human disconnect while the agent holds control: %d %v", status, body)
	}
	if status, body := b.rest("POST", base+"/disconnect", agentSecret, nil); status != 200 || body["connected"] != false {
		t.Fatalf("disconnect: %d %v", status, body)
	}
	c, _ := tg.Console("")
	deadline := time.Now().Add(3 * time.Second)
	for c.Status().Connected || c.Status().State != "closed" {
		if time.Now().After(deadline) {
			t.Fatalf("the port stayed open after disconnecting: %+v", c.Status())
		}
		time.Sleep(10 * time.Millisecond)
	}
	// History stays readable; writes and waits are refused.
	if status, body := b.rest("GET", base+"/consoles/uart0/read", viewerSecret, nil); status != 200 || !strings.Contains(fmt.Sprint(body["data"]), "Hit any key") {
		t.Fatalf("history after disconnecting: %d %v", status, body)
	}
	for _, op := range []struct{ path, body string }{
		{"/consoles/uart0/write", `{"data":"x"}`},
		{"/consoles/uart0/exec", `{"cmd":"ls"}`},
		{"/consoles/uart0/expect", `{"pattern":"x","timeout_ms":100}`},
		{"/consoles/uart0/break", `{}`},
	} {
		var m map[string]any
		_ = json.Unmarshal([]byte(op.body), &m)
		if status, body := b.rest("POST", base+op.path, agentSecret, m); status != 409 || body["code"] != "disconnected" {
			t.Fatalf("%s while disconnected: %d %v", op.path, status, body)
		}
	}
	evs, _ := tg.Events().Since(0)
	var got []string
	for _, e := range evs {
		if e.Kind == "connection" {
			got = append(got, e.Actor.String()+" "+e.Detail)
		}
	}
	if strings.Join(got, ", ") != "agent:claude connected, agent:claude disconnected" {
		t.Fatalf("timeline: %q", got)
	}

	// MCP: connect and disconnect are tools; list_targets shows the state.
	cs := b.mcp(agentSecret)
	if out, _ := call(t, cs, "list_targets", nil); !strings.Contains(out, `"connected": false`) {
		t.Fatalf("list_targets: %s", out)
	}
	if out, isErr := call(t, cs, "connect", map[string]any{"target": "board-01"}); isErr || !strings.Contains(out, `"connected": true`) {
		t.Fatalf("mcp connect: %s", out)
	}
	if out, isErr := call(t, cs, "disconnect", map[string]any{"target": "board-01"}); isErr || !strings.Contains(out, `"connected": false`) {
		t.Fatalf("mcp disconnect: %s", out)
	}

	// A person connects a free board without taking control, so an agent
	// can use it right away.
	call(t, cs, "release_control", map[string]any{"target": "board-01"})
	if status, body := b.rest("POST", base+"/connect", humanSecret, nil); status != 200 || body["connected"] != true ||
		body["control"].(map[string]any)["state"] != "free" {
		t.Fatalf("human connect: %d %v", status, body)
	}
	if out, isErr := call(t, cs, "acquire_control", map[string]any{"target": "board-01"}); isErr {
		t.Fatalf("agent after a person connected: %s", out)
	}
}
