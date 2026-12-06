//go:build !windows

package app

import (
	"context"
	"encoding/json"
	"maps"
	"net/http"
	"os"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/coder/websocket"
	"golang.org/x/crypto/bcrypt"

	"github.com/lyx10101010/embedded-benchhub/internal/config"
	"github.com/lyx10101010/embedded-benchhub/internal/fakedev"
	"github.com/lyx10101010/embedded-benchhub/internal/target"
)

// withBoard2 adds a second board, board-02, on the same simulated device
// as board-01 (devices start disconnected, so they do not compete for the
// port). Users without a grant have level there.
func withBoard2(level string) func(*config.Config, *fakedev.Device) {
	return func(cfg *config.Config, dev *fakedev.Device) {
		cfg.Targets = append(cfg.Targets, config.Target{
			Name:   "board-02",
			Access: &config.Access{Default: level},
			Consoles: []config.Console{{
				Name: "uart0", Driver: "serial", Port: dev.Path, Baud: 57600, Newline: `\r`,
			}},
		})
	}
}

// withCodex adds a second agent, codex, who operates board-01.
func withCodex(cfg *config.Config, _ *fakedev.Device) {
	cfg.Users = append(cfg.Users, config.User{Name: "codex", Kind: config.KindAgent, Token: agent2Secret})
	a := cfg.Targets[0].Access
	a.Grants = append(a.Grants, config.Grant{User: "codex", Level: "operate"})
}

// withPassword gives a harness user a password, hashed at bcrypt's
// lowest cost to keep the tests fast.
func withPassword(t *testing.T, user, password string) func(*config.Config, *fakedev.Device) {
	return func(cfg *config.Config, _ *fakedev.Device) {
		h, err := bcrypt.GenerateFromPassword([]byte(password), bcrypt.MinCost)
		if err != nil {
			t.Fatal(err)
		}
		u, ok := cfg.User(user)
		if !ok {
			t.Fatalf("no user %q", user)
		}
		u.PasswordHash = string(h)
	}
}

// login signs in with a name and password and returns the session.
func (b *bench) login(name, password string) (int, map[string]any) {
	b.t.Helper()
	return b.rest("POST", "/api/v1/login", "", map[string]any{"name": name, "password": password})
}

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

// claudeActor is the agent claude, for acquiring single consoles at the
// target layer.
var claudeActor = target.Actor{Kind: target.KindAgent, Name: "claude"}

// An agent granted one console operates that console only, and a board it
// has no grant on is hidden or read-only, as the board's default says.
func TestAgentOnlyItsConsoleAndBoard(t *testing.T) {
	for _, tc := range []struct{ board2, want string }{{"none", "[not_found]"}, {"view", "[forbidden]"}} {
		t.Run(tc.board2, func(t *testing.T) {
			second, err := fakedev.New(time.Second)
			if err != nil {
				t.Skipf("no pty: %v", err)
			}
			t.Cleanup(func() { _ = second.Close() })
			b := newDisconnectedBench(t, withRelay(t), withBoard2(tc.board2), func(cfg *config.Config, _ *fakedev.Device) {
				t0 := &cfg.Targets[0]
				t0.Consoles = append(t0.Consoles, config.Console{Name: "uart1", Driver: "serial", Port: second.Path, Baud: 57600})
				for i, g := range t0.Access.Grants {
					if g.User == "claude" {
						t0.Access.Grants[i].Consoles = []string{"uart0"}
					}
				}
			})
			// A disconnected board refuses writes before asking who writes.
			if err := b.app.connect("board-01", target.Actor{}, false); err != nil {
				t.Fatal(err)
			}
			board1, _ := b.app.Registry.Get("board-01")
			waitConnected(t, board1.Status)
			cs := b.mcp(agentSecret)
			// One console's grant does not give the whole board.
			if out, isErr := call(t, cs, "acquire_control", map[string]any{"target": "board-01"}); !isErr || !strings.HasPrefix(out, "[forbidden]") {
				t.Fatalf("acquire the whole of board-01: %v %s", isErr, out)
			}
			if _, err := board1.Acquire(claudeActor, []string{"uart0"}); err != nil {
				t.Fatalf("acquire uart0 of board-01: %v", err)
			}
			if out, isErr := call(t, cs, "console_write", map[string]any{"target": "board-01", "console": "uart1", "data": `\r`}); !isErr || !strings.HasPrefix(out, "[forbidden]") {
				t.Fatalf("write to the other console: %v %s", isErr, out)
			}
			if out, isErr := call(t, cs, "power_off", map[string]any{"target": "board-01"}); !isErr || !strings.HasPrefix(out, "[forbidden]") {
				t.Fatalf("power_off with one console's grant: %v %s", isErr, out)
			}
			if out, isErr := call(t, cs, "acquire_control", map[string]any{"target": "board-02"}); !isErr || !strings.HasPrefix(out, tc.want) {
				t.Fatalf("acquire board-02 (default %s): %v %s", tc.board2, isErr, out)
			}
		})
	}
}

// A board the caller may not see answers exactly as a board that does not
// exist, over REST and MCP.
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
	// The caller's own level comes with the status.
	if code, st := b.rest("GET", "/api/v1/targets/board-01", agentSecret, nil); code != 200 || st["your_level"] != "operate" {
		t.Fatalf("REST status of board-01: %d %v", code, st)
	}
	if _, raw := b.raw("GET", "/api/v1/targets", viewerSecret); !strings.Contains(raw, `"your_level":"view"`) {
		t.Fatalf("watcher's list: %s", raw)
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
	if out, isErr := call(t, cs, "status", map[string]any{"target": "board-01"}); isErr || !strings.Contains(out, `"your_level": "operate"`) {
		t.Fatalf("MCP status of board-01: %s", out)
	}
}

// A person signs in with a name and password, from any machine; an
// administrator then has the administrator's pages.
func TestLoginAndRemoteAdmin(t *testing.T) {
	b := newDisconnectedBench(t)
	code, root := b.admin("POST", "/api/v1/admin/users", map[string]any{
		"name": "root", "kind": "human", "admin": true, "password": "correct horse",
	})
	if code != http.StatusCreated || root["name"] != "root" || root["admin"] != true || root["has_password"] != true || !strings.HasPrefix(root["token"].(string), "bh_") {
		t.Fatalf("create root: %d %v", code, root)
	}
	if _, ok := root["password_hash"]; ok {
		t.Fatalf("the password hash is shown: %v", root)
	}

	for _, c := range []struct{ name, pw string }{{"root", "wrong horse"}, {"nobody", "correct horse"}, {"claude", agentSecret}} {
		code, body := b.login(c.name, c.pw)
		if code != http.StatusUnauthorized || body["code"] != "bad_login" || body["error"] != "wrong user name or password" {
			t.Fatalf("login %s/%s: %d %v", c.name, c.pw, code, body)
		}
	}
	code, in := b.login("root", "correct horse")
	session, _ := in["token"].(string)
	if code != 200 || !strings.HasPrefix(session, "bhs_") || in["admin"] != true || in["actor"].(map[string]any)["name"] != "root" {
		t.Fatalf("login: %d %v", code, in)
	}
	if code, body := b.rest("GET", "/api/v1/admin/settings", session, nil); code != 200 {
		t.Fatalf("settings with root's session: %d %v", code, body)
	}
	if code, me := b.rest("GET", "/api/v1/whoami", session, nil); code != 200 || me["admin"] != true || me["actor"].(map[string]any)["name"] != "root" {
		t.Fatalf("whoami: %d %v", code, me)
	}
	if code, body := b.rest("GET", "/api/v1/admin/settings", root["token"].(string), nil); code != 200 {
		t.Fatalf("settings with root's token: %d %v", code, body)
	}
	if code, body := b.rest("GET", "/api/v1/admin/settings", humanSecret, nil); code != http.StatusForbidden {
		t.Fatalf("settings with alice's token: %d %v", code, body)
	}
	// Signing out ends the session, not the token.
	if code, _ := b.raw("POST", "/api/v1/logout", session); code != http.StatusNoContent {
		t.Fatalf("logout: %d", code)
	}
	if code, _ := b.rest("GET", "/api/v1/admin/settings", session, nil); code != http.StatusUnauthorized {
		t.Fatalf("settings after logout: %d", code)
	}
	if code, _ := b.rest("GET", "/api/v1/whoami", root["token"].(string), nil); code != 200 {
		t.Fatalf("root's token after logout: %d", code)
	}
}

// Users are administered over the API: listed with their tokens, created,
// changed, given a new token, and refused when invalid. Only
// administrators may.
func TestUserAdministration(t *testing.T) {
	b := newDisconnectedBench(t)
	code, raw := b.do("GET", "/api/v1/admin/users", "", nil)
	var users []map[string]any
	if err := json.Unmarshal([]byte(raw), &users); code != 200 || err != nil || len(users) != len(benchUsers()) {
		t.Fatalf("list: %d %s", code, raw)
	}
	if users[0]["name"] != "alice" || users[0]["kind"] != "human" || users[0]["token"] != humanSecret || users[0]["has_password"] != false || users[0]["ssh_keys"] == nil {
		t.Fatalf("alice listed as %v", users[0])
	}
	for _, path := range []string{"/api/v1/admin/users", "/api/v1/admin/users/claude/grants"} {
		if code, _ := b.raw("GET", path, humanSecret); code != http.StatusForbidden {
			t.Fatalf("alice lists %s: %d", path, code)
		}
	}
	if code, _ := b.rest("POST", "/api/v1/admin/users", humanSecret, map[string]any{"name": "mallory", "admin": true}); code != http.StatusForbidden {
		t.Fatalf("alice creates an administrator: %d", code)
	}

	code, gpt := b.admin("POST", "/api/v1/admin/users", map[string]any{"name": "gpt", "kind": "agent", "ble": true})
	token, _ := gpt["token"].(string)
	if code != http.StatusCreated || gpt["kind"] != "agent" || gpt["ble"] != true || len(token) < config.MinTokenLength {
		t.Fatalf("create agent: %d %v", code, gpt)
	}
	if code, me := b.rest("GET", "/api/v1/whoami", token, nil); code != 200 || me["actor"].(map[string]any)["kind"] != "agent" {
		t.Fatalf("the new agent's token: %d %v", code, me)
	}
	if c, err := config.Load(b.app.Settings().ConfigPath); err != nil {
		t.Fatal(err)
	} else if u, ok := c.User("gpt"); !ok || u.Token != token {
		t.Fatalf("not saved: %+v", c.Users)
	}

	for name, body := range map[string]map[string]any{
		"bad name":        {"name": "Bad Name"},
		"reserved name":   {"name": "local"},
		"duplicate":       {"name": "alice"},
		"agent admin":     {"name": "bot", "kind": "agent", "admin": true},
		"agent password":  {"name": "bot", "kind": "agent", "password": "long enough"},
		"short password":  {"name": "carol", "password": "short"},
		"bad kind":        {"name": "carol", "kind": "robot"},
		"bad ssh key":     {"name": "carol", "ssh_keys": []string{"not a key"}},
		"no name":         {"kind": "human"},
		"unknown field":   {"name": "carol", "role": "agent"},
		"admin as string": {"name": "carol", "admin": "yes"},
	} {
		if code, out := b.admin("POST", "/api/v1/admin/users", body); code != http.StatusBadRequest {
			t.Errorf("%s: %d %v", name, code, out)
		}
	}
	if code, out := b.admin("PATCH", "/api/v1/admin/users/nobody", map[string]any{"ble": true}); code != http.StatusNotFound || out["code"] != "not_found" {
		t.Errorf("patch unknown user: %d %v", code, out)
	}
	if code, out := b.admin("DELETE", "/api/v1/admin/users/nobody", nil); code != http.StatusNotFound {
		t.Errorf("delete unknown user: %d %v", code, out)
	}
	if code, out := b.admin("POST", "/api/v1/admin/users/nobody/token", nil); code != http.StatusNotFound {
		t.Errorf("rotate unknown user: %d %v", code, out)
	}

	// Name and kind are only for creating; a password can be set and
	// removed.
	code, alice := b.admin("PATCH", "/api/v1/admin/users/alice", map[string]any{"name": "eve", "kind": "agent", "password": "alice-password"})
	if code != 200 || alice["name"] != "alice" || alice["kind"] != "human" || alice["has_password"] != true {
		t.Fatalf("patch alice: %d %v", code, alice)
	}
	if code, _ := b.login("alice", "alice-password"); code != 200 {
		t.Fatalf("alice logs in with her new password: %d", code)
	}
	if code, alice := b.admin("PATCH", "/api/v1/admin/users/alice", map[string]any{"password": ""}); code != 200 || alice["has_password"] != false {
		t.Fatalf("remove alice's password: %d %v", code, alice)
	}
	if code, _ := b.login("alice", "alice-password"); code != http.StatusUnauthorized {
		t.Fatalf("alice logs in without a password: %d", code)
	}

	// A new token replaces the old one at once.
	code, rotated := b.admin("POST", "/api/v1/admin/users/gpt/token", nil)
	if code != 200 || rotated["token"] == token || len(rotated["token"].(string)) < config.MinTokenLength {
		t.Fatalf("rotate: %d %v", code, rotated)
	}
	if code, _ := b.raw("GET", "/api/v1/whoami", token); code != http.StatusUnauthorized {
		t.Fatalf("old token after rotation: %d", code)
	}
	if code, _ := b.raw("GET", "/api/v1/whoami", rotated["token"].(string)); code != 200 {
		t.Fatalf("new token after rotation: %d", code)
	}
}

// Grants can be edited from the user's side; the boards change with them.
func TestUserGrantsEndpointEditsTargets(t *testing.T) {
	b := newDisconnectedBench(t, withBoard2("none"))
	code, raw := b.putGrants("claude", []map[string]any{{"target": "board-02", "level": "operate"}})
	var out struct {
		Grants []config.UserGrant `json:"grants"`
	}
	err := json.Unmarshal([]byte(raw), &out)
	if grants := out.Grants; code != 200 || err != nil || len(grants) != 1 || grants[0].Target != "board-02" || grants[0].Level != "operate" {
		t.Fatalf("put grants: %d %s", code, raw)
	}
	_, board2 := b.do("GET", "/api/v1/admin/targets/board-02", "", nil)
	var tc config.Target
	if err := json.Unmarshal([]byte(board2), &tc); err != nil || tc.Access == nil || tc.Access.Default != "none" ||
		len(tc.Access.Grants) != 1 || tc.Access.Grants[0].User != "claude" || tc.Access.Grants[0].Level != "operate" || tc.Access.Grants[0].Consoles != nil {
		t.Fatalf("board-02 access: %s", board2)
	}
	_, board1 := b.admin("GET", "/api/v1/admin/targets/board-01", nil)
	if a, _ := json.Marshal(board1["access"]); strings.Contains(string(a), "claude") || !strings.Contains(string(a), "alice") {
		t.Fatalf("board-01 access: %s", a)
	}
	if code, raw := b.do("GET", "/api/v1/admin/users/claude/grants", "", nil); code != 200 || !strings.Contains(raw, `"target":"board-02"`) || strings.Contains(raw, "board-01") {
		t.Fatalf("get grants: %d %s", code, raw)
	}
	// It applies at once.
	if code, body := b.rest("POST", "/api/v1/targets/board-02/control/acquire", agentSecret, nil); code != 200 {
		t.Fatalf("claude acquires board-02: %d %v", code, body)
	}
	if code, body := b.rest("POST", "/api/v1/targets/board-01/control/acquire", agentSecret, nil); code != http.StatusForbidden || body["code"] != "forbidden" {
		t.Fatalf("claude acquires board-01: %d %v", code, body)
	}
	// Invalid grants change nothing.
	for name, g := range map[string][]map[string]any{
		"unknown board":   {{"target": "board-99", "level": "view"}},
		"manage":          {{"target": "board-01", "level": "manage"}},
		"no such console": {{"target": "board-01", "level": "operate", "consoles": []string{"uart9"}}},
	} {
		if code, raw := b.putGrants("claude", g); code != http.StatusBadRequest {
			t.Errorf("%s: %d %s", name, code, raw)
		}
	}
	if code, raw := b.do("PUT", "/api/v1/admin/users/Bad%20Name/grants", "", map[string]any{"grants": []map[string]any{{"target": "board-01", "level": "view"}}}); code != http.StatusBadRequest {
		t.Errorf("grant to a bad name: %d %s", code, raw)
	}
	if code, raw := b.do("GET", "/api/v1/admin/users/claude/grants", "", nil); code != 200 || !strings.Contains(raw, `"target":"board-02"`) {
		t.Fatalf("grants after refused changes: %d %s", code, raw)
	}
}

// A removed user is out at once: token, sessions and control.
func TestRemovedUserLosesTokenSessionsAndControl(t *testing.T) {
	b := newDisconnectedBench(t, withPassword(t, "alice", "alice-password"))
	code, in := b.login("alice", "alice-password")
	session, _ := in["token"].(string)
	if code != 200 || session == "" {
		t.Fatalf("login: %d %v", code, in)
	}
	if code, body := b.rest("POST", "/api/v1/targets/board-01/control/acquire", session, nil); code != 200 {
		t.Fatalf("alice acquires: %d %v", code, body)
	}
	if code, body := b.admin("DELETE", "/api/v1/admin/users/alice", nil); code != http.StatusNoContent {
		t.Fatalf("delete alice: %d %v", code, body)
	}
	if code, _ := b.raw("GET", "/api/v1/targets", humanSecret); code != http.StatusUnauthorized {
		t.Fatalf("alice's token: %d", code)
	}
	if code, _ := b.raw("GET", "/api/v1/targets", session); code != http.StatusUnauthorized {
		t.Fatalf("alice's session: %d", code)
	}
	tg, _ := b.app.Registry.Get("board-01")
	if c := tg.Control(); c.State != "free" {
		t.Fatalf("control after removing alice: %+v", c)
	}
	_, board1 := b.admin("GET", "/api/v1/admin/targets/board-01", nil)
	if a, _ := json.Marshal(board1["access"]); strings.Contains(string(a), "alice") {
		t.Fatalf("alice's grant is left: %s", a)
	}
	if code, raw := b.do("GET", "/api/v1/admin/users", "", nil); code != 200 || strings.Contains(raw, `"alice"`) {
		t.Fatalf("users after removing alice: %s", raw)
	}
}

// An administrator may delete their own account while another
// administrator who is a person remains; the last one may not, so nobody
// locks the bench out by accident. Nobody drops their own admin flag.
func TestAdminRemovesSelf(t *testing.T) {
	b := newDisconnectedBench(t)
	tokens := map[string]string{}
	for _, name := range []string{"root", "kim"} {
		code, body := b.admin("POST", "/api/v1/admin/users", map[string]any{"name": name, "admin": true, "password": "correct horse"})
		if code != http.StatusCreated {
			t.Fatalf("create %s: %d %v", name, code, body)
		}
		tokens[name], _ = body["token"].(string)
	}
	_, in := b.login("root", "correct horse")
	session, _ := in["token"].(string)
	if code, body := b.rest("PATCH", "/api/v1/admin/users/root", session, map[string]any{"admin": false}); code != http.StatusForbidden || body["code"] != "forbidden" {
		t.Fatalf("root drops own admin: %d %v", code, body)
	}
	// Other changes to oneself, and changes to others, are fine.
	if code, body := b.rest("PATCH", "/api/v1/admin/users/root", session, map[string]any{"ble": true, "admin": true}); code != 200 {
		t.Fatalf("root changes own BLE: %d %v", code, body)
	}
	if code, body := b.rest("DELETE", "/api/v1/admin/users/watcher", session, nil); code != http.StatusNoContent {
		t.Fatalf("root removes watcher: %d %v", code, body)
	}
	// With the harness's administrator and kim left, root may go, and
	// root's session ends.
	if code, body := b.rest("DELETE", "/api/v1/admin/users/root", session, nil); code != http.StatusNoContent {
		t.Fatalf("root removes root: %d %v", code, body)
	}
	if code, _ := b.raw("GET", "/api/v1/targets", session); code != http.StatusUnauthorized {
		t.Fatalf("root's session after removing root: %d", code)
	}
	// kim removes the harness's administrator, and is then the last one.
	_, in = b.login("kim", "correct horse")
	kim, _ := in["token"].(string)
	if code, body := b.rest("DELETE", "/api/v1/admin/users/"+adminName, kim, nil); code != http.StatusNoContent {
		t.Fatalf("kim removes %s: %d %v", adminName, code, body)
	}
	code, body := b.rest("DELETE", "/api/v1/admin/users/kim", kim, nil)
	if code != http.StatusForbidden || body["code"] != "forbidden" {
		t.Fatalf("the last administrator removes herself: %d %v", code, body)
	}
	if msg, _ := body["error"].(string); !strings.Contains(msg, "last administrator") || strings.Contains(msg, "device") {
		t.Fatalf("refusal: %q", msg)
	}
	if code, _ := b.raw("GET", "/api/v1/admin/users", kim); code != 200 {
		t.Fatalf("kim after the refusal: %d", code)
	}
	// A person who is not an administrator removes nobody, not even
	// herself.
	if code, _ := b.rest("DELETE", "/api/v1/admin/users/alice", humanSecret, nil); code != http.StatusForbidden {
		t.Fatalf("alice removes alice: %d", code)
	}
	// Once kim has no password, nobody can sign in to the page as an
	// administrator and setup is needed already: her removal protects
	// nothing, so she may go, with her token.
	if code, body := b.rest("PATCH", "/api/v1/admin/users/kim", kim, map[string]any{"password": ""}); code != 200 {
		t.Fatalf("kim removes her password: %d %v", code, body)
	}
	if code, body := b.rest("DELETE", "/api/v1/admin/users/kim", tokens["kim"], nil); code != http.StatusNoContent {
		t.Fatalf("kim, without a password, removes herself: %d %v", code, body)
	}
}

// Renaming a user keeps the token, the password, the grants and the
// browser sessions under the new name; control held under the old name is
// released. Only administrators may rename, and only to a free, valid
// name.
func TestRenameUser(t *testing.T) {
	b := newDisconnectedBench(t, withPassword(t, "alice", "alice-password"))
	code, in := b.login("alice", "alice-password")
	session, _ := in["token"].(string)
	if code != 200 || session == "" {
		t.Fatalf("login: %d %v", code, in)
	}
	if code, body := b.rest("POST", "/api/v1/targets/board-01/control/acquire", session, nil); code != 200 {
		t.Fatalf("alice acquires: %d %v", code, body)
	}

	// Refused: not an administrator, unknown user, bad, reserved or taken
	// name, a bad body. Nothing changes.
	if code, body := b.rest("POST", "/api/v1/admin/users/alice/rename", humanSecret, map[string]any{"name": "alicia"}); code != http.StatusForbidden || body["code"] != "admin_only" {
		t.Fatalf("alice renames herself without admin: %d %v", code, body)
	}
	if code, body := b.rest("POST", "/api/v1/admin/users/claude/rename", agentSecret, map[string]any{"name": "claudia"}); code != http.StatusForbidden {
		t.Fatalf("an agent renames itself: %d %v", code, body)
	}
	if code, body := b.admin("POST", "/api/v1/admin/users/nobody/rename", map[string]any{"name": "somebody"}); code != http.StatusNotFound || body["code"] != "not_found" {
		t.Fatalf("rename an unknown user: %d %v", code, body)
	}
	for why, body := range map[string]map[string]any{
		"bad name":       {"name": "Alice Smith"},
		"empty name":     {"name": ""},
		"slash":          {"name": "a/b"},
		"reserved local": {"name": "local"},
		"reserved self":  {"name": "benchhub"},
		"taken":          {"name": "watcher"},
		"unknown field":  {"name": "alicia", "kind": "agent"},
		"not a string":   {"name": 7},
	} {
		if code, out := b.admin("POST", "/api/v1/admin/users/alice/rename", body); code != http.StatusBadRequest {
			t.Errorf("%s: %d %v", why, code, out)
		}
	}
	if code, me := b.rest("GET", "/api/v1/whoami", session, nil); code != 200 || me["actor"].(map[string]any)["name"] != "alice" {
		t.Fatalf("alice after refused renames: %d %v", code, me)
	}
	tg, _ := b.app.Registry.Get("board-01")
	if c := tg.Control(); c.State == "free" {
		t.Fatalf("a refused rename released control: %+v", c)
	}

	code, out := b.admin("POST", "/api/v1/admin/users/alice/rename", map[string]any{"name": "alicia"})
	if code != 200 || out["name"] != "alicia" || out["token"] != humanSecret || out["has_password"] != true || out["kind"] != "human" {
		t.Fatalf("rename alice: %d %v", code, out)
	}
	for what, secret := range map[string]string{"token": humanSecret, "session": session} {
		if code, me := b.rest("GET", "/api/v1/whoami", secret, nil); code != 200 || me["actor"].(map[string]any)["name"] != "alicia" {
			t.Fatalf("alice's %s after the rename: %d %v", what, code, me)
		}
	}
	if code, _ := b.login("alice", "alice-password"); code != http.StatusUnauthorized {
		t.Fatalf("the old name logs in: %d", code)
	}
	if code, _ := b.login("alicia", "alice-password"); code != 200 {
		t.Fatalf("the new name does not log in: %d", code)
	}
	if c := tg.Control(); c.State != "free" {
		t.Fatalf("control held under the old name: %+v", c)
	}
	// The grant moved: alicia still manages board-01.
	if code, body := b.rest("GET", "/api/v1/targets/board-01", session, nil); code != 200 || body["your_level"] != "manage" {
		t.Fatalf("alicia's level on board-01: %d %v", code, body)
	}
	saved, err := config.Load(b.app.Settings().ConfigPath)
	if err != nil {
		t.Fatal(err)
	}
	if _, ok := saved.User("alice"); ok {
		t.Fatal("the saved users still have alice")
	}
	if u, ok := saved.User("alicia"); !ok || u.Token != humanSecret || u.PasswordHash == "" {
		t.Fatalf("saved alicia: %+v %v", u, ok)
	}
	if g := saved.GrantsOf("alicia"); len(g) != 1 || g[0].Target != "board-01" || g[0].Level != "manage" {
		t.Fatalf("alicia's saved grants: %+v", g)
	}
	if g := saved.GrantsOf("alice"); len(g) != 0 {
		t.Fatalf("grants left under the old name: %+v", g)
	}

	// An administrator may rename themselves and keeps the session.
	code, in = b.login(adminName, adminPassword)
	adaSession, _ := in["token"].(string)
	if code != 200 {
		t.Fatalf("ada logs in: %d %v", code, in)
	}
	if code, out := b.rest("POST", "/api/v1/admin/users/"+adminName+"/rename", adaSession, map[string]any{"name": "ada2"}); code != 200 || out["name"] != "ada2" || out["admin"] != true {
		t.Fatalf("ada renames herself: %d %v", code, out)
	}
	if code, me := b.rest("GET", "/api/v1/whoami", adaSession, nil); code != 200 || me["actor"].(map[string]any)["name"] != "ada2" || me["admin"] != true {
		t.Fatalf("ada's session after renaming herself: %d %v", code, me)
	}
}

// Renaming a device keeps its grants, whether the edit sends them back or
// leaves them out.
func TestRenameKeepsGrants(t *testing.T) {
	b := newDisconnectedBench(t)
	rename := func(from, to string, keepAccess bool) {
		t.Helper()
		code, device := b.admin("GET", "/api/v1/admin/targets/"+from, nil)
		if code != 200 || device["access"] == nil {
			t.Fatalf("get %s: %d %v", from, code, device)
		}
		device["name"] = to
		if !keepAccess {
			delete(device, "access")
		}
		if code, body := b.admin("PUT", "/api/v1/admin/targets/"+from, device); code != 200 {
			t.Fatalf("rename %s to %s: %d %v", from, to, code, body)
		}
		if code, body := b.rest("POST", "/api/v1/targets/"+to+"/control/acquire", agentSecret, nil); code != 200 {
			t.Fatalf("claude acquires %s: %d %v", to, code, body)
		}
		if code, body := b.rest("GET", "/api/v1/targets/"+to, viewerSecret, nil); code != 200 || body["your_level"] != "view" {
			t.Fatalf("watcher sees %s: %d %v", to, code, body)
		}
	}
	rename("board-01", "board-renamed", true)
	rename("board-renamed", "board-03", false)
	saved, err := config.Load(b.app.Settings().ConfigPath)
	if err != nil {
		t.Fatal(err)
	}
	if g := saved.GrantsOf("claude"); len(g) != 1 || g[0].Target != "board-03" || g[0].Level != "operate" {
		t.Fatalf("claude's saved grants: %+v", g)
	}
	if i := slices.IndexFunc(saved.Targets, func(t config.Target) bool { return t.Name == "board-03" }); i < 0 || saved.Targets[i].Access.Default != "view" {
		t.Fatalf("saved targets: %+v", saved.Targets)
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

// An open browser tab does not keep rights its user has lost: a demoted
// administrator may only do what the board allows everyone, and a removed
// user's stream ends.
func TestOpenWebSocketFollowsUserChanges(t *testing.T) {
	b := newDisconnectedBench(t)
	if code, body := b.admin("POST", "/api/v1/admin/users", map[string]any{"name": "root", "admin": true, "password": "correct horse"}); code != http.StatusCreated {
		t.Fatalf("create root: %d %v", code, body)
	}
	_, in := b.login("root", "correct horse")
	session, _ := in["token"].(string)
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	conn := b.wsOpen(ctx, session)
	wsNext(ctx, t, conn, "live")
	wsSend(ctx, t, conn, map[string]any{"type": "take"})
	wsNext(ctx, t, conn, "event")
	tg, _ := b.app.Registry.Get("board-01")
	if c := tg.Control(); c.Holder == nil || c.Holder.Name != "root" {
		t.Fatalf("root takes control: %+v", c)
	}

	// Demoted, root has no grant on board-01, whose default is view: the
	// control root held is released, and taking it again is refused.
	if code, body := b.admin("PATCH", "/api/v1/admin/users/root", map[string]any{"admin": false}); code != 200 {
		t.Fatalf("demote root: %d %v", code, body)
	}
	if c := tg.Control(); c.State != "free" {
		t.Fatalf("a demoted administrator kept control: %+v", c)
	}
	wsSend(ctx, t, conn, map[string]any{"type": "take"})
	if m := wsNext(ctx, t, conn, "error"); m["code"] != "forbidden" {
		t.Fatalf("take after demotion: %v", m)
	}
	if c := tg.Control(); c.State != "free" {
		t.Fatalf("a demoted administrator took control: %+v", c)
	}

	if code, body := b.admin("DELETE", "/api/v1/admin/users/root", nil); code != http.StatusNoContent {
		t.Fatalf("delete root: %d %v", code, body)
	}
	if m := wsNext(ctx, t, conn, "error"); !strings.Contains(m["error"].(string), "removed") {
		t.Fatalf("notice to a removed user: %v", m)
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

// withShellOnlyAgent gives board-01 a second console, uart1, on another
// simulated device, hides the board from users without a grant and grants
// claude operate on uart1 only. alice still manages the board.
func withShellOnlyAgent(t *testing.T) func(*config.Config, *fakedev.Device) {
	return func(cfg *config.Config, _ *fakedev.Device) {
		second, err := fakedev.New(time.Second)
		if err != nil {
			t.Skipf("no pty: %v", err)
		}
		t.Cleanup(func() { _ = second.Close() })
		t0 := &cfg.Targets[0]
		t0.Consoles = append(t0.Consoles, config.Console{Name: "uart1", Driver: "serial", Port: second.Path, Baud: 57600, Newline: `\r`})
		t0.Access = &config.Access{Default: "none", Grants: []config.Grant{
			{User: "alice", Level: "manage"},
			{User: "claude", Level: "operate", Consoles: []string{"uart1"}},
		}}
	}
}

// An agent granted one console of a board others cannot see reads that
// console only: not the other console's output, not the keys others typed
// there in the session log, and nothing of the board as a whole.
func TestShellOnlyAgentReadsOnlyItsConsole(t *testing.T) {
	b := newDisconnectedBench(t, withRelay(t), withShellOnlyAgent(t))
	if err := b.app.connect("board-01", target.Actor{}, false); err != nil {
		t.Fatal(err)
	}
	board, _ := b.app.Registry.Get("board-01")
	waitConnected(t, board.Status)

	// alice types a secret on uart0.
	if code, body := b.rest("POST", "/api/v1/targets/board-01/control/acquire", humanSecret, nil); code != 200 {
		t.Fatalf("alice acquires: %d %v", code, body)
	}
	if code, body := b.rest("POST", "/api/v1/targets/board-01/consoles/uart0/write", humanSecret, map[string]any{"data": "secret-uart0\r"}); code != 200 {
		t.Fatalf("alice writes: %d %v", code, body)
	}
	b.rest("POST", "/api/v1/targets/board-01/control/release", humanSecret, nil)

	const base = "/api/v1/targets/board-01"
	for _, path := range []string{base + "/consoles/uart0/read", base + "/power"} {
		if code, body := b.rest("GET", path, agentSecret, nil); code != http.StatusForbidden || body["code"] != "forbidden" {
			t.Errorf("GET %s: %d %v", path, code, body)
		}
	}
	if code, body := b.rest("POST", base+"/consoles/uart0/expect", agentSecret, map[string]any{"pattern": "x", "since": 0, "timeout_ms": 10}); code != http.StatusForbidden {
		t.Errorf("expect on uart0: %d %v", code, body)
	}
	if code, body := b.rest("GET", base+"/consoles/uart1/read", agentSecret, nil); code != 200 {
		t.Errorf("read uart1: %d %v", code, body)
	}
	if code, st := b.rest("GET", base, agentSecret, nil); code != 200 || st["power"] != nil || len(st["consoles"].([]any)) != 2 {
		t.Errorf("status: %d %v", code, st)
	}

	cs := b.mcp(agentSecret)
	for name, args := range map[string]map[string]any{
		"console_read":   {"console": "uart0"},
		"console_expect": {"console": "uart0", "pattern": "x", "since": 0, "timeout_ms": 10},
		"power_status":   {},
	} {
		if out, isErr := call(t, cs, name, args); !isErr || !strings.HasPrefix(out, "[forbidden]") {
			t.Errorf("%s: %v %s", name, isErr, out)
		}
	}
	if _, err := board.Acquire(claudeActor, []string{"uart1"}); err != nil {
		t.Fatalf("claude acquires uart1: %v", err)
	}
	if out, isErr := call(t, cs, "console_write", map[string]any{"console": "uart1", "data": `hello-uart1\r`}); isErr {
		t.Fatalf("claude writes uart1: %s", out)
	}
	out, isErr := call(t, cs, "get_log", nil)
	if isErr || strings.Contains(out, "secret-uart0") || strings.Contains(out, "acquired control") || !strings.Contains(out, "hello-uart1") {
		t.Errorf("get_log: %v %s", isErr, out)
	}
	_, raw := b.raw("GET", base+"/log", agentSecret)
	var entries []map[string]any
	if err := json.Unmarshal([]byte(raw), &entries); err != nil || len(entries) == 0 {
		t.Fatalf("REST log: %v %s", err, raw)
	}
	for _, e := range entries {
		if e["console"] != "uart1" {
			t.Errorf("REST log shows %v", e)
		}
	}
	_, raw = b.raw("GET", base+"/events", agentSecret)
	if strings.Contains(raw, `"console":"uart0"`) || strings.Contains(raw, `"kind":"connection"`) {
		t.Errorf("events: %s", raw)
	}
	if code, body := b.rest("GET", base+"/log?console=uart0", agentSecret, nil); code != http.StatusForbidden {
		t.Errorf("REST log of uart0: %d %v", code, body)
	}

	// Nor can the browser's stream of uart0 be opened.
	_, body := b.rest("POST", "/api/v1/ws-ticket", agentSecret, nil)
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	url := "ws" + strings.TrimPrefix(b.srv.URL, "http") + "/ws/targets/board-01/consoles/uart0?ticket=" + body["ticket"].(string)
	if conn, resp, err := websocket.Dial(ctx, url, nil); err == nil {
		_ = conn.CloseNow()
		t.Error("the stream of uart0 opened for claude")
	} else if resp == nil || resp.StatusCode != http.StatusForbidden {
		t.Errorf("stream of uart0: %v %v", resp, err)
	}
}

// A device dialog opened before someone changed a user's grants must not
// save the old grants back: the save is refused, and the grants stay.
func TestDeviceSaveDoesNotResurrectGrants(t *testing.T) {
	b := newDisconnectedBench(t)
	code, device := b.admin("GET", "/api/v1/admin/targets/board-01", nil)
	rev, _ := device["access_revision"].(string)
	if code != 200 || rev == "" {
		t.Fatalf("get board-01: %d %v", code, device)
	}
	// Meanwhile claude's grant on board-01 is taken away.
	if code, raw := b.putGrants("claude", []map[string]any{}); code != 200 {
		t.Fatalf("revoke claude: %d %s", code, raw)
	}
	device["description"] = "edited"
	code, body := b.admin("PUT", "/api/v1/admin/targets/board-01", device)
	if code != http.StatusConflict || body["code"] != "conflict" ||
		body["error"] != "the access of this device changed since you opened it; reopen the device" {
		t.Fatalf("save with the old access: %d %v", code, body)
	}
	if code, raw := b.do("GET", "/api/v1/admin/users/claude/grants", "", nil); code != 200 || strings.Contains(raw, "board-01") {
		t.Fatalf("claude's grants after the refused save: %d %s", code, raw)
	}
	if code, body := b.rest("POST", "/api/v1/targets/board-01/control/acquire", agentSecret, nil); code != http.StatusForbidden {
		t.Fatalf("claude acquires after the refused save: %d %v", code, body)
	}

	// Reopened, the device saves; without access it keeps the access.
	_, device = b.admin("GET", "/api/v1/admin/targets/board-01", nil)
	if device["access_revision"] == rev {
		t.Fatalf("the revision did not change with the access: %v", rev)
	}
	device["description"] = "edited"
	if code, body := b.admin("PUT", "/api/v1/admin/targets/board-01", device); code != 200 || body["description"] != "edited" {
		t.Fatalf("save after reopening: %d %v", code, body)
	}
	delete(device, "access")
	delete(device, "access_revision")
	device["description"] = "edited again"
	if code, body := b.admin("PUT", "/api/v1/admin/targets/board-01", device); code != 200 {
		t.Fatalf("save without access: %d %v", code, body)
	}
	saved, err := config.Load(b.app.Settings().ConfigPath)
	if err != nil {
		t.Fatal(err)
	}
	if g := saved.GrantsOf("claude"); len(g) != 0 {
		t.Fatalf("claude's saved grants: %+v", g)
	}
	raw, err := os.ReadFile(b.app.Settings().ConfigPath)
	if err != nil || strings.Contains(string(raw), "revision") {
		t.Fatalf("the revision is saved: %v %s", err, raw)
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
	// alice sees board-02 and is told its name.
	if code, body := b.rest("POST", "/api/v1/targets/board-01/connect", humanSecret, nil); code != http.StatusConflict {
		t.Fatalf("alice connects while claude holds control: %d %v", code, body)
	}
	b.rest("POST", "/api/v1/targets/board-01/control/release", agentSecret, nil)
	_, board2 := b.admin("GET", "/api/v1/admin/targets/board-02", nil)
	board2["access"] = map[string]any{"default": "view"}
	if code, body := b.admin("PUT", "/api/v1/admin/targets/board-02", board2); code != 200 {
		t.Fatalf("show board-02: %d %v", code, body)
	}
	if err := b.app.connect("board-02", target.Actor{}, false); err != nil {
		t.Fatal(err)
	}
	code, body := b.rest("POST", "/api/v1/targets/board-01/connect", humanSecret, nil)
	if code != http.StatusConflict || body["code"] != "in_use" || body["device"] != "board-02" {
		t.Fatalf("alice connects board-01: %d %v", code, body)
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

// withWatcherGrant hides board-01 from users without a grant and lets
// watcher watch it through a grant of its own.
func withWatcherGrant(cfg *config.Config, _ *fakedev.Device) {
	a := cfg.Targets[0].Access
	a.Default = "none"
	a.Grants = append(a.Grants, config.Grant{User: "watcher", Level: "view"})
}

// A stream that is busy sending output still ends at once when its user
// is removed or may no longer watch the console: the change must not be
// lost while the stream is sending.
func TestBusyWebSocketFollowsUserChanges(t *testing.T) {
	for name, change := range map[string]func(t *testing.T, b *bench){
		"removed": func(t *testing.T, b *bench) {
			if code, body := b.admin("DELETE", "/api/v1/admin/users/watcher", nil); code != http.StatusNoContent {
				t.Fatalf("delete watcher: %d %v", code, body)
			}
		},
		"loses view": func(t *testing.T, b *bench) {
			if code, raw := b.putGrants("watcher", []map[string]any{}); code != 200 {
				t.Fatalf("take watcher's grant: %d %s", code, raw)
			}
		},
	} {
		t.Run(name, func(t *testing.T) {
			b := newBench(t, withWatcherGrant)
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

// The board's status tells a user which consoles they may watch, so the
// page opens one of those: claude, granted uart1 only, sees its level on
// each console and nothing but the name and state of uart0.
func TestStatusGivesEachConsolesLevel(t *testing.T) {
	b := newBench(t, withRelay(t), withShellOnlyAgent(t))
	code, st := b.rest("GET", "/api/v1/targets/board-01", agentSecret, nil)
	if code != 200 {
		t.Fatalf("status: %d %v", code, st)
	}
	consoles, _ := st["consoles"].([]any)
	if len(consoles) != 2 {
		t.Fatalf("consoles: %v", st["consoles"])
	}
	uart0, uart1 := consoles[0].(map[string]any), consoles[1].(map[string]any)
	if uart0["name"] != "uart0" || uart0["your_level"] != "none" || uart1["name"] != "uart1" || uart1["your_level"] != "operate" {
		t.Fatalf("levels: %v", consoles)
	}
	for _, hidden := range []string{"port", "driver", "baud", "transfer", "last_error"} {
		if _, ok := uart0[hidden]; ok {
			t.Errorf("uart0 shows %s to claude: %v", hidden, uart0)
		}
	}
	if uart0["end"] != float64(0) || uart1["port"] == nil {
		t.Errorf("uart0 %v, uart1 %v", uart0, uart1)
	}
	// alice manages the board and sees both consoles in full.
	_, st = b.rest("GET", "/api/v1/targets/board-01", humanSecret, nil)
	for _, c := range st["consoles"].([]any) {
		if c := c.(map[string]any); c["your_level"] != "manage" || c["port"] == nil {
			t.Errorf("alice sees %v", c)
		}
	}
}

// A device save that carries access must say which access it replaces:
// without access_revision it is refused, and the message says what to send.
func TestDeviceSaveWithAccessNeedsItsRevision(t *testing.T) {
	b := newDisconnectedBench(t)
	_, device := b.admin("GET", "/api/v1/admin/targets/board-01", nil)
	delete(device, "access_revision")
	device["access"] = map[string]any{"default": "operate"}
	code, body := b.admin("PUT", "/api/v1/admin/targets/board-01", device)
	if code != http.StatusConflict || body["code"] != "conflict" ||
		body["error"] != "access_revision is required with access: send back the access_revision that GET returned" {
		t.Fatalf("save with access but no revision: %d %v", code, body)
	}
	if code, body := b.rest("POST", "/api/v1/targets/board-01/control/acquire", viewerSecret, nil); code != http.StatusForbidden {
		t.Fatalf("watcher acquires after the refused save: %d %v", code, body)
	}
}

// putGrants replaces a user's grants as the Users dialog does: it loads
// them first and sends back the revision it loaded.
func (b *bench) putGrants(name string, grants []map[string]any) (int, string) {
	b.t.Helper()
	code, raw := b.do("GET", "/api/v1/admin/users/"+name+"/grants", "", nil)
	var loaded struct {
		Revision string `json:"revision"`
	}
	if err := json.Unmarshal([]byte(raw), &loaded); code != 200 || err != nil || loaded.Revision == "" {
		b.t.Fatalf("grants of %s: %d %s", name, code, raw)
	}
	return b.do("PUT", "/api/v1/admin/users/"+name+"/grants", "", map[string]any{"grants": grants, "revision": loaded.Revision})
}

// A user's Boards table opened before someone changed one of those boards'
// grants must not save the old grants back: the save is refused, and the
// board's grant stays.
func TestUserGrantsSaveDoesNotUndoADeviceSave(t *testing.T) {
	b := newDisconnectedBench(t)
	code, raw := b.do("GET", "/api/v1/admin/users/claude/grants", "", nil)
	var loaded struct {
		Grants   []config.UserGrant `json:"grants"`
		Revision string             `json:"revision"`
	}
	if err := json.Unmarshal([]byte(raw), &loaded); code != 200 || err != nil || loaded.Revision == "" ||
		len(loaded.Grants) != 1 || loaded.Grants[0].Target != "board-01" || loaded.Grants[0].Level != "operate" {
		t.Fatalf("claude's grants: %d %s", code, raw)
	}
	// Meanwhile the device dialog lowers claude to view.
	_, device := b.admin("GET", "/api/v1/admin/targets/board-01", nil)
	device["access"] = map[string]any{"default": "view", "grants": []map[string]any{
		{"user": "alice", "level": "manage"}, {"user": "claude", "level": "view"},
	}}
	if code, body := b.admin("PUT", "/api/v1/admin/targets/board-01", device); code != 200 {
		t.Fatalf("device save: %d %v", code, body)
	}
	// The Users dialog saves what it loaded: operate.
	stale := map[string]any{"grants": []map[string]any{{"target": "board-01", "level": "operate"}}, "revision": loaded.Revision}
	code, body := b.admin("PUT", "/api/v1/admin/users/claude/grants", stale)
	if code != http.StatusConflict || body["code"] != "conflict" ||
		body["error"] != "the boards of this user changed since you opened them; reopen the user" {
		t.Fatalf("save with the old revision: %d %v", code, body)
	}
	delete(stale, "revision")
	if code, body := b.admin("PUT", "/api/v1/admin/users/claude/grants", stale); code != http.StatusConflict || body["code"] != "conflict" {
		t.Fatalf("save without a revision: %d %v", code, body)
	}
	if code, body := b.rest("POST", "/api/v1/targets/board-01/control/acquire", agentSecret, nil); code != http.StatusForbidden {
		t.Fatalf("claude acquires after the refused saves: %d %v", code, body)
	}
	_, raw = b.do("GET", "/api/v1/admin/users/claude/grants", "", nil)
	if !strings.Contains(raw, `"level":"view"`) {
		t.Fatalf("claude's grants after the refused saves: %s", raw)
	}
	// Reopened, the save goes through and answers with the new revision.
	code, raw = b.putGrants("claude", []map[string]any{{"target": "board-01", "level": "operate"}})
	var saved struct {
		Grants   []config.UserGrant `json:"grants"`
		Revision string             `json:"revision"`
	}
	if err := json.Unmarshal([]byte(raw), &saved); code != 200 || err != nil || len(saved.Grants) != 1 ||
		saved.Grants[0].Level != "operate" || saved.Revision == "" {
		t.Fatalf("save after reopening: %d %s", code, raw)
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
		// board-01, which watcher sees, starts on a port of its own.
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
		// watcher sees board-02 but not board-01.
		b := newDisconnectedBench(t, withBoard2("view"), func(cfg *config.Config, _ *fakedev.Device) {
			cfg.Targets[0].Access.Default = "none"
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
// says about access.
func TestSaveOfAMissingDeviceIsNotFound(t *testing.T) {
	b := newDisconnectedBench(t)
	_, device := b.admin("GET", "/api/v1/admin/targets/board-01", nil)
	device["name"] = "board-99"
	for name, change := range map[string]func(map[string]any){
		"with access":    func(d map[string]any) { delete(d, "access_revision") },
		"without access": func(d map[string]any) { delete(d, "access"); delete(d, "access_revision") },
	} {
		d := maps.Clone(device)
		change(d)
		if code, body := b.admin("PUT", "/api/v1/admin/targets/board-99", d); code != http.StatusNotFound || body["code"] != "not_found" {
			t.Errorf("%s: %d %v", name, code, body)
		}
	}
}
