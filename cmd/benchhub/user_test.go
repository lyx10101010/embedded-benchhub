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
	oldToken = "bh_0123456789abcdef0123456789abcdef"
	goodPass = "correct horse"
)

// userConfig writes a configuration with one administrator, one agent and
// a device that grants the agent access, and returns its path. Nothing
// listens on its address.
func userConfig(t *testing.T, listen string) string {
	t.Helper()
	if listen == "" {
		listen = "127.0.0.1:0"
	}
	cfg := &config.Config{
		Path:   filepath.Join(t.TempDir(), "benchhub.yaml"),
		Listen: listen,
		Users: []config.User{
			{Name: "root", Kind: config.KindHuman, Admin: true, PasswordHash: hashOf(t, "old password"), Token: oldToken},
			{Name: "claude", Kind: config.KindAgent, Token: "bh_fedcba9876543210fedcba9876543210"},
		},
		Targets: []config.Target{{
			Name:     "board-01",
			Consoles: []config.Console{{Name: "uart0", Driver: "serial", Port: "/dev/null-test", Baud: 115200, Newline: `\r`}},
			Access:   &config.Access{Grants: []config.Grant{{User: "claude", Level: "operate"}}},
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

// user runs benchhub user with stdin and returns the exit code and output.
func user(stdin string, args ...string) (code int, stdout, stderr string) {
	var out, errOut bytes.Buffer
	code = runUser(args, strings.NewReader(stdin), &out, &errOut)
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

func TestUserAddWritesAValidUser(t *testing.T) {
	path := userConfig(t, "")
	code, out, errOut := user(goodPass+"\n", "add", "alice", "-config", path, "-ble")
	if code != exitOK {
		t.Fatalf("exit %d: %s", code, errOut)
	}
	tok := tokenIn(t, out)
	cfg := load(t, path)
	u, ok := cfg.User("alice")
	if !ok {
		t.Fatal("alice was not added")
	}
	if u.Kind != config.KindHuman || u.Admin || !u.BLE || u.Token != tok || !strings.HasPrefix(tok, "bh_") {
		t.Fatalf("user = %+v, printed token %q", u, tok)
	}
	if bcrypt.CompareHashAndPassword([]byte(u.PasswordHash), []byte(goodPass)) != nil {
		t.Fatal("the stored hash does not match the piped password")
	}
	if strings.Contains(out, goodPass) || strings.Contains(errOut, goodPass) {
		t.Fatal("the password was printed")
	}
	if len(cfg.Users) != 3 {
		t.Fatalf("the other users changed: %d users", len(cfg.Users))
	}
}

func TestUserAddAcceptsFlagsBeforeTheName(t *testing.T) {
	path := userConfig(t, "")
	if code, _, errOut := user(goodPass+"\n", "add", "-admin", "-config", path, "bob"); code != exitOK {
		t.Fatalf("exit %d: %s", code, errOut)
	}
	if u, ok := load(t, path).User("bob"); !ok || !u.Admin {
		t.Fatalf("bob = %+v, %v", u, ok)
	}
}

func TestUserAddWithoutPassword(t *testing.T) {
	path := userConfig(t, "")
	code, out, errOut := user("", "add", "carol", "-config", path, "-no-password")
	if code != exitOK {
		t.Fatalf("exit %d: %s", code, errOut)
	}
	u, _ := load(t, path).User("carol")
	if u == nil || u.PasswordHash != "" || u.Token != tokenIn(t, out) {
		t.Fatalf("carol = %+v", u)
	}
}

func TestUserAddAgentNeedsNoPassword(t *testing.T) {
	path := userConfig(t, "")
	code, out, errOut := user("", "add", "bot", "-config", path, "-kind", "agent", "-ble")
	if code != exitOK {
		t.Fatalf("exit %d: %s", code, errOut)
	}
	u, _ := load(t, path).User("bot")
	if u == nil || u.Kind != config.KindAgent || u.PasswordHash != "" || !u.BLE || u.Token != tokenIn(t, out) {
		t.Fatalf("bot = %+v", u)
	}
}

func TestUserAddCreatesAMissingConfig(t *testing.T) {
	path := filepath.Join(t.TempDir(), "sub", "benchhub.yaml")
	code, out, errOut := user(goodPass+"\n", "add", "root", "-config", path, "-admin")
	if code != exitOK {
		t.Fatalf("exit %d: %s", code, errOut)
	}
	u, ok := load(t, path).User("root")
	if !ok || !u.Admin || u.Token != tokenIn(t, out) {
		t.Fatalf("root = %+v, %v", u, ok)
	}
}

// refused runs args and checks that it exits 1 with a message that has
// want, and that the configuration file is byte for byte what it was.
func refused(t *testing.T, path, stdin, want string, args ...string) {
	t.Helper()
	before, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	code, out, errOut := user(stdin, args...)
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

func TestUserAddRefusals(t *testing.T) {
	path := userConfig(t, "")
	refused(t, path, "", "cannot be an administrator", "add", "bot", "-config", path, "-kind", "agent", "-admin")
	refused(t, path, goodPass+"\n", "already exists", "add", "root", "-config", path)
	refused(t, path, goodPass+"\n", "reserved", "add", "local", "-config", path)
	refused(t, path, goodPass+"\n", "user name", "add", "Bad Name", "-config", path)
	refused(t, path, goodPass+"\n", "kind", "add", "x", "-config", path, "-kind", "robot")
	refused(t, path, "short\n", "at least", "add", "dave", "-config", path)
	refused(t, path, "", "password", "add", "dave", "-config", path) // nothing on stdin
}

func TestUserPasswdChangesTheHash(t *testing.T) {
	path := userConfig(t, "")
	before, _ := load(t, path).User("root")
	oldHash, oldTok := before.PasswordHash, before.Token
	code, out, errOut := user("brand new pass\n", "passwd", "root", "-config", path)
	if code != exitOK {
		t.Fatalf("exit %d: %s", code, errOut)
	}
	if strings.Contains(out, "bh_") {
		t.Fatalf("passwd printed a token: %q", out)
	}
	after, _ := load(t, path).User("root")
	if after.PasswordHash == oldHash || bcrypt.CompareHashAndPassword([]byte(after.PasswordHash), []byte("brand new pass")) != nil {
		t.Fatal("the hash did not change to the new password")
	}
	if after.Token != oldTok {
		t.Fatal("passwd changed the token")
	}
}

func TestUserPasswdRefusals(t *testing.T) {
	path := userConfig(t, "")
	refused(t, path, "brand new pass\n", "unknown user", "passwd", "nobody", "-config", path)
	refused(t, path, "brand new pass\n", "agent", "passwd", "claude", "-config", path)
	refused(t, path, "short\n", "at least", "passwd", "root", "-config", path)
}

func TestUserTokenRotates(t *testing.T) {
	path := userConfig(t, "")
	code, out, errOut := user("", "token", "root", "-config", path)
	if code != exitOK {
		t.Fatalf("exit %d: %s", code, errOut)
	}
	tok := tokenIn(t, out)
	u, _ := load(t, path).User("root")
	if u.Token != tok || tok == oldToken {
		t.Fatalf("token on file %q, printed %q, old %q", u.Token, tok, oldToken)
	}
	if b, _ := os.ReadFile(path); strings.Contains(string(b), oldToken) {
		t.Fatal("the old token is still in the file")
	}
	refused(t, path, "", "unknown user", "token", "nobody", "-config", path)
}

func TestUserRmRemovesTheUserAndTheirGrants(t *testing.T) {
	path := userConfig(t, "")
	code, _, errOut := user("", "rm", "claude", "-config", path)
	if code != exitOK {
		t.Fatalf("exit %d: %s", code, errOut)
	}
	cfg := load(t, path)
	if _, ok := cfg.User("claude"); ok {
		t.Fatal("claude is still a user")
	}
	if g := cfg.GrantsOf("claude"); len(g) != 0 {
		t.Fatalf("grants left: %+v", g)
	}
	if _, ok := cfg.User("root"); !ok {
		t.Fatal("rm removed another user")
	}
	refused(t, path, "", "unknown user", "rm", "claude", "-config", path)
}

func TestUserRenameMovesGrantsAndKeepsSecrets(t *testing.T) {
	path := userConfig(t, "")
	before, _ := load(t, path).User("claude")
	code, out, errOut := user("", "rename", "claude", "codex", "-config", path)
	if code != exitOK || !strings.Contains(out, "claude renamed to codex") || !strings.Contains(errOut, "Other hubs") {
		t.Fatalf("exit %d: %q %q", code, out, errOut)
	}
	if strings.Contains(out+errOut, "bh_") {
		t.Fatalf("rename printed a token: %q %q", out, errOut)
	}
	cfg := load(t, path)
	if _, ok := cfg.User("claude"); ok {
		t.Fatal("claude is still a user")
	}
	if u, ok := cfg.User("codex"); !ok || u.Token != before.Token || u.Kind != config.KindAgent {
		t.Fatalf("codex: %+v %v", u, ok)
	}
	if g := cfg.GrantsOf("codex"); len(g) != 1 || g[0].Target != "board-01" || g[0].Level != "operate" {
		t.Fatalf("codex's grants: %+v", g)
	}
	// Flags before the names work too.
	if code, _, errOut := user("", "rename", "-config", path, "codex", "claude"); code != exitOK {
		t.Fatalf("flags first: exit %d: %s", code, errOut)
	}
	refused(t, path, "", "unknown user", "rename", "nobody", "somebody", "-config", path)
	refused(t, path, "", "taken", "rename", "claude", "root", "-config", path)
	refused(t, path, "", "reserved", "rename", "claude", "local", "-config", path)
	refused(t, path, "", "user name", "rename", "claude", "Bad Name", "-config", path)
}

func TestUserListShowsNoTokens(t *testing.T) {
	path := userConfig(t, "")
	code, out, errOut := user("", "list", "-config", path)
	if code != exitOK {
		t.Fatalf("exit %d: %s", code, errOut)
	}
	for _, want := range []string{"NAME", "KIND", "ADMIN", "BLE", "PASSWORD", "root", "human", "claude", "agent"} {
		if !strings.Contains(out, want) {
			t.Errorf("list lacks %q:\n%s", want, out)
		}
	}
	for _, line := range strings.Split(out, "\n") {
		f := strings.Fields(line)
		if len(f) > 0 && f[0] == "root" && (f[2] != "yes" || f[len(f)-1] != "yes") {
			t.Errorf("root should be admin with a password: %q", line)
		}
		if len(f) > 0 && f[0] == "claude" && (f[2] != "no" || f[len(f)-1] != "no") {
			t.Errorf("claude should be neither: %q", line)
		}
	}
	if strings.Contains(out+errOut, "bh_") || strings.Contains(out+errOut, "$2") {
		t.Fatalf("list printed a secret:\n%s%s", out, errOut)
	}
}

func TestUserErrorsDoNotPrintTokens(t *testing.T) {
	path := userConfig(t, "")
	_, out, errOut := user(goodPass+"\n", "add", "root", "-config", path)
	if strings.Contains(out+errOut, "bh_") {
		t.Fatalf("an error printed a token: %q %q", out, errOut)
	}
	missing := filepath.Join(t.TempDir(), "nope.yaml")
	if code, _, errOut := user("", "list", "-config", missing); code != exitError || errOut == "" {
		t.Fatalf("list of a missing file: exit %d, %q", code, errOut)
	}
}

func TestUserUsage(t *testing.T) {
	path := userConfig(t, "")
	for _, args := range [][]string{
		{},
		{"bogus"},
		{"add", "-config", path},
		{"passwd", "-config", path},
		{"token", "-config", path},
		{"rm", "-config", path},
		{"rm", "a", "b", "-config", path},
		{"rename", "-config", path},
		{"rename", "claude", "-config", path},
		{"rename", "claude", "codex", "extra", "-config", path},
		{"list", "extra", "-config", path},
		{"add", "x", "-nope", "-config", path},
	} {
		if code, _, errOut := user("", args...); code != exitUsage || errOut == "" {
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

func TestUserRefusesWhileTheServerRuns(t *testing.T) {
	path := userConfig(t, healthServer(t))
	const msg = "benchhub is running with this configuration; stop it first (systemctl --user stop benchhub) or change users in Settings, Users"
	refused(t, path, goodPass+"\n", msg, "add", "alice", "-config", path)
	refused(t, path, goodPass+"\n", msg, "passwd", "root", "-config", path)
	refused(t, path, "", msg, "token", "root", "-config", path)
	refused(t, path, "", msg, "rm", "claude", "-config", path)
	refused(t, path, "", msg, "rename", "claude", "codex", "-config", path)
	// Reading is safe.
	if code, out, errOut := user("", "list", "-config", path); code != exitOK || !strings.Contains(out, "root") {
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
