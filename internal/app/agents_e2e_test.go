//go:build !windows

package app

import (
	"context"
	"encoding/json"
	"maps"
	"net/http"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/coder/websocket"

	"github.com/lyx10101010/embedded-benchhub/internal/config"
	"github.com/lyx10101010/embedded-benchhub/internal/fakedev"
	"github.com/lyx10101010/embedded-benchhub/internal/target"
)

// codexID is the ID of the second agent, codex.
const codexID = "c0dec0dec0dec0dec0dec0dec0dec0de"

// withBoard2 adds a second board, board-02, on the same simulated device
// as board-01 (devices start disconnected, so they do not compete for the
// port). The agents have level there.
func withBoard2(level string) func(*config.Config, *fakedev.Device) {
	return func(cfg *config.Config, dev *fakedev.Device) {
		cfg.Targets = append(cfg.Targets, config.Target{
			Name:   "board-02",
			Agents: level,
			Consoles: []config.Console{{
				Name: "uart0", Driver: "serial", Port: dev.Path, Baud: 57600, Newline: `\r`,
			}},
		})
	}
}

// withCodex adds a second agent, codex.
func withCodex(cfg *config.Config, _ *fakedev.Device) {
	cfg.Agents = append(cfg.Agents, config.Agent{ID: codexID, Name: "codex", Token: agent2Secret})
}

// savedConfig is b's configuration as saved, or as it started when
// nothing was saved yet.
func (b *bench) savedConfig() *config.Config {
	b.t.Helper()
	b.app.mu.Lock()
	path, now := b.app.cfg.Path, b.app.cfg.Clone()
	b.app.mu.Unlock()
	if _, err := os.Stat(path); os.IsNotExist(err) {
		return now
	}
	c, err := config.Load(path)
	if err != nil {
		b.t.Fatal(err)
	}
	return c
}

// login signs in with the owner's password and returns the session.
func (b *bench) login(password string) (int, map[string]any) {
	b.t.Helper()
	return b.rest("POST", "/api/v1/login", "", map[string]any{"password": password})
}

// claudeActor is the agent claude, for acquiring single consoles at the
// target layer.
var claudeActor = target.Actor{Kind: target.KindAgent, ID: claudeID, Name: "claude"}

// Two agents never share a board: the second waits for the first.
func TestTwoAgentsExclude(t *testing.T) {
	b := newDisconnectedBench(t, withCodex)
	claude, codex := b.mcp(agentSecret), b.mcp(agent2Secret)
	if out, isErr := call(t, claude, "acquire_control", nil); isErr {
		t.Fatalf("claude acquires: %s", out)
	}
	out, isErr := call(t, codex, "acquire_control", nil)
	if !isErr || !strings.HasPrefix(out, "[held]") || !strings.Contains(out, "claude") {
		t.Fatalf("codex acquires while claude holds control: %v %s", isErr, out)
	}
	tg, _ := b.app.Registry.Get("board-01")
	if c := tg.Control(); c.Holder == nil || c.Holder.Name != "claude" {
		t.Fatalf("control %+v", c)
	}
}

// A board the agents may not see answers exactly as a board that does
// not exist, over REST and MCP; one they may only view refuses writes.
func TestHiddenBoardIsNotFound(t *testing.T) {
	b := newDisconnectedBench(t, withBoard2("none"))
	same := func(what, hidden, missing string) {
		t.Helper()
		if hidden != strings.ReplaceAll(missing, "board-99", "board-02") {
			t.Errorf("%s: a hidden board reads %q, a missing one %q", what, hidden, missing)
		}
	}

	code, hidden := b.rest("GET", "/api/v1/targets/board-02", agentSecret, nil)
	missingCode, missing := b.rest("GET", "/api/v1/targets/board-99", agentSecret, nil)
	if code != http.StatusNotFound || missingCode != http.StatusNotFound || hidden["code"] != "not_found" {
		t.Fatalf("REST: %d %v, missing %d %v", code, hidden, missingCode, missing)
	}
	same("REST", hidden["error"].(string), missing["error"].(string))
	if code, raw := b.raw("GET", "/api/v1/targets", agentSecret); code != 200 || strings.Contains(raw, "board-02") {
		t.Fatalf("REST list: %d %s", code, raw)
	}
	// The owner sees every board, at manage.
	if _, raw := b.raw("GET", "/api/v1/targets", humanSecret); !strings.Contains(raw, "board-02") || strings.Contains(raw, `"your_level":"operate"`) {
		t.Fatalf("the owner's list: %s", raw)
	}
	// The caller's own level comes with the status.
	if code, st := b.rest("GET", "/api/v1/targets/board-01", agentSecret, nil); code != 200 || st["your_level"] != "operate" {
		t.Fatalf("REST status of board-01: %d %v", code, st)
	}

	cs := b.mcp(agentSecret)
	outHidden, isErr := call(t, cs, "status", map[string]any{"target": "board-02"})
	outMissing, isErr2 := call(t, cs, "status", map[string]any{"target": "board-99"})
	if !isErr || !isErr2 || !strings.HasPrefix(outHidden, "[not_found]") {
		t.Fatalf("MCP status: %s / %s", outHidden, outMissing)
	}
	same("MCP status", outHidden, outMissing)
	out, isErr := call(t, cs, "list_targets", nil)
	if isErr || strings.Contains(out, "board-02") || !strings.Contains(out, "board-01") || !strings.Contains(out, `"your_level": "operate"`) {
		t.Fatalf("MCP list_targets: %s", out)
	}
	if out, isErr := call(t, cs, "acquire_control", map[string]any{"target": "board-02"}); !isErr || !strings.HasPrefix(out, "[not_found]") {
		t.Fatalf("acquire a hidden board: %v %s", isErr, out)
	}
}

// On a board the agents may only view, they read and are refused writes.
func TestWatchOnlyAgents(t *testing.T) {
	b := newBench(t, func(cfg *config.Config, _ *fakedev.Device) { watchOnly(cfg) })
	cs := b.mcp(agentSecret)
	if out, isErr := call(t, cs, "acquire_control", nil); !isErr || !strings.HasPrefix(out, "[forbidden]") {
		t.Fatalf("acquire on a board agents only view: %v %s", isErr, out)
	}
	if out, isErr := call(t, cs, "console_read", nil); isErr {
		t.Fatalf("read on a board agents view: %s", out)
	}
	if code, st := b.rest("GET", "/api/v1/targets/board-01", agentSecret, nil); code != 200 || st["your_level"] != "view" {
		t.Fatalf("status: %d %v", code, st)
	}
	// The owner is not capped by it.
	if code, body := b.rest("POST", "/api/v1/targets/board-01/control/acquire", humanSecret, nil); code != 200 {
		t.Fatalf("the owner acquires: %d %v", code, body)
	}
}

// The owner and the agents are administered over the API, by the owner
// only.
func TestOwnerAndAgentAdministration(t *testing.T) {
	b := newDisconnectedBench(t)
	// Agents may not.
	for _, r := range []struct{ method, path string }{
		{"GET", "/api/v1/admin/owner"}, {"PATCH", "/api/v1/admin/owner"}, {"POST", "/api/v1/admin/owner/token"},
		{"GET", "/api/v1/admin/agents"}, {"POST", "/api/v1/admin/agents"},
		{"PATCH", "/api/v1/admin/agents/" + claudeID}, {"POST", "/api/v1/admin/agents/" + claudeID + "/token"},
		{"DELETE", "/api/v1/admin/agents/" + claudeID},
	} {
		code, raw := b.do(r.method, r.path, agentSecret, map[string]any{"name": "x"})
		if code != http.StatusForbidden || !strings.Contains(raw, `"code":"owner_only"`) {
			t.Errorf("%s %s as an agent: %d %s", r.method, r.path, code, raw)
		}
	}
	if c := b.savedConfig(); len(c.Agents) != 2 || c.Owner.Name != adminName {
		t.Fatalf("a refused request changed the file: %+v", c.Agents)
	}

	code, owner := b.admin("GET", "/api/v1/admin/owner", nil)
	if code != 200 || owner["name"] != adminName || owner["has_password"] != true || owner["token"] != humanSecret || owner["password_hash"] != nil {
		t.Fatalf("owner: %d %v", code, owner)
	}
	if code, body := b.admin("PATCH", "/api/v1/admin/owner", map[string]any{"name": "Alice Liddell"}); code != 200 || body["name"] != "Alice Liddell" {
		t.Fatalf("rename the owner: %d %v", code, body)
	}
	if code, body := b.admin("PATCH", "/api/v1/admin/owner", map[string]any{"name": "a\nb"}); code != http.StatusBadRequest {
		t.Fatalf("a bad owner name: %d %v", code, body)
	}

	_, raw := b.do("GET", "/api/v1/admin/agents", "", nil)
	var list []map[string]any
	if err := json.Unmarshal([]byte(raw), &list); err != nil || len(list) != 2 || list[0]["id"] != claudeID || list[0]["token"] != nil {
		t.Fatalf("agents: %s", raw)
	}
	code, added := b.admin("POST", "/api/v1/admin/agents", map[string]any{"name": "codex"})
	id, _ := added["id"].(string)
	tok, _ := added["token"].(string)
	if code != http.StatusCreated || added["name"] != "codex" || config.CheckAgentID(id) != nil || len(tok) < config.MinTokenLength {
		t.Fatalf("add codex: %d %v", code, added)
	}
	if code, body := b.rest("GET", "/api/v1/targets", tok, nil); code != 200 {
		t.Fatalf("codex's token: %d %v", code, body)
	}
	for _, name := range []string{"codex", "Bad Name", "local", ""} {
		if code, body := b.admin("POST", "/api/v1/admin/agents", map[string]any{"name": name}); code != http.StatusBadRequest {
			t.Errorf("add %q: %d %v", name, code, body)
		}
	}
	if code, body := b.admin("PATCH", "/api/v1/admin/agents/"+id, map[string]any{"name": "claude"}); code != http.StatusBadRequest {
		t.Fatalf("rename to a taken name: %d %v", code, body)
	}
	if code, body := b.admin("PATCH", "/api/v1/admin/agents/"+id, map[string]any{"name": "codex2"}); code != 200 || body["name"] != "codex2" || body["id"] != id {
		t.Fatalf("rename codex: %d %v", code, body)
	}
	if code, _ := b.rest("GET", "/api/v1/targets", tok, nil); code != 200 {
		t.Fatal("a rename changed the token")
	}
	code, body := b.admin("POST", "/api/v1/admin/agents/"+id+"/token", nil)
	newTok, _ := body["token"].(string)
	if code != 200 || newTok == "" || newTok == tok {
		t.Fatalf("new token: %d %v", code, body)
	}
	if code, _ := b.rest("GET", "/api/v1/targets", tok, nil); code != http.StatusUnauthorized {
		t.Fatalf("the old token: %d", code)
	}
	for _, r := range []struct{ method, path string }{
		{"PATCH", "/api/v1/admin/agents/" + strings.Repeat("0", 32)},
		{"POST", "/api/v1/admin/agents/" + strings.Repeat("0", 32) + "/token"},
		{"DELETE", "/api/v1/admin/agents/" + strings.Repeat("0", 32)},
	} {
		if code, body := b.admin(r.method, r.path, map[string]any{"name": "x"}); code != http.StatusNotFound {
			t.Errorf("%s of an unknown agent: %d %v", r.method, code, body)
		}
	}
	if code, body := b.admin("DELETE", "/api/v1/admin/agents/"+id, nil); code != http.StatusNoContent {
		t.Fatalf("remove codex: %d %v", code, body)
	}
	if code, _ := b.rest("GET", "/api/v1/targets", newTok, nil); code != http.StatusUnauthorized {
		t.Fatalf("a removed agent's token: %d", code)
	}
	if c := b.savedConfig(); len(c.Agents) != 2 || c.Owner.Name != "Alice Liddell" {
		t.Fatalf("saved: %+v %+v", c.Owner, c.Agents)
	}
}

// A removed agent is out at once: token and control.
func TestRemovedAgentLosesTokenAndControl(t *testing.T) {
	b := newDisconnectedBench(t)
	if code, body := b.rest("POST", "/api/v1/targets/board-01/control/acquire", agentSecret, nil); code != 200 {
		t.Fatalf("claude acquires: %d %v", code, body)
	}
	if code, body := b.admin("DELETE", "/api/v1/admin/agents/"+claudeID, nil); code != http.StatusNoContent {
		t.Fatalf("delete claude: %d %v", code, body)
	}
	if code, _ := b.raw("GET", "/api/v1/targets", agentSecret); code != http.StatusUnauthorized {
		t.Fatalf("claude's token: %d", code)
	}
	tg, _ := b.app.Registry.Get("board-01")
	if c := tg.Control(); c.State != "free" {
		t.Fatalf("control after removing claude: %+v", c)
	}
}

// A renamed agent keeps its token and the control it holds: holders are
// told apart by ID.
func TestRenamedAgentKeepsControl(t *testing.T) {
	b := newBench(t)
	if code, body := b.rest("POST", "/api/v1/targets/board-01/control/acquire", agentSecret, nil); code != 200 {
		t.Fatalf("claude acquires: %d %v", code, body)
	}
	if code, body := b.admin("PATCH", "/api/v1/admin/agents/"+claudeID, map[string]any{"name": "claude2"}); code != 200 {
		t.Fatalf("rename claude: %d %v", code, body)
	}
	tg, _ := b.app.Registry.Get("board-01")
	if c := tg.Control(); c.State == "free" || c.Holder == nil || c.Holder.ID != claudeID {
		t.Fatalf("control after renaming claude: %+v", c)
	}
	if code, body := b.rest("POST", "/api/v1/targets/board-01/consoles/uart0/write", agentSecret, map[string]any{"data": "\r"}); code != 200 {
		t.Fatalf("claude2 writes with the control it held: %d %v", code, body)
	}
}

// The owner signs in with the password alone; a wrong one is refused.
func TestOwnerLogin(t *testing.T) {
	b := newDisconnectedBench(t)
	if code, body := b.login("wrong-password"); code != http.StatusUnauthorized || body["code"] != "bad_login" {
		t.Fatalf("a wrong password: %d %v", code, body)
	}
	code, in := b.login(adminPassword)
	session, _ := in["token"].(string)
	actor, _ := in["actor"].(map[string]any)
	if code != 200 || !strings.HasPrefix(session, "bhs_") || in["owner"] != true || actor["name"] != adminName {
		t.Fatalf("login: %d %v", code, in)
	}
	code, who := b.rest("GET", "/api/v1/whoami", session, nil)
	if code != 200 || who["owner"] != true {
		t.Fatalf("whoami: %d %v", code, who)
	}
	if code, who := b.rest("GET", "/api/v1/whoami", agentSecret, nil); code != 200 || who["owner"] != false || who["actor"].(map[string]any)["id"] != claudeID {
		t.Fatalf("whoami of an agent: %d %v", code, who)
	}
	// The name the page used to send is refused, not ignored.
	if code, body := b.rest("POST", "/api/v1/login", "", map[string]any{"name": adminName, "password": adminPassword}); code != http.StatusBadRequest {
		t.Fatalf("login with a name: %d %v", code, body)
	}
}

// wsOpen opens the browser's console stream of board-01 with secret.
func (b *bench) wsOpen(ctx context.Context, secret string) *websocket.Conn {
	b.t.Helper()
	code, body := b.rest("POST", "/api/v1/ws-ticket", secret, nil)
	ticket, _ := body["ticket"].(string)
	if code != 200 || ticket == "" {
		b.t.Fatalf("ticket: %d %v", code, body)
	}
	url := "ws" + strings.TrimPrefix(b.srv.URL, "http") + "/ws/targets/board-01/consoles/uart0?ticket=" + ticket
	conn, _, err := websocket.Dial(ctx, url, nil)
	if err != nil {
		b.t.Fatal(err)
	}
	b.t.Cleanup(func() { _ = conn.CloseNow() })
	return conn
}

// wsNext returns the next JSON message of type typ, skipping console
// output and other messages. It fails the test if the socket closes first.
func wsNext(ctx context.Context, t *testing.T, conn *websocket.Conn, typ string) map[string]any {
	t.Helper()
	for {
		mt, data, err := conn.Read(ctx)
		if err != nil {
			t.Fatalf("waiting for %q: %v", typ, err)
		}
		if mt != websocket.MessageText {
			continue
		}
		var m map[string]any
		_ = json.Unmarshal(data, &m)
		if m["type"] == typ {
			return m
		}
	}
}

// wsSend sends a JSON message on the browser's stream.
func wsSend(ctx context.Context, t *testing.T, conn *websocket.Conn, m map[string]any) {
	t.Helper()
	data, _ := json.Marshal(m)
	if err := conn.Write(ctx, websocket.MessageText, data); err != nil {
		t.Fatal(err)
	}
}

// An open stream does not keep rights its agent has lost: when the
// board's agents may only view, the control the agent held is released
// and taking it again is refused; a removed agent's stream ends.
func TestOpenWebSocketFollowsAgentChanges(t *testing.T) {
	b := newBench(t)
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	conn := b.wsOpen(ctx, agentSecret)
	hello := wsNext(ctx, t, conn, "hello")
	if hello["owner"] == true {
		t.Fatalf("an agent's hello says owner: %v", hello)
	}
	wsNext(ctx, t, conn, "live")
	wsSend(ctx, t, conn, map[string]any{"type": "take"})
	wsNext(ctx, t, conn, "event")
	tg, _ := b.app.Registry.Get("board-01")
	if c := tg.Control(); c.Holder == nil || c.Holder.Name != "claude" {
		t.Fatalf("claude takes control: %+v", c)
	}

	setShare(t, b, "view", nil, http.StatusOK)
	eventually(t, "claude's control is released", func() bool { return tg.Control().State == "free" })
	wsSend(ctx, t, conn, map[string]any{"type": "take"})
	if m := wsNext(ctx, t, conn, "error"); m["code"] != "forbidden" {
		t.Fatalf("take after the board went to view: %v", m)
	}
	if c := tg.Control(); c.State != "free" {
		t.Fatalf("a watching agent took control: %+v", c)
	}

	if code, body := b.admin("DELETE", "/api/v1/admin/agents/"+claudeID, nil); code != http.StatusNoContent {
		t.Fatalf("delete claude: %d %v", code, body)
	}
	if m := wsNext(ctx, t, conn, "error"); !strings.Contains(m["error"].(string), "removed") {
		t.Fatalf("notice to a removed agent: %v", m)
	}
	for {
		if _, _, err := conn.Read(ctx); err != nil {
			if websocket.CloseStatus(err) != websocket.StatusPolicyViolation {
				t.Fatalf("the stream ended with %v, want a policy violation", err)
			}
			break
		}
	}
}

// busy makes board-01's uart0 print without pause until the test ends:
// for the first flood, far more than a socket holds, then a line every
// millisecond. A stream whose reader pauses during the flood is stuck
// sending when something changes, and has new output waiting whenever it
// looks again.
func (b *bench) busy(flood time.Duration) {
	b.t.Helper()
	tg, _ := b.app.Registry.Get("board-01")
	c, _ := tg.Console("uart0")
	ring := c.Ring()
	chunk := []byte(strings.Repeat(strings.Repeat("y", 62)+"\r\n", 512))
	line := []byte(strings.Repeat("z", 62) + "\r\n")
	stop := make(chan struct{})
	done := make(chan struct{})
	go func() {
		defer close(done)
		calm := time.Now().Add(flood)
		for {
			select {
			case <-stop:
				return
			case <-time.After(time.Millisecond):
			}
			if time.Now().Before(calm) {
				ring.Write(chunk)
			} else {
				ring.Write(line)
			}
		}
	}()
	b.t.Cleanup(func() { close(stop); <-done })
}

// wsClosed reads the stream until it closes and returns its close status.
// It fails the test if the stream is still open after wait.
func wsClosed(t *testing.T, conn *websocket.Conn, wait time.Duration) websocket.StatusCode {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), wait)
	defer cancel()
	for {
		if _, _, err := conn.Read(ctx); err != nil {
			if ctx.Err() != nil {
				t.Fatalf("the stream was still open after %v", wait)
			}
			return websocket.CloseStatus(err)
		}
	}
}

// A stream that is busy sending output still ends at once when its agent
// is removed or may no longer watch the console: the change must not be
// lost while the stream is sending.
func TestBusyWebSocketFollowsAgentChanges(t *testing.T) {
	for name, change := range map[string]func(t *testing.T, b *bench){
		"removed": func(t *testing.T, b *bench) {
			if code, body := b.admin("DELETE", "/api/v1/admin/agents/"+watcherID, nil); code != http.StatusNoContent {
				t.Fatalf("delete watcher: %d %v", code, body)
			}
		},
		"loses view": func(t *testing.T, b *bench) { setShare(t, b, "none", nil, http.StatusOK) },
	} {
		t.Run(name, func(t *testing.T) {
			b := newBench(t, func(cfg *config.Config, _ *fakedev.Device) { watchOnly(cfg) })
			ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
			defer cancel()
			conn := b.wsOpen(ctx, viewerSecret)
			wsNext(ctx, t, conn, "live")
			// The test reads nothing until the flood is over, so the
			// stream is stuck sending when the change happens.
			b.busy(500 * time.Millisecond)
			time.Sleep(400 * time.Millisecond)
			change(t, b)
			time.Sleep(200 * time.Millisecond)
			if st := wsClosed(t, conn, 3*time.Second); st != websocket.StatusPolicyViolation {
				t.Fatalf("the stream ended with %v, want a policy violation", st)
			}
		})
	}
}

// A board that uses the same port as a hidden one is "in use by another
// device": the refusal does not name the board the caller may not see.
func TestInUseDoesNotNameAHiddenBoard(t *testing.T) {
	b := newDisconnectedBench(t, withBoard2("none"))
	if err := b.app.connect("board-02", target.Actor{}, false); err != nil {
		t.Fatal(err)
	}
	if code, body := b.rest("POST", "/api/v1/targets/board-01/control/acquire", agentSecret, nil); code != 200 {
		t.Fatalf("claude acquires: %d %v", code, body)
	}
	for _, takeOver := range []bool{false, true} {
		code, body := b.rest("POST", "/api/v1/targets/board-01/connect", agentSecret, map[string]any{"take_over": takeOver})
		msg, _ := body["error"].(string)
		if code < 400 || strings.Contains(msg, "board-02") || body["device"] != nil || !strings.Contains(msg, "another device") {
			t.Errorf("connect (take over %v): %d %v", takeOver, code, body)
		}
	}
	b.rest("POST", "/api/v1/targets/board-01/control/release", agentSecret, nil)
	// The owner sees board-02 and is told its name.
	code, body := b.rest("POST", "/api/v1/targets/board-01/connect", humanSecret, nil)
	if code != http.StatusConflict || body["code"] != "in_use" || body["device"] != "board-02" {
		t.Fatalf("the owner connects board-01: %d %v", code, body)
	}
}

// A board's timeline and session log do not name another board that a
// reader of them may not see: not when a reconfigured board is not
// reconnected because the other has its port, nor when the other took the
// port over.
func TestTimelineDoesNotNameAHiddenBoard(t *testing.T) {
	noBoard := func(t *testing.T, b *bench, board, hidden string) {
		t.Helper()
		for _, path := range []string{"/events", "/log"} {
			_, raw := b.raw("GET", "/api/v1/targets/"+board+path, viewerSecret)
			if strings.Contains(raw, hidden) || !strings.Contains(raw, "another device") {
				t.Errorf("watcher reads %s of %s: %s", path, board, raw)
			}
		}
	}

	t.Run("not reconnected", func(t *testing.T) {
		// board-01, which the agents see, starts on a port of its own.
		var second *fakedev.Device
		b := newDisconnectedBench(t, withBoard2("none"), func(cfg *config.Config, _ *fakedev.Device) {
			var err error
			if second, err = fakedev.New(time.Second); err != nil {
				t.Skipf("no pty: %v", err)
			}
			t.Cleanup(func() { _ = second.Close() })
			cfg.Targets[0].Consoles[0].Port = second.Path
		})
		for _, name := range []string{"board-01", "board-02"} {
			if err := b.app.connect(name, target.Actor{}, false); err != nil {
				t.Fatal(err)
			}
		}
		// Moved to board-02's port, board-01 stays disconnected.
		_, device := b.admin("GET", "/api/v1/admin/targets/board-01", nil)
		device["consoles"].([]any)[0].(map[string]any)["port"] = b.dev.Path
		if code, body := b.admin("PUT", "/api/v1/admin/targets/board-01", device); code != 200 {
			t.Fatalf("move board-01: %d %v", code, body)
		}
		noBoard(t, b, "board-01", "board-02")
		// The server's log, which only the bench's owner reads, names it.
		if l := b.log.String(); !strings.Contains(l, "not reconnected") || !strings.Contains(l, "in_use_by=board-02") {
			t.Errorf("the log does not say which device has the port:\n%s", l)
		}
	})

	t.Run("taken over", func(t *testing.T) {
		// The agents see board-02 but not board-01.
		b := newDisconnectedBench(t, withBoard2("view"), func(cfg *config.Config, _ *fakedev.Device) {
			cfg.Targets[0].Agents = "none"
		})
		if err := b.app.connect("board-02", target.Actor{}, false); err != nil {
			t.Fatal(err)
		}
		if code, body := b.admin("POST", "/api/v1/targets/board-01/connect", map[string]any{"take_over": true}); code != 200 {
			t.Fatalf("take board-02's port over: %d %v", code, body)
		}
		noBoard(t, b, "board-02", "board-01")
		if l := b.log.String(); !strings.Contains(l, "device=board-02") || !strings.Contains(l, "for=board-01") {
			t.Errorf("the log does not say which device took the port:\n%s", l)
		}
	})
}

// Saving a device that does not exist is not found, whatever the body
// says about sharing.
func TestSaveOfAMissingDeviceIsNotFound(t *testing.T) {
	b := newDisconnectedBench(t)
	_, device := b.admin("GET", "/api/v1/admin/targets/board-01", nil)
	device["name"] = "board-99"
	for name, change := range map[string]func(map[string]any){
		"with the share":    func(d map[string]any) { d["agents"] = "view" },
		"without the share": func(d map[string]any) { delete(d, "agents"); delete(d, "share"); delete(d, "share_revision") },
	} {
		d := maps.Clone(device)
		change(d)
		if code, body := b.admin("PUT", "/api/v1/admin/targets/board-99", d); code != http.StatusNotFound || body["code"] != "not_found" {
			t.Errorf("%s: %d %v", name, code, body)
		}
	}
}
