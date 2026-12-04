//go:build !windows

package app

import (
	"bytes"
	"encoding/json"
	"io"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/lyx10101010/embedded-benchhub/internal/auth"
	"github.com/lyx10101010/embedded-benchhub/internal/config"
	"github.com/lyx10101010/embedded-benchhub/internal/fakedev"
)

// withLogin makes the simulated board ask for a login after every boot and
// tells benchhub how to answer.
func withLogin(user, password string, answer config.Login) func(*config.Config, *fakedev.Device) {
	return func(cfg *config.Config, dev *fakedev.Device) {
		dev.Login = &fakedev.Credentials{User: user, Password: password}
		cfg.Targets[0].Consoles[0].Login = &answer
	}
}

// do sends a request as the bench machine (secret "") or with a token and
// returns the status and the raw body.
func (b *bench) do(method, path, secret string, body any) (int, string) {
	b.t.Helper()
	var rd io.Reader
	if body != nil {
		j, _ := json.Marshal(body)
		rd = bytes.NewReader(j)
	}
	req, _ := http.NewRequest(method, b.srv.URL+path, rd)
	if secret != "" {
		req.Header.Set("Authorization", "Bearer "+secret)
	} else {
		req.Header.Set(auth.LocalHeader, "1")
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		b.t.Fatal(err)
	}
	defer resp.Body.Close()
	data, _ := io.ReadAll(resp.Body)
	return resp.StatusCode, string(data)
}

// local sends a request as the bench machine and decodes the JSON reply.
func (b *bench) local(method, path string, body any) (int, map[string]any) {
	code, raw := b.do(method, path, "", body)
	out := map[string]any{}
	_ = json.Unmarshal([]byte(raw), &out)
	return code, out
}

func (b *bench) raw(method, path, secret string) (int, string) {
	return b.do(method, path, secret, nil)
}

var getty = config.Login{
	WakePrompt: "Please press Enter to activate this console", UserPrompt: "login: $", User: "root", PasswordPrompt: "Password: $",
}

// The reason for this feature: after a reboot an agent gets its shell back
// without knowing that this board asks for a login, or what the password is.
func TestAgentGetsAShellAfterRebootWithoutLoggingIn(t *testing.T) {
	b := newBench(t, withLogin("root", "", getty))
	b.dev.Start()
	cs := b.mcp(agentSecret)
	if out, isErr := call(t, cs, "acquire_control", nil); isErr {
		t.Fatal(out)
	}
	if out, isErr := call(t, cs, "console_expect", map[string]any{"pattern": `root@OpenWrt:/# $`, "since": 0, "timeout_ms": 8000}); isErr {
		t.Fatalf("no shell after the first boot: %s", out)
	}
	if out, _ := call(t, cs, "list_targets", nil); !strings.Contains(out, `"auto_login": true`) {
		t.Fatalf("list_targets does not show the automatic login: %s", out)
	}
	boots := b.dev.Boots()
	// The agent only says "reboot" and waits for its prompt.
	code, wrote := b.rest("POST", "/api/v1/targets/board-01/consoles/uart0/write", agentSecret, map[string]any{"data": "reboot\r"})
	if code != http.StatusOK {
		t.Fatalf("reboot: %d %v", code, wrote)
	}
	if out, isErr := call(t, cs, "console_expect", map[string]any{"pattern": `Starting kernel[\s\S]*root@OpenWrt:/# $`, "since": wrote["since"], "timeout_ms": 8000}); isErr {
		t.Fatalf("no shell after the reboot: %s", out)
	}
	if b.dev.Boots() != boots+1 {
		t.Fatal("the board did not reboot")
	}
	if out, isErr := call(t, cs, "console_exec", map[string]any{"cmd": "uname -a"}); isErr || !strings.Contains(out, "Linux OpenWrt") {
		t.Fatalf("exec after the automatic login: %s", out)
	}
	tg, _ := b.app.Registry.Get("board-01")
	evs, _ := tg.Events().Since(0)
	n := 0
	for _, e := range evs {
		if e.Kind == "login" && strings.Contains(e.Detail, "user name root") {
			n++
		}
	}
	if n != 2 {
		t.Fatalf("the timeline shows %d automatic logins, want 2", n)
	}
}

// The saved password never leaves the bench: not in the device's settings
// as the web UI gets them, not in the timeline, and it survives a save that
// does not send it again.
func TestLoginPasswordStaysOnTheBench(t *testing.T) {
	answer := getty
	answer.Password = "hunter2-secret"
	b := newBench(t, withLogin("root", "hunter2-secret", answer))
	b.dev.Start()
	if code, body := b.rest("POST", "/api/v1/targets/board-01/consoles/uart0/expect", viewerSecret,
		map[string]any{"pattern": `root@OpenWrt:/# $`, "since": 0, "timeout_ms": 8000}); code != http.StatusOK {
		t.Fatalf("no shell: %d %v", code, body)
	}
	admin := "/api/v1/admin/targets/board-01"
	// Only the bench machine reads device settings at all.
	if code, _ := b.rest("GET", admin, humanSecret, nil); code != http.StatusForbidden {
		t.Fatalf("a token read the device settings: %d", code)
	}
	code, cfg := b.local("GET", admin, nil)
	if code != http.StatusOK {
		t.Fatalf("settings: %d %v", code, cfg)
	}
	login := cfg["consoles"].([]any)[0].(map[string]any)["login"].(map[string]any)
	if login["password"] != nil || login["password_set"] != true || login["user"] != "root" {
		t.Fatalf("settings as the web UI gets them: %v", login)
	}
	for _, path := range []string{"/api/v1/targets/board-01/events", "/api/v1/targets/board-01/log", "/api/v1/targets"} {
		if _, raw := b.raw("GET", path, viewerSecret); strings.Contains(raw, "hunter2-secret") {
			t.Fatalf("%s shows the password", path)
		}
	}
	// Saving the settings as the web UI does keeps the password.
	if code, got := b.local("PUT", admin, cfg); code != http.StatusOK {
		t.Fatalf("save: %d %v", code, got)
	}
	b.app.mu.Lock()
	saved := b.app.cfg.Targets[0].Consoles[0].Login
	b.app.mu.Unlock()
	if saved == nil || saved.Password != "hunter2-secret" {
		t.Fatalf("after saving, the login is %+v", saved)
	}
}

func TestLoginConfigValidation(t *testing.T) {
	con := func(l config.Login) config.Target {
		return config.Target{Name: "b", Consoles: []config.Console{{Driver: "serial", Port: "/dev/ttyUSB0", Login: &l}}}
	}
	bad := map[string]config.Login{
		"a broken pattern":            {UserPrompt: "login: (", User: "root"},
		"a pattern that always fires": {WakePrompt: ".*"},
		"a prompt without a user":     {UserPrompt: "login: $"},
		"a user without a prompt":     {User: "root", PasswordPrompt: "Password: $"},
		"a password without a prompt": {UserPrompt: "login: $", User: "root", Password: "x"},
	}
	for name, l := range bad {
		tc := con(l)
		if err := config.NormalizeTarget(&tc); err == nil {
			t.Errorf("%s was accepted", name)
		}
	}
	tc := con(config.Login{})
	if err := config.NormalizeTarget(&tc); err != nil || tc.Consoles[0].Login != nil {
		t.Fatalf("an empty login: %v, %+v", err, tc.Consoles[0].Login)
	}
	tc = config.Target{Name: "b", Consoles: []config.Console{{Driver: "ssh", Address: "10.0.0.1", User: "root", Login: &getty}}}
	if err := config.NormalizeTarget(&tc); err == nil {
		t.Error("an SSH console with a console login was accepted")
	}
}

// When failed logins have pushed a name's next turn too far away, a
// login is refused at once with 429 and says when to try again, rather
// than "wrong user name or password". An unknown name is treated the
// same, so the answer tells nothing about which users exist.
func TestTooManyLoginsAre429(t *testing.T) {
	for _, name := range []string{"alice", "nobody"} {
		b := newDisconnectedBench(t, withPassword(t, "alice", "alice-password"))
		// One failure puts the next turn a minute away.
		b.app.Auth.SetLoginBackoff(time.Minute, time.Minute)
		if code, body := b.login(name, "wrong-password"); code != http.StatusUnauthorized {
			t.Fatalf("%s's first failure: %d %v", name, code, body)
		}
		// Even the right password now waits too long: refused at once.
		req, _ := http.NewRequest("POST", b.srv.URL+"/api/v1/login", strings.NewReader(`{"name":"`+name+`","password":"alice-password"}`))
		start := time.Now()
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		var body map[string]any
		_ = json.NewDecoder(resp.Body).Decode(&body)
		resp.Body.Close()
		msg, _ := body["error"].(string)
		if resp.StatusCode != http.StatusTooManyRequests || body["code"] != "too_many_attempts" ||
			resp.Header.Get("Retry-After") != "30" || !strings.Contains(msg, "too many failed logins") || time.Since(start) > 5*time.Second {
			t.Fatalf("%s's next login: %d %v Retry-After %q after %v", name, resp.StatusCode, body, resp.Header.Get("Retry-After"), time.Since(start))
		}
	}
}
