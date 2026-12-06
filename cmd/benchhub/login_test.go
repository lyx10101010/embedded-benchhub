//go:build linux || darwin

package main

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/http/httputil"
	"net/url"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"github.com/lyx10101010/embedded-benchhub/internal/auth"
	"github.com/lyx10101010/embedded-benchhub/internal/client"
	"github.com/lyx10101010/embedded-benchhub/internal/config"
)

const alicePassword = "correct horse battery"

// loginBench is a bench where alice can sign in with a password, and a
// credentials file in a temporary directory, never the real one.
func newLoginBench(t *testing.T) (*cliBench, string) {
	t.Helper()
	hash, err := auth.HashPassword(alicePassword)
	if err != nil {
		t.Fatal(err)
	}
	b := newCLIBench(t, func(cfg *config.Config) {
		for i := range cfg.Users {
			if cfg.Users[i].Name == "alice" {
				cfg.Users[i].PasswordHash = hash
			}
		}
	})
	return b, filepath.Join(t.TempDir(), "benchhub", "credentials.json")
}

// runAs runs a command with the given standard input, the environment
// and the credentials file.
func (b *cliBench) runAs(cred, stdin string, env map[string]string, args ...string) (code int, stdout, stderr string) {
	b.t.Helper()
	var out, errOut syncBuffer
	c := &cli{stdin: strings.NewReader(stdin), stdout: &out, stderr: &errOut, credFile: cred, getenv: func(k string) string {
		if k == "BENCHHUB_URL" {
			return b.url
		}
		return env[k]
	}}
	code = c.run(args[0], args[1:])
	return code, out.String(), errOut.String()
}

func TestLoginStoresCredential(t *testing.T) {
	b, cred := newLoginBench(t)
	code, out, errOut := b.runAs(cred, alicePassword+"\n", nil, "login", "-name", "alice")
	if code != exitOK || out != "signed in to "+b.url+" as alice\n" {
		t.Fatalf("login: %d %q %q", code, out, errOut)
	}
	data, err := os.ReadFile(cred)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(data)+out+errOut, alicePassword) {
		t.Fatal("the password was stored or printed")
	}
	var m map[string]client.Credential
	if err := json.Unmarshal(data, &m); err != nil {
		t.Fatal(err)
	}
	c, ok := m[b.url] // httptest gives scheme://127.0.0.1:port, already normal
	if !ok || !strings.HasPrefix(c.Token, "bhs_") || c.Name != "alice" || len(m) != 1 {
		t.Fatalf("credentials = %+v", m)
	}
	if runtime.GOOS != "windows" {
		if st, err := os.Stat(cred); err != nil || st.Mode().Perm() != 0o600 {
			t.Fatalf("file mode: %v, %v", st, err)
		}
		if st, err := os.Stat(filepath.Dir(cred)); err != nil || st.Mode().Perm() != 0o700 {
			t.Fatalf("directory mode: %v, %v", st, err)
		}
	}
	// The stored session is used: the board is taken as alice.
	if code, out, errOut := b.runAs(cred, "", nil, "take", "board-01"); code != exitOK || !strings.Contains(out, "human alice") {
		t.Fatalf("take with the stored sign-in: %d %q %q", code, out, errOut)
	}
}

func TestLoginAsksForTheNameOnStandardInput(t *testing.T) {
	b, cred := newLoginBench(t)
	code, out, errOut := b.runAs(cred, "alice\n"+alicePassword+"\n", nil, "login")
	if code != exitOK || !strings.Contains(out, "as alice") {
		t.Fatalf("login: %d %q %q", code, out, errOut)
	}
	if !strings.Contains(errOut, "Name") {
		t.Fatalf("no name prompt on stderr: %q", errOut)
	}
}

func TestLoginWrongPassword(t *testing.T) {
	b, cred := newLoginBench(t)
	code, out, errOut := b.runAs(cred, "not the password\n", nil, "login", "-name", "alice")
	if code != exitError || out != "" || !strings.Contains(errOut, "wrong user name or password") {
		t.Fatalf("login: %d %q %q", code, out, errOut)
	}
	if strings.Contains(errOut, "not the password") {
		t.Fatal("the password was echoed")
	}
	if _, err := os.Stat(cred); !os.IsNotExist(err) {
		t.Fatalf("a failed login stored something: %v", err)
	}
	// A failed login keeps the sign-in that was already there.
	if code, _, errOut := b.runAs(cred, alicePassword+"\n", nil, "login", "-name", "alice"); code != exitOK {
		t.Fatal(errOut)
	}
	before, _ := os.ReadFile(cred)
	if code, _, _ := b.runAs(cred, "nope\n", nil, "login", "-name", "alice"); code != exitError {
		t.Fatal("wrong password accepted")
	}
	if after, _ := os.ReadFile(cred); string(after) != string(before) {
		t.Fatal("a failed login changed the stored sign-in")
	}
}

func TestLoginWithoutAPassword(t *testing.T) {
	b, cred := newLoginBench(t)
	if code, _, errOut := b.runAs(cred, "", nil, "login", "-name", "alice"); code != exitError || !strings.Contains(errOut, "password") {
		t.Fatalf("empty standard input: %d %q", code, errOut)
	}
	if code, _, _ := b.runAs("", alicePassword+"\n", nil, "login", "-name", "alice"); code != exitError {
		t.Fatal("login with nowhere to store it must fail, not pretend")
	}
}

func TestLogoutForgets(t *testing.T) {
	b, cred := newLoginBench(t)
	if code, _, errOut := b.runAs(cred, alicePassword+"\n", nil, "login", "-name", "alice"); code != exitOK {
		t.Fatal(errOut)
	}
	var m map[string]client.Credential
	data, _ := os.ReadFile(cred)
	_ = json.Unmarshal(data, &m)
	session := m[b.url].Token

	code, out, errOut := b.runAs(cred, "", nil, "logout")
	if code != exitOK || out != "signed out of "+b.url+"\n" {
		t.Fatalf("logout: %d %q %q", code, out, errOut)
	}
	data, _ = os.ReadFile(cred)
	if strings.Contains(string(data), session) || strings.Contains(string(data), b.url) {
		t.Fatalf("the credential is still stored: %s", data)
	}
	// The server ended the session too, not only the file.
	if code, _, _ := b.runAs(cred, "", map[string]string{"BENCHHUB_TOKEN": session}, "list"); code != exitError {
		t.Fatal("the session still works after logout")
	}
	// Signing out twice is harmless.
	if code, out, _ := b.runAs(cred, "", nil, "logout"); code != exitOK || !strings.Contains(out, "signed out") {
		t.Fatalf("second logout: %d %q", code, out)
	}
}

func TestLogoutForgetsWhenTheServerIsGone(t *testing.T) {
	_, cred := newLoginBench(t)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {}))
	url := srv.URL
	srv.Close()
	if err := client.SaveCredential(cred, url, client.Credential{Token: "bhs_x", Name: "alice"}); err != nil {
		t.Fatal(err)
	}
	var out, errOut syncBuffer
	c := &cli{stdin: strings.NewReader(""), stdout: &out, stderr: &errOut, credFile: cred, getenv: func(string) string { return "" }}
	if code := c.run("logout", []string{"-url", url}); code != exitOK || !strings.Contains(out.String(), "signed out of "+url) {
		t.Fatalf("logout: %d %q %q", code, out.String(), errOut.String())
	}
	if _, ok, _ := client.LoadCredential(cred, url); ok {
		t.Fatal("the credential was kept because the server could not be reached")
	}
	if !strings.Contains(errOut.String(), "could not end") {
		t.Fatalf("the failed server call was not mentioned: %q", errOut.String())
	}
}

func TestTokenOrder(t *testing.T) {
	b, cred := newLoginBench(t)
	if err := client.SaveCredential(cred, b.url, client.Credential{Token: "bhs_stale", Name: "alice"}); err != nil {
		t.Fatal(err)
	}
	// The stored credential alone: used, and said to be stale when the
	// server refuses it.
	code, _, errOut := b.runAs(cred, "", nil, "list")
	if code != exitError || !strings.Contains(errOut, "the saved sign-in for "+b.url+" is no longer valid; run benchhub login") {
		t.Fatalf("stored only: %d %q", code, errOut)
	}
	// $BENCHHUB_TOKEN beats the stored credential.
	if code, _, errOut := b.runAs(cred, "", map[string]string{"BENCHHUB_TOKEN": humanToken}, "list"); code != exitOK {
		t.Fatalf("env over stored: %d %q", code, errOut)
	}
	// -token beats the environment.
	code, _, errOut = b.runAs(cred, "", map[string]string{"BENCHHUB_TOKEN": humanToken}, "list", "-token", "wrong")
	if code != exitError || !strings.Contains(errOut, "BENCHHUB_TOKEN") || strings.Contains(errOut, "saved sign-in") {
		t.Fatalf("flag over env: %d %q", code, errOut)
	}
	// A token given on purpose that fails does not blame the saved one.
	code, _, errOut = b.runAs(cred, "", map[string]string{"BENCHHUB_TOKEN": "wrong"}, "list")
	if code != exitError || strings.Contains(errOut, "saved sign-in") || !strings.Contains(errOut, "run benchhub login (or set BENCHHUB_TOKEN)") {
		t.Fatalf("env: %d %q", code, errOut)
	}
	// Another hub's credential is not sent here: without one of its own
	// the command is told to sign in.
	other := filepath.Join(t.TempDir(), "credentials.json")
	if err := client.SaveCredential(other, "http://127.0.0.1:1", client.Credential{Token: "bhs_stale"}); err != nil {
		t.Fatal(err)
	}
	if code, _, errOut := b.runAs(other, "", nil, "list"); code != exitError || strings.Contains(errOut, "saved sign-in") || !strings.Contains(errOut, "run benchhub login (or set BENCHHUB_TOKEN)") {
		t.Fatalf("a credential for another hub: %d %q", code, errOut)
	}
}

func TestStoredCredentialFileIsCorrupt(t *testing.T) {
	b, cred := newLoginBench(t)
	if err := os.MkdirAll(filepath.Dir(cred), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(cred, []byte("nonsense"), 0o600); err != nil {
		t.Fatal(err)
	}
	if code, _, errOut := b.runAs(cred, "", nil, "list"); code != exitError || !strings.Contains(errOut, cred) {
		t.Fatalf("corrupt file: %d %q", code, errOut)
	}
	if code, _, _ := b.runAs(cred, "", map[string]string{"BENCHHUB_TOKEN": humanToken}, "list"); code != exitOK {
		t.Fatal("a token given on purpose must not need the file")
	}
}

// Behind a reverse proxy at a path, login and logout talk to the address
// as given, like every other command, and keep the sign-in under the
// normalized address.
func TestLoginBehindAPathPrefix(t *testing.T) {
	b, cred := newLoginBench(t)
	proxy := httptest.NewServer(http.StripPrefix("/bench", httputil.NewSingleHostReverseProxy(mustParse(t, b.url))))
	t.Cleanup(proxy.Close)
	prefixed := proxy.URL + "/bench"
	run := func(stdin string, args ...string) (int, string, string) {
		var out, errOut syncBuffer
		c := &cli{stdin: strings.NewReader(stdin), stdout: &out, stderr: &errOut, credFile: cred, getenv: func(string) string { return "" }}
		code := c.run(args[0], append(args[1:], "-url", prefixed))
		return code, out.String(), errOut.String()
	}
	if code, out, errOut := run(alicePassword+"\n", "login", "-name", "alice"); code != exitOK || out != "signed in to "+proxy.URL+" as alice\n" {
		t.Fatalf("login: %d %q %q", code, out, errOut)
	}
	if code, _, errOut := run("", "list"); code != exitOK {
		t.Fatalf("list with the saved sign-in: %d %q", code, errOut)
	}
	cred1, _, _ := client.LoadCredential(cred, proxy.URL)
	if code, _, errOut := run("", "logout"); code != exitOK || strings.Contains(errOut, "could not end") {
		t.Fatalf("logout: %d %q", code, errOut)
	}
	if code, _, _ := b.runAs(cred, "", map[string]string{"BENCHHUB_TOKEN": cred1.Token}, "list"); code != exitError {
		t.Fatal("the session still works after logout")
	}
}

func mustParse(t *testing.T, raw string) *url.URL {
	t.Helper()
	u, err := url.Parse(raw)
	if err != nil {
		t.Fatal(err)
	}
	return u
}
