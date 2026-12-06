package main

import (
	"bytes"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"

	"golang.org/x/crypto/bcrypt"

	"github.com/lyx10101010/embedded-benchhub/internal/config"
)

const (
	oldToken  = "bh_0123456789abcdef0123456789abcdef"
	agentTok  = "bh_fedcba9876543210fedcba9876543210"
	claudeID  = "c1a0dec1a0dec1a0dec1a0dec1a0dec1"
	goodPass  = "correct horse"
	ownerPass = "old password"
)

// userConfig writes a configuration with an owner, one agent and a
// device, and returns its path. Nothing listens on its address.
func userConfig(t *testing.T, listen string) string {
	t.Helper()
	if listen == "" {
		listen = "127.0.0.1:0"
	}
	cfg := &config.Config{
		Path:   filepath.Join(t.TempDir(), "benchhub.yaml"),
		Listen: listen,
		Owner:  config.Owner{Name: "root", PasswordHash: hashOf(t, ownerPass), Token: oldToken},
		Agents: []config.Agent{{ID: claudeID, Name: "claude", Token: agentTok}},
		Targets: []config.Target{{
			Name:     "board-01",
			Consoles: []config.Console{{Name: "uart0", Driver: "serial", Port: "/dev/null-test", Baud: 115200, Newline: `\r`}},
		}},
	}
	if err := cfg.Save(); err != nil {
		t.Fatal(err)
	}
	return cfg.Path
}

func hashOf(t *testing.T, pw string) string {
	t.Helper()
	h, err := bcrypt.GenerateFromPassword([]byte(pw), bcrypt.MinCost)
	if err != nil {
		t.Fatal(err)
	}
	return string(h)
}

// people runs benchhub password, token or agent (args[0]) with stdin and
// returns the exit code and output.
func people(stdin string, args ...string) (code int, stdout, stderr string) {
	var out, errOut bytes.Buffer
	run := map[string]func([]string, *strings.Reader, *bytes.Buffer, *bytes.Buffer) int{
		"password": func(a []string, in *strings.Reader, o, e *bytes.Buffer) int { return runPassword(a, in, o, e) },
		"token":    func(a []string, in *strings.Reader, o, e *bytes.Buffer) int { return runToken(a, in, o, e) },
		"agent":    func(a []string, in *strings.Reader, o, e *bytes.Buffer) int { return runAgent(a, in, o, e) },
	}[args[0]]
	code = run(args[1:], strings.NewReader(stdin), &out, &errOut)
	return code, out.String(), errOut.String()
}

// tokenIn returns the token on the "token: " line of out.
func tokenIn(t *testing.T, out string) string {
	t.Helper()
	for _, line := range strings.Split(out, "\n") {
		if tok, ok := strings.CutPrefix(line, "token: "); ok {
			return strings.TrimSpace(tok)
		}
	}
	t.Fatalf("no token line in %q", out)
	return ""
}

func load(t *testing.T, path string) *config.Config {
	t.Helper()
	cfg, err := config.Load(path)
	if err != nil {
		t.Fatal(err)
	}
	return cfg
}

// refused runs args and checks that it exits 1 with a message that has
// want, and that the configuration file is byte for byte what it was.
func refused(t *testing.T, path, stdin, want string, args ...string) {
	t.Helper()
	before, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	code, out, errOut := people(stdin, args...)
	if code != exitError {
		t.Fatalf("%v: exit %d, want 1 (stdout %q, stderr %q)", args, code, out, errOut)
	}
	if !strings.Contains(errOut, want) {
		t.Fatalf("%v: stderr %q does not have %q", args, errOut, want)
	}
	if strings.Contains(out, "token: ") {
		t.Fatalf("%v: printed a token despite failing: %q", args, out)
	}
	after, _ := os.ReadFile(path)
	if !bytes.Equal(before, after) {
		t.Fatalf("%v: the configuration changed", args)
	}
}

func TestPasswordChangesTheOwnersHash(t *testing.T) {
	path := userConfig(t, "")
	code, out, errOut := people(goodPass+"\n", "password", "-config", path)
	if code != exitOK || out != "the owner's password is set\n" {
		t.Fatalf("exit %d, %q, %q", code, out, errOut)
	}
	o := load(t, path).Owner
	if bcrypt.CompareHashAndPassword([]byte(o.PasswordHash), []byte(goodPass)) != nil || o.Token != oldToken {
		t.Fatalf("owner = %+v", o)
	}
	if strings.Contains(out+errOut, goodPass) {
		t.Fatal("the password was printed")
	}
}

func TestPasswordSetsTheFirstOneInANewFile(t *testing.T) {
	path := filepath.Join(t.TempDir(), "new", "benchhub.yaml")
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if code, _, errOut := people(goodPass+"\n", "password", "-config", path); code != exitOK {
		t.Fatalf("exit %d, %q", code, errOut)
	}
	if !load(t, path).HasOwnerPassword() {
		t.Fatal("no password in the new file")
	}
}

func TestPasswordRefusals(t *testing.T) {
	path := userConfig(t, "")
	refused(t, path, "short\n", "at least", "password", "-config", path)
	refused(t, path, "", "password", "password", "-config", path) // nothing on stdin
}

func TestTokenRotatesTheOwnersToken(t *testing.T) {
	path := userConfig(t, "")
	code, out, errOut := people("", "token", "-config", path)
	if code != exitOK {
		t.Fatalf("exit %d, %q", code, errOut)
	}
	tok := tokenIn(t, out)
	if o := load(t, path).Owner; o.Token != tok || tok == oldToken || len(tok) < config.MinTokenLength {
		t.Fatalf("owner token %q, printed %q", o.Token, tok)
	}
}

func TestAgentCommands(t *testing.T) {
	path := userConfig(t, "")
	code, out, errOut := people("", "agent", "add", "codex", "-config", path)
	if code != exitOK || !strings.HasPrefix(out, "agent codex added (ID ") {
		t.Fatalf("add: exit %d, %q, %q", code, out, errOut)
	}
	tok := tokenIn(t, out)
	ag, ok := load(t, path).AgentNamed("codex")
	if !ok || ag.Token != tok || config.CheckAgentID(ag.ID) != nil || !strings.Contains(out, ag.ID) {
		t.Fatalf("saved %+v, printed %q", ag, out)
	}
	id := ag.ID

	// The list shows names and IDs, never a token.
	code, out, _ = people("", "agent", "list", "-config", path)
	if code != exitOK || !strings.Contains(out, "codex") || !strings.Contains(out, id) || !strings.Contains(out, claudeID) || strings.Contains(out, "bh_") || strings.Contains(out, tok) {
		t.Fatalf("list: exit %d, %q", code, out)
	}

	// A rename keeps the ID and the token; the agent is found by ID too.
	if code, out, errOut := people("", "agent", "rename", id, "codex2", "-config", path); code != exitOK || out != "agent codex renamed to codex2\n" {
		t.Fatalf("rename: exit %d, %q, %q", code, out, errOut)
	}
	if ag, ok := load(t, path).Agent(id); !ok || ag.Name != "codex2" || ag.Token != tok {
		t.Fatalf("renamed: %+v", ag)
	}

	code, out, errOut = people("", "agent", "token", "codex2", "-config", path)
	if code != exitOK {
		t.Fatalf("token: exit %d, %q", code, errOut)
	}
	newTok := tokenIn(t, out)
	if ag, _ := load(t, path).Agent(id); ag.Token != newTok || newTok == tok {
		t.Fatalf("token not replaced: %+v", ag)
	}

	if code, out, errOut := people("", "agent", "rm", "codex2", "-config", path); code != exitOK || out != "agent codex2 removed\n" {
		t.Fatalf("rm: exit %d, %q, %q", code, out, errOut)
	}
	c := load(t, path)
	if _, ok := c.Agent(id); ok || len(c.Agents) != 1 || c.Owner.Token != oldToken {
		t.Fatalf("after rm: %+v %+v", c.Owner, c.Agents)
	}
}

func TestAgentRefusals(t *testing.T) {
	path := userConfig(t, "")
	refused(t, path, "", "already called", "agent", "add", "claude", "-config", path)
	refused(t, path, "", "reserved", "agent", "add", "local", "-config", path)
	refused(t, path, "", "agent name", "agent", "add", "Bad Name", "-config", path)
	refused(t, path, "", "no agent is called", "agent", "token", "nobody", "-config", path)
	refused(t, path, "", "no agent is called", "agent", "rm", "nobody", "-config", path)
	refused(t, path, "", "no agent is called", "agent", "rename", "nobody", "x", "-config", path)
	refused(t, path, "", "agent name", "agent", "rename", "claude", "Bad Name", "-config", path)
}

func TestPeopleErrorsDoNotPrintTokens(t *testing.T) {
	path := userConfig(t, "")
	_, out, errOut := people("", "agent", "add", "claude", "-config", path)
	if strings.Contains(out+errOut, "bh_") {
		t.Fatalf("an error printed a token: %q %q", out, errOut)
	}
	missing := filepath.Join(t.TempDir(), "nope.yaml")
	if code, _, errOut := people("", "agent", "list", "-config", missing); code != exitError || errOut == "" {
		t.Fatalf("list of a missing file: exit %d, %q", code, errOut)
	}
}

func TestPeopleUsage(t *testing.T) {
	path := userConfig(t, "")
	for _, args := range [][]string{
		{"agent"},
		{"agent", "bogus"},
		{"agent", "add", "-config", path},
		{"agent", "token", "-config", path},
		{"agent", "rm", "-config", path},
		{"agent", "rm", "a", "b", "-config", path},
		{"agent", "rename", "-config", path},
		{"agent", "rename", "claude", "-config", path},
		{"agent", "rename", "claude", "codex", "extra", "-config", path},
		{"agent", "list", "extra", "-config", path},
		{"agent", "add", "x", "-nope", "-config", path},
		{"password", "extra", "-config", path},
		{"token", "extra", "-config", path},
	} {
		if code, _, errOut := people("", args...); code != exitUsage || errOut == "" {
			t.Errorf("%v: exit %d, stderr %q; want %d and a message", args, code, errOut, exitUsage)
		}
	}
}

// healthServer answers /healthz as benchhub does, and returns a listen
// address that points at it.
func healthServer(t *testing.T) string {
	t.Helper()
	mux := http.NewServeMux()
	mux.HandleFunc("GET /healthz", func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte("ok\n"))
	})
	srv := httptest.NewServer(mux)
	t.Cleanup(srv.Close)
	_, port, err := net.SplitHostPort(strings.TrimPrefix(srv.URL, "http://"))
	if err != nil {
		t.Fatal(err)
	}
	// Another interface than loopback in the file: the probe still asks
	// loopback, where benchhub listens too.
	return "0.0.0.0:" + port
}

func TestPeopleRefuseWhileTheServerRuns(t *testing.T) {
	path := userConfig(t, healthServer(t))
	const msg = "benchhub is running with this configuration; stop it first (systemctl --user stop benchhub) or make the change in Settings"
	refused(t, path, goodPass+"\n", msg, "password", "-config", path)
	refused(t, path, "", msg, "token", "-config", path)
	refused(t, path, "", msg, "agent", "add", "codex", "-config", path)
	refused(t, path, "", msg, "agent", "token", "claude", "-config", path)
	refused(t, path, "", msg, "agent", "rm", "claude", "-config", path)
	refused(t, path, "", msg, "agent", "rename", "claude", "codex", "-config", path)
	// Reading is safe.
	if code, out, errOut := people("", "agent", "list", "-config", path); code != exitOK || !strings.Contains(out, "claude") {
		t.Fatalf("list while running: exit %d, %q, %q", code, out, errOut)
	}
}

func TestServerRunning(t *testing.T) {
	cfg := &config.Config{Listen: healthServer(t)}
	if !serverRunning(cfg) {
		t.Error("a server answers /healthz and was not found")
	}
	// A listener that is not benchhub is not taken for it.
	other := httptest.NewServer(http.NotFoundHandler())
	t.Cleanup(other.Close)
	_, port, _ := net.SplitHostPort(strings.TrimPrefix(other.URL, "http://"))
	if serverRunning(&config.Config{Listen: "127.0.0.1:" + port}) {
		t.Error("a server without /healthz counted as benchhub")
	}
	// A port nothing listens on.
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	free := l.Addr().(*net.TCPAddr).Port
	_ = l.Close()
	for _, listen := range []string{"127.0.0.1:" + strconv.Itoa(free), "127.0.0.1:0", "", "garbage"} {
		if serverRunning(&config.Config{Listen: listen}) {
			t.Errorf("Listen %q: reported running", listen)
		}
	}
}

// oldFile is a file from before the owner and agents: an administrator
// and an agent. Nothing listens on its address.
const oldFile = `listen: 127.0.0.1:0
users:
  - {name: alice, kind: human, admin: true, token: alice-token-0123456789}
  - {name: claude, kind: agent, token: claude-token-0123456789}
`

func writeOld(t *testing.T) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "benchhub.yaml")
	if err := os.WriteFile(path, []byte(oldFile), 0o600); err != nil {
		t.Fatal(err)
	}
	return path
}

// A command that converts an old file prints what the conversion did,
// since the server will find nothing left to convert and log.
func TestCommandsPrintTheConversion(t *testing.T) {
	path := writeOld(t)
	code, _, errOut := people(goodPass+"\n", "password", "-config", path)
	if code != exitOK || !strings.Contains(errOut, "is converted to the new form") || !strings.Contains(errOut, `agent "claude" is now an agent of this hub`) {
		t.Fatalf("password on an old file: exit %d, stderr %q", code, errOut)
	}
	if code, _, errOut := people("", "token", "-config", path); code != exitOK || strings.Contains(errOut, "converted") {
		t.Fatalf("a second command: exit %d, stderr %q", code, errOut)
	}
}

// agent list on an old file converts it, so the IDs it shows are those
// the file keeps.
func TestAgentListConvertsAnOldFile(t *testing.T) {
	path := writeOld(t)
	code, out, errOut := people("", "agent", "list", "-config", path)
	if code != exitOK || !strings.Contains(errOut, "is converted to the new form") {
		t.Fatalf("agent list: exit %d, stderr %q", code, errOut)
	}
	_, again, _ := people("", "agent", "list", "-config", path)
	if again != out || !strings.Contains(out, "claude") {
		t.Fatalf("agent list twice:\n%s\n%s", out, again)
	}
}
