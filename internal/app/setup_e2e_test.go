//go:build !windows

package app

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"io/fs"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"testing"
	"time"

	"golang.org/x/crypto/bcrypt"

	"github.com/lyx10101010/embedded-benchhub/internal/auth"
	"github.com/lyx10101010/embedded-benchhub/internal/config"
)

// setupBench is benchhub started from a configuration file with the given
// owner and agents, as after a first start or an update, with its log
// kept.
type setupBench struct {
	t     *testing.T
	app   *App
	srv   *httptest.Server
	path  string
	log   *syncBuffer
	close func()
}

func newSetupBench(t *testing.T, owner config.Owner, agents []config.Agent) *setupBench {
	t.Helper()
	path := filepath.Join(t.TempDir(), "benchhub.yaml")
	cfg, _, err := config.LoadOrCreate(path)
	if err != nil {
		t.Fatal(err)
	}
	cfg.Owner, cfg.Agents = owner, agents
	cfg.LogDir = filepath.Join(filepath.Dir(path), "logs")
	if err := cfg.Save(); err != nil {
		t.Fatal(err)
	}
	return startSetupBench(t, path, &syncBuffer{})
}

// startSetupBench starts benchhub from the configuration file at path,
// logging to log.
func startSetupBench(t *testing.T, path string, log *syncBuffer) *setupBench {
	t.Helper()
	cfg, err := config.Load(path)
	if err != nil {
		t.Fatal(err)
	}
	a, err := New(cfg, "test", slog.New(slog.NewTextHandler(log, nil)))
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	a.Start(ctx)
	srv := httptest.NewServer(a.Handler())
	var once sync.Once
	stop := func() { once.Do(func() { srv.Close(); cancel(); a.Close() }) }
	t.Cleanup(stop)
	return &setupBench{t: t, app: a, srv: srv, path: path, log: log, close: stop}
}

// send makes a request with no credential at all unless secret is given.
func (b *setupBench) send(method, path, secret string, body any) (int, http.Header, string) {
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
	data, _ := io.ReadAll(resp.Body)
	return resp.StatusCode, resp.Header, string(data)
}

func (b *setupBench) setup(code, password string) (int, map[string]any, string) {
	b.t.Helper()
	status, _, raw := b.send("POST", "/api/v1/setup", "", map[string]any{"code": code, "password": password})
	out := map[string]any{}
	_ = json.Unmarshal([]byte(raw), &out)
	return status, out, raw
}

func (b *setupBench) needed() bool {
	b.t.Helper()
	status, _, raw := b.send("GET", "/api/v1/setup", "", nil)
	if status != http.StatusOK {
		b.t.Fatalf("GET setup: %d %s", status, raw)
	}
	var out struct {
		Needed *bool `json:"needed"`
	}
	if err := json.Unmarshal([]byte(raw), &out); err != nil || out.Needed == nil {
		b.t.Fatalf("GET setup: %s", raw)
	}
	return *out.Needed
}

func (b *setupBench) codeFile() string {
	return filepath.Join(filepath.Dir(b.path), "setup-code.txt")
}

// fileCode is the code in setup-code.txt, or "" when there is no file.
func (b *setupBench) fileCode() string {
	b.t.Helper()
	raw, err := os.ReadFile(b.codeFile())
	if os.IsNotExist(err) {
		return ""
	}
	if err != nil {
		b.t.Fatal(err)
	}
	if runtime.GOOS != "windows" {
		if fi, _ := os.Stat(b.codeFile()); fi.Mode().Perm() != 0o600 {
			b.t.Fatalf("setup-code.txt mode %v, want 0600", fi.Mode().Perm())
		}
	}
	return strings.TrimSpace(string(raw))
}

func lowCostHash(t *testing.T, pw string) string {
	t.Helper()
	h, err := bcrypt.GenerateFromPassword([]byte(pw), bcrypt.MinCost)
	if err != nil {
		t.Fatal(err)
	}
	return string(h)
}

func TestSetupNeededWhenNoUsers(t *testing.T) {
	b := newSetupBench(t, config.Owner{}, nil)
	if !b.needed() {
		t.Fatal("a bench whose owner has no password does not need setup")
	}
	code := b.app.SetupCode()
	if code == "" || b.fileCode() != code {
		t.Fatalf("setup code %q, file %q", code, b.fileCode())
	}
}

// An owner with a token but no password still needs setup: nobody can
// sign in to the page.
func TestSetupNeededWithoutOwnerPassword(t *testing.T) {
	b := newSetupBench(t, config.Owner{Name: "boss", Token: "boss-token-0123456789"}, benchAgents())
	if !b.needed() || b.app.SetupCode() == "" || b.fileCode() == "" {
		t.Fatalf("no setup without an owner's password: code %v file %v", b.app.SetupCode() != "", b.fileCode() != "")
	}
}

func TestSetupNotNeededWithOwnerPassword(t *testing.T) {
	path := filepath.Join(t.TempDir(), "benchhub.yaml")
	// A code left over from an earlier start must not stay around.
	if err := os.WriteFile(filepath.Join(filepath.Dir(path), "setup-code.txt"), []byte("AAAA-BBBB-CCCC\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	cfg, _, err := config.LoadOrCreate(path)
	if err != nil {
		t.Fatal(err)
	}
	cfg.Owner = config.Owner{Name: "boss", PasswordHash: lowCostHash(t, "boss-password"), Token: "boss-token-0123456789"}
	if err := cfg.Save(); err != nil {
		t.Fatal(err)
	}
	b := startSetupBench(t, path, &syncBuffer{})
	if b.needed() || b.app.SetupCode() != "" {
		t.Fatal("setup offered although the owner can sign in")
	}
	if _, err := os.Stat(b.codeFile()); !os.IsNotExist(err) {
		t.Fatalf("setup-code.txt is still there: %v", err)
	}
	if status, body, _ := b.setup("AAAA-BBBB-CCCC", "eve-password"); status != http.StatusConflict || body["code"] != "setup_done" {
		t.Fatalf("setup with no setup needed: %d %v", status, body)
	}
}

func TestSetupWrongCodeRefusedAndThrottled(t *testing.T) {
	b := newSetupBench(t, config.Owner{}, nil)
	code := b.app.SetupCode()
	status, body, _ := b.setup("AAAA-AAAA-AAAA", "boss-password")
	if status != http.StatusUnauthorized || body["code"] != "bad_setup_code" {
		t.Fatalf("wrong code: %d %v", status, body)
	}
	// After a failure the next turn is further away than an attempt may
	// wait: it is refused at once, even with the right code.
	b.app.Auth.SetLoginBackoff(time.Minute, time.Minute)
	b.setup("AAAA-AAAA-AAAA", "boss-password")
	status, hdr, raw := b.send("POST", "/api/v1/setup", "", map[string]any{"code": code, "password": "boss-password"})
	if status != http.StatusTooManyRequests || hdr.Get("Retry-After") == "" || !strings.Contains(raw, "too_many_attempts") {
		t.Fatalf("after wrong codes: %d %q %s", status, hdr.Get("Retry-After"), raw)
	}
	if !b.needed() || b.app.SetupCode() != code {
		t.Fatal("a refused setup changed the setup")
	}
	// A wrong code is a failed login of the address: it slows logins too.
	status, _, raw = b.send("POST", "/api/v1/login", "", map[string]any{"password": "y-password"})
	if status != http.StatusTooManyRequests {
		t.Fatalf("login after wrong setup codes: %d %s", status, raw)
	}
}

// Setup sets the owner's password and signs the page in. The owner's
// token is replaced: whoever holds it (a script, a colleague it was
// handed to) knows no setup code and must not gain the owner's page with
// it. The agents are untouched.
func TestSetupSetsTheOwnersPasswordAndSignsIn(t *testing.T) {
	b := newSetupBench(t, config.Owner{Name: "boss", Token: humanSecret}, benchAgents())
	// A connection the owner's token opened before setup, such as a
	// stream or an SSH session.
	before, ok := b.app.Auth.Lookup(humanSecret)
	if !ok {
		t.Fatal("the owner's token before setup")
	}
	code := b.app.SetupCode()
	// A bad password does not use up the code.
	if status, body, _ := b.setup(code, "short"); status != http.StatusBadRequest {
		t.Fatalf("setup with a short password: %d %v", status, body)
	}
	// Typed in lower case without dashes.
	status, body, raw := b.setup(strings.ToLower(auth.NormalizeSetupCode(code)), "boss-password")
	if status != http.StatusOK {
		t.Fatalf("setup: %d %s", status, raw)
	}
	token, _ := body["token"].(string)
	actor, _ := body["actor"].(map[string]any)
	if !strings.HasPrefix(token, "bhs_") || body["owner"] != true || actor["name"] != "boss" || actor["kind"] != "human" {
		t.Fatalf("setup answer: %s", raw)
	}
	status, _, raw = b.send("GET", "/api/v1/whoami", token, nil)
	if status != http.StatusOK || !strings.Contains(raw, `"owner":true`) || !strings.Contains(raw, `"name":"boss"`) {
		t.Fatalf("whoami with the setup's session: %d %s", status, raw)
	}
	if b.needed() || b.app.SetupCode() != "" {
		t.Fatal("setup still offered after it was done")
	}
	saved, err := config.Load(b.path)
	if err != nil {
		t.Fatal(err)
	}
	if o := saved.Owner; o.Name != "boss" || o.PasswordHash == "" || o.Token == humanSecret || len(o.Token) < config.MinTokenLength || len(saved.Agents) != len(benchAgents()) {
		t.Fatalf("saved owner: password %v, old token kept %v, %d agents", o.PasswordHash != "", o.Token == humanSecret, len(saved.Agents))
	}
	if _, ok := b.app.Auth.Lookup(humanSecret); ok {
		t.Fatal("the owner's old token still works")
	}
	if p, ok := b.app.Auth.Current(before); ok {
		t.Fatalf("a connection opened with the owner's old token goes on as %+v", p)
	}
	if _, ok := b.app.Auth.Lookup(agentSecret); !ok {
		t.Fatal("an agent's token stopped working")
	}
	status, _, raw = b.send("POST", "/api/v1/login", "", map[string]any{"password": "boss-password"})
	if status != http.StatusOK {
		t.Fatalf("login with the new password: %d %s", status, raw)
	}
	if !strings.Contains(b.log.String(), "the owner's password was set with the setup code") {
		t.Fatalf("no log entry for the setup:\n%s", b.log.String())
	}
}

// A file converted from before the owner, whose administrator had a
// token and no password, keeps that token through setup: scripts use it.
func TestSetupKeepsAConvertedAdministratorsToken(t *testing.T) {
	b := newSetupBench(t, config.Owner{Token: humanSecret, KeepTokenAtSetup: true}, nil)
	if status, _, raw := b.setup(b.app.SetupCode(), "boss-password"); status != http.StatusOK {
		t.Fatalf("setup: %d %s", status, raw)
	}
	saved, err := config.Load(b.path)
	if err != nil {
		t.Fatal(err)
	}
	if o := saved.Owner; o.Token != humanSecret || o.KeepTokenAtSetup || o.PasswordHash == "" {
		t.Fatalf("saved owner: token kept %v, flag %v, password %v", o.Token == humanSecret, o.KeepTokenAtSetup, o.PasswordHash != "")
	}
	if _, ok := b.app.Auth.Lookup(humanSecret); !ok {
		t.Fatal("the converted administrator's token stopped working")
	}
}

func TestSetupAfterDone409(t *testing.T) {
	b := newSetupBench(t, config.Owner{}, nil)
	code := b.app.SetupCode()
	if status, _, raw := b.setup(code, "boss-password"); status != http.StatusOK {
		t.Fatalf("setup: %d %s", status, raw)
	}
	saved, _ := config.Load(b.path)
	hash := saved.Owner.PasswordHash
	for _, c := range []string{code, "AAAA-AAAA-AAAA"} {
		status, body, _ := b.setup(c, "eve-password")
		if status != http.StatusConflict || body["code"] != "setup_done" {
			t.Fatalf("second setup: %d %v", status, body)
		}
	}
	if saved, _ := config.Load(b.path); saved.Owner.PasswordHash != hash {
		t.Fatal("a second setup changed the password")
	}
}

func TestSetupConcurrentOneWins(t *testing.T) {
	b := newSetupBench(t, config.Owner{}, nil)
	// Attempts from one address are spaced out as if each failed; this
	// is about who wins, not about the delay.
	b.app.Auth.SetLoginBackoff(0, 0)
	code := b.app.SetupCode()
	names := []string{"ann", "ben", "cat", "dan", "eva", "fay", "gus", "hal"}
	statuses := make([]int, len(names))
	var wg sync.WaitGroup
	for i, n := range names {
		wg.Add(1)
		go func() {
			defer wg.Done()
			statuses[i], _, _ = b.setup(code, n+"-password")
		}()
	}
	wg.Wait()
	won := -1
	for i, s := range statuses {
		switch s {
		case http.StatusOK:
			if won >= 0 {
				t.Fatalf("%s and %s both set the password", names[won], names[i])
			}
			won = i
		case http.StatusConflict:
		default:
			t.Errorf("%s: status %d", names[i], s)
		}
	}
	if won < 0 {
		t.Fatal("no setup won")
	}
	saved, _ := config.Load(b.path)
	if bcrypt.CompareHashAndPassword([]byte(saved.Owner.PasswordHash), []byte(names[won]+"-password")) != nil {
		t.Fatal("the saved password is not the winner's")
	}
}

// The setup code is printed once at start, and nowhere else: the run log
// names the file instead (it may be readable by other accounts, and it is
// copied to the console), and no answer or error holds it.
func TestSetupCodeNotInResponsesOrLogs(t *testing.T) {
	b := newSetupBench(t, config.Owner{}, benchAgents())
	code := b.app.SetupCode()
	plain := auth.NormalizeSetupCode(code)
	var out bytes.Buffer
	b.app.AnnounceSetup(&out)
	line := "Setup: open http://"
	if !strings.HasPrefix(out.String(), line) || !strings.Contains(out.String(), " and enter the setup code "+code+" to set the owner's password\n") || strings.Count(out.String(), "\n") != 1 {
		t.Fatalf("printed: %q", out.String())
	}
	if strings.Count(b.log.String(), "Setup: open http://") != 1 || !strings.Contains(b.log.String(), "enter the setup code from setup-code.txt next to the configuration") {
		t.Fatalf("the run log does not have the setup line once:\n%s", b.log.String())
	}

	var answers []string
	keep := func(_ int, _ http.Header, raw string) { answers = append(answers, raw) }
	keep(b.send("GET", "/api/v1/setup", "", nil))
	_, _, raw := b.setup("AAAA-AAAA-AAAA", "boss-password")
	answers = append(answers, raw)
	_, _, raw = b.setup(code, "short")
	answers = append(answers, raw)
	_, done, raw := b.setup(code, "boss-password")
	answers = append(answers, raw)
	session, _ := done["token"].(string)
	_, _, raw = b.setup(code, "eve-password")
	answers = append(answers, raw)
	keep(b.send("GET", "/api/v1/admin/settings", session, nil))
	keep(b.send("GET", "/api/v1/admin/owner", session, nil))
	keep(b.send("GET", "/api/v1/admin/agents", session, nil))
	for _, a := range answers {
		if strings.Contains(a, code) || strings.Contains(a, plain) {
			t.Fatalf("an answer holds the setup code: %s", a)
		}
	}
	if n := strings.Count(b.log.String(), code) + strings.Count(b.log.String(), plain); n != 0 {
		t.Fatalf("the log holds the setup code %d times:\n%s", n, b.log.String())
	}
	_ = filepath.WalkDir(filepath.Dir(b.path), func(p string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return nil
		}
		raw, _ := os.ReadFile(p)
		if bytes.Contains(raw, []byte(code)) || bytes.Contains(raw, []byte(plain)) {
			t.Errorf("%s holds the setup code", p)
		}
		return nil
	})
}

// setup-code.txt goes when setup is done. When the owner's password is
// taken out of the file, there is a new code, in a new file and a new
// printed line.
func TestSetupCodeFileRemovedAfterSetup(t *testing.T) {
	b := newSetupBench(t, config.Owner{}, nil)
	var out bytes.Buffer
	b.app.AnnounceSetup(&out)
	code := b.app.SetupCode()
	if b.fileCode() != code {
		t.Fatalf("setup-code.txt holds %q, want the code", b.fileCode())
	}
	status, body, raw := b.setup(code, "boss-password")
	if status != http.StatusOK {
		t.Fatalf("setup: %d %s", status, raw)
	}
	if _, err := os.Stat(b.codeFile()); !os.IsNotExist(err) {
		t.Fatalf("setup-code.txt is still there: %v", err)
	}
	// The page cannot take the owner's password away: nobody could sign
	// in.
	token := body["token"].(string)
	if status, _, raw := b.send("PATCH", "/api/v1/admin/owner", token, map[string]any{"password": ""}); status != http.StatusBadRequest {
		t.Fatalf("removing the password: %d %s", status, raw)
	}
	if b.needed() {
		t.Fatal("setup offered again after a refused change")
	}
	// Without the password in the file, the next start offers setup with
	// a new code.
	b.close()
	cfg, err := config.Load(b.path)
	if err != nil {
		t.Fatal(err)
	}
	cfg.Owner.PasswordHash = ""
	if err := cfg.Save(); err != nil {
		t.Fatal(err)
	}
	c := startSetupBench(t, b.path, &syncBuffer{})
	var out2 bytes.Buffer
	c.app.AnnounceSetup(&out2)
	again := c.app.SetupCode()
	if !c.needed() || again == "" || again == code || c.fileCode() != again {
		t.Fatalf("setup again: needed %v, new code %v, file %v", c.needed(), again != "" && again != code, c.fileCode() == again)
	}
	if !strings.Contains(out2.String(), "enter the setup code "+again+" to set the owner's password") {
		t.Fatalf("the new code is not printed:\n%s", out2.String())
	}
	if status, _, raw := c.setup(code, "boss-password"); status != http.StatusUnauthorized {
		t.Fatalf("the old code: %d %s", status, raw)
	}
}

// The CLI on the bench machine stays signed in across a restart or an
// update: sessions are saved next to the configuration, as hashes only.
func TestSessionsSurviveRestart(t *testing.T) {
	b := newSetupBench(t, config.Owner{}, nil)
	_, body, _ := b.setup(b.app.SetupCode(), "boss-password")
	token, _ := body["token"].(string)
	if token == "" {
		t.Fatalf("setup: %v", body)
	}
	b.close()
	file := filepath.Join(filepath.Dir(b.path), "sessions.json")
	raw, err := os.ReadFile(file)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(raw), token) || strings.Contains(string(raw), strings.TrimPrefix(token, "bhs_")) {
		t.Fatalf("sessions.json holds the secret: %s", raw)
	}
	if runtime.GOOS != "windows" {
		if fi, _ := os.Stat(file); fi.Mode().Perm() != 0o600 {
			t.Fatalf("sessions.json mode %v", fi.Mode().Perm())
		}
	}
	c := startSetupBench(t, b.path, &syncBuffer{})
	if status, _, raw := c.send("GET", "/api/v1/whoami", token, nil); status != http.StatusOK || !strings.Contains(raw, `"owner":true`) {
		t.Fatalf("whoami after a restart: %d %s", status, raw)
	}
}

func TestSessionsDroppedOnPasswordChange(t *testing.T) {
	b := newSetupBench(t, config.Owner{}, nil)
	_, body, _ := b.setup(b.app.SetupCode(), "boss-password")
	token, _ := body["token"].(string)
	status, _, raw := b.send("POST", "/api/v1/login", "", map[string]any{"password": "boss-password"})
	other := map[string]any{}
	_ = json.Unmarshal([]byte(raw), &other)
	second, _ := other["token"].(string)
	if status != http.StatusOK || second == "" {
		t.Fatalf("login: %d %s", status, raw)
	}
	status, _, raw = b.send("PATCH", "/api/v1/admin/owner", second, map[string]any{"password": "boss-new-password"})
	changed := map[string]any{}
	_ = json.Unmarshal([]byte(raw), &changed)
	if status != http.StatusOK {
		t.Fatalf("new password: %d %s", status, raw)
	}
	// The page that changed it goes on with a new session.
	if s, _ := changed["session"].(string); s == "" {
		t.Fatalf("no new session in %s", raw)
	} else if status, _, _ := b.send("GET", "/api/v1/whoami", s, nil); status != http.StatusOK {
		t.Fatalf("the new session: %d", status)
	}
	for _, s := range []string{token, second} {
		if status, _, _ := b.send("GET", "/api/v1/whoami", s, nil); status != http.StatusUnauthorized {
			t.Fatalf("a session survived the password change: %d", status)
		}
	}
	b.close()
	c := startSetupBench(t, b.path, &syncBuffer{})
	for _, s := range []string{token, second} {
		if status, _, _ := c.send("GET", "/api/v1/whoami", s, nil); status != http.StatusUnauthorized {
			t.Fatalf("a session came back after a restart: %d", status)
		}
	}
}

func TestCorruptSessionsFileIsNotFatal(t *testing.T) {
	b := newSetupBench(t, config.Owner{}, nil)
	b.close()
	file := filepath.Join(filepath.Dir(b.path), "sessions.json")
	if err := os.WriteFile(file, []byte("\x00garbage{"), 0o600); err != nil {
		t.Fatal(err)
	}
	log := &syncBuffer{}
	c := startSetupBench(t, b.path, log)
	if !strings.Contains(log.String(), "sessions") {
		t.Fatalf("the corrupt sessions file was not logged:\n%s", log.String())
	}
	status, body, raw := c.setup(c.app.SetupCode(), "boss-password")
	if status != http.StatusOK {
		t.Fatalf("setup after a corrupt sessions file: %d %s", status, raw)
	}
	c.close()
	d := startSetupBench(t, b.path, &syncBuffer{})
	if status, _, _ := d.send("GET", "/api/v1/whoami", body["token"].(string), nil); status != http.StatusOK {
		t.Fatalf("the sessions file was not written again: %d", status)
	}
}
