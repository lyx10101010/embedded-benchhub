package sshconsole

import (
	"context"
	"crypto/ecdsa"
	"crypto/ed25519"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/rsa"
	"encoding/pem"
	"errors"
	"io"
	"net"
	"os"
	"path/filepath"
	"regexp"
	"runtime"
	"strings"
	"sync"
	"testing"
	"time"

	"golang.org/x/crypto/ssh"
	"golang.org/x/crypto/ssh/agent"

	"github.com/lyx10101010/embedded-benchhub/internal/fakessh"
	"github.com/lyx10101010/embedded-benchhub/internal/stream"
)

func newKey(t *testing.T) ssh.Signer {
	t.Helper()
	_, k, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	s, err := ssh.NewSignerFromKey(k)
	if err != nil {
		t.Fatal(err)
	}
	return s
}

func waitConnected(t *testing.T, c *stream.Console) {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for !c.Status().Connected {
		if time.Now().After(deadline) {
			t.Fatalf("never connected: %+v", c.Status())
		}
		time.Sleep(10 * time.Millisecond)
	}
}

func TestShellExecBreakAndPinnedKey(t *testing.T) {
	srv, err := fakessh.Start("root", "secret")
	if err != nil {
		t.Fatal(err)
	}
	defer srv.Close()

	var (
		mu      sync.Mutex
		learned string
	)
	open, err := Opener(Config{Address: srv.Addr, User: "root", Password: "secret",
		OnHostKey: func(fp string) { mu.Lock(); learned = fp; mu.Unlock() }})
	if err != nil {
		t.Fatal(err)
	}
	c := stream.NewConsole(stream.ConsoleOptions{Name: "ssh0", Open: open, RetryInterval: 50 * time.Millisecond})
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	go c.Run(ctx)
	waitConnected(t, c)

	ectx, ecancel := context.WithTimeout(ctx, 5*time.Second)
	defer ecancel()
	prompt := regexp.MustCompile(`\S+@\S+:\S*# $`)
	if _, err := stream.Expect(ectx, c.Ring(), 0, prompt); err != nil {
		t.Fatalf("no prompt: %v", err)
	}
	res, err := stream.Exec(ectx, c.Ring(), "uname -a", "\r", prompt, "", c.Write)
	if err != nil || !strings.Contains(res.Output, "Linux sshdev") {
		t.Fatalf("exec: %+v %v", res, err)
	}
	if err := c.Break(200 * time.Millisecond); err != nil || srv.Breaks() != 1 {
		t.Fatalf("break: %v (server saw %d)", err, srv.Breaks())
	}
	mu.Lock()
	got := learned
	mu.Unlock()
	if got != srv.Fingerprint {
		t.Fatalf("learned key %q, server key %q", got, srv.Fingerprint)
	}

	// The board reboots: the console reconnects on its own.
	srv.DropAll()
	deadline := time.Now().Add(5 * time.Second)
	for srv.Sessions() < 2 {
		if time.Now().After(deadline) {
			t.Fatalf("did not reconnect: %+v", c.Status())
		}
		time.Sleep(20 * time.Millisecond)
	}
	waitConnected(t, c)
}

func TestHostKeyMismatchIsRefused(t *testing.T) {
	srv, err := fakessh.StartWithKey("root", "secret", newKey(t))
	if err != nil {
		t.Fatal(err)
	}
	defer srv.Close()
	other := ssh.FingerprintSHA256(newKey(t).PublicKey())
	open, err := Opener(Config{Address: srv.Addr, User: "root", Password: "secret", HostKey: other})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := open(); !errors.Is(err, ErrHostKeyMismatch) {
		t.Fatalf("err = %v, want host key mismatch", err)
	}
	open, _ = Opener(Config{Address: srv.Addr, User: "root", Password: "secret", HostKey: srv.Fingerprint})
	p, err := open()
	if err != nil {
		t.Fatalf("pinned key refused: %v", err)
	}
	_ = p.Close()
}

func TestWrongPasswordAndConfig(t *testing.T) {
	srv, err := fakessh.Start("root", "secret")
	if err != nil {
		t.Fatal(err)
	}
	defer srv.Close()
	open, _ := Opener(Config{Address: srv.Addr, User: "root", Password: "nope", DialTimeout: 2 * time.Second})
	if _, err := open(); err == nil {
		t.Fatal("wrong password accepted")
	}
	for _, bad := range []Config{{User: "root", Password: "x"}, {Address: "h", Password: "x"}} {
		if _, err := Opener(bad); err == nil {
			t.Errorf("%+v: expected an error", bad)
		}
	}
	c := Config{Address: "10.0.0.1", User: "root", Password: "x"}
	if err := c.Normalize(); err != nil || c.Address != "10.0.0.1:22" {
		t.Fatalf("default port: %q %v", c.Address, err)
	}
}

func TestBoardWithoutAPassword(t *testing.T) {
	srv, err := fakessh.Start("root", "") // accepts an empty password, like dropbear with no root password
	if err != nil {
		t.Fatal(err)
	}
	defer srv.Close()
	open, err := Opener(Config{Address: srv.Addr, User: "root", DialTimeout: 2 * time.Second})
	if err != nil {
		t.Fatal(err)
	}
	p, err := open()
	if err != nil {
		t.Fatalf("login without a password: %v", err)
	}
	_ = p.Close()

	// A board that does want a password still refuses.
	locked, err := fakessh.Start("root", "secret")
	if err != nil {
		t.Fatal(err)
	}
	defer locked.Close()
	open, _ = Opener(Config{Address: locked.Addr, User: "root", DialTimeout: 2 * time.Second})
	if _, err := open(); err == nil {
		t.Fatal("logged in to a board that wants a password")
	}
}

// noOwnKeys gives the test a home without ~/.ssh and no SSH agent, so the
// bench machine's own keys are none.
func noOwnKeys(t *testing.T) string {
	t.Helper()
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("USERPROFILE", home)
	t.Setenv("SSH_AUTH_SOCK", "")
	return home
}

// writeKey saves k as an unencrypted OpenSSH private key file.
func writeKey(t *testing.T, path string, k ed25519.PrivateKey) {
	t.Helper()
	block, err := ssh.MarshalPrivateKey(k, "")
	if err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, pem.EncodeToMemory(block), 0o600); err != nil {
		t.Fatal(err)
	}
}

func newEd25519(t *testing.T) (ed25519.PrivateKey, ssh.PublicKey) {
	t.Helper()
	pub, k, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	sp, err := ssh.NewPublicKey(pub)
	if err != nil {
		t.Fatal(err)
	}
	return k, sp
}

func TestOldAlgorithms(t *testing.T) {
	noOwnKeys(t)
	// Like an old dropbear: CBC, SHA-1 key exchange and MAC only.
	srv, err := fakessh.StartWith(fakessh.Options{User: "root", Password: "pw",
		KeyExchanges: []string{"diffie-hellman-group1-sha1"}, Ciphers: []string{"aes128-cbc"}, MACs: []string{"hmac-sha1"}})
	if err != nil {
		t.Fatal(err)
	}
	defer srv.Close()
	// The ssh package's defaults do not speak to it.
	if c, err := ssh.Dial("tcp", srv.Addr, &ssh.ClientConfig{User: "root", Auth: []ssh.AuthMethod{ssh.Password("pw")},
		HostKeyCallback: ssh.InsecureIgnoreHostKey(), Timeout: 2 * time.Second}); err == nil {
		_ = c.Close()
		t.Fatal("the defaults agreed with an old server: the test proves nothing")
	}
	open, err := Opener(Config{Address: srv.Addr, User: "root", Password: "pw", DialTimeout: 2 * time.Second})
	if err != nil {
		t.Fatal(err)
	}
	p, err := open()
	if err != nil {
		t.Fatalf("old algorithms: %v", err)
	}
	_ = p.Close()
}

func TestBenchMachinesOwnKey(t *testing.T) {
	home := noOwnKeys(t)
	k, pub := newEd25519(t)
	srv, err := fakessh.StartWith(fakessh.Options{User: "root", NoPassword: true, Keys: []ssh.PublicKey{pub}})
	if err != nil {
		t.Fatal(err)
	}
	defer srv.Close()
	open, err := Opener(Config{Address: srv.Addr, User: "root", DialTimeout: 2 * time.Second})
	if err != nil {
		t.Fatal(err)
	}
	if runtime.GOOS != "windows" { // where the OpenSSH agent of the machine may hold keys
		_, err := open()
		if err == nil || !strings.Contains(err.Error(), "the board accepts only keys (it offers publickey), and the bench machine has none in its SSH agent or ~/.ssh") {
			t.Fatalf("no keys: %v", err)
		}
	}
	writeKey(t, filepath.Join(home, ".ssh", "id_ed25519"), k)
	p, err := open()
	if err != nil {
		t.Fatalf("with ~/.ssh/id_ed25519: %v", err)
	}
	_ = p.Close()

	// A key the board does not know is refused, and said so.
	other, _ := newEd25519(t)
	writeKey(t, filepath.Join(home, ".ssh", "id_ed25519"), other)
	if _, err := open(); err == nil || !strings.Contains(err.Error(), "refused those of the bench machine's SSH agent and ~/.ssh") {
		t.Fatalf("unknown key: %v", err)
	}
	// So is a key file of its own, which replaces the machine's keys.
	file := filepath.Join(t.TempDir(), "board_key")
	writeKey(t, file, other)
	open, _ = Opener(Config{Address: srv.Addr, User: "root", KeyFile: file, DialTimeout: 2 * time.Second})
	if _, err := open(); err == nil || !strings.Contains(err.Error(), "the board accepts only keys (it offers publickey) and refused the key file "+file) {
		t.Fatalf("unknown key file: %v", err)
	}
}

func TestSSHAgentKey(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("the agent is a named pipe on Windows")
	}
	noOwnKeys(t)
	k, pub := newEd25519(t)
	keyring := agent.NewKeyring()
	if err := keyring.Add(agent.AddedKey{PrivateKey: k}); err != nil {
		t.Fatal(err)
	}
	sock := filepath.Join(t.TempDir(), "agent.sock")
	ln, err := net.Listen("unix", sock)
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	go func() {
		for {
			c, err := ln.Accept()
			if err != nil {
				return
			}
			go func() { _ = agent.ServeAgent(keyring, c); _ = c.Close() }()
		}
	}()
	t.Setenv("SSH_AUTH_SOCK", sock)
	srv, err := fakessh.StartWith(fakessh.Options{User: "root", NoPassword: true, Keys: []ssh.PublicKey{pub}})
	if err != nil {
		t.Fatal(err)
	}
	defer srv.Close()
	open, _ := Opener(Config{Address: srv.Addr, User: "root", DialTimeout: 2 * time.Second})
	p, err := open()
	if err != nil {
		t.Fatalf("with the agent's key: %v", err)
	}
	_ = p.Close()
}

func TestRefusedPasswordSaysWhy(t *testing.T) {
	noOwnKeys(t)
	srv, err := fakessh.Start("root", "secret")
	if err != nil {
		t.Fatal(err)
	}
	defer srv.Close()
	for pw, want := range map[string]string{
		"":     "the board wants a password for root: set it in the console's settings",
		"nope": "the board refused the password for root",
	} {
		open, _ := Opener(Config{Address: srv.Addr, User: "root", Password: pw, DialTimeout: 2 * time.Second})
		if _, err := open(); err == nil || !strings.Contains(err.Error(), want) || !strings.HasPrefix(err.Error(), "ssh root@"+srv.Addr+": ") {
			t.Errorf("password %q: %v", pw, err)
		}
	}
}

// TestHostKeyChoiceIsTheDefault checks that a board with several host keys
// sends the one it sent to earlier versions, which used the ssh package's
// default host key algorithms: the pinned key must still match.
func TestHostKeyChoiceIsTheDefault(t *testing.T) {
	noOwnKeys(t)
	ed := newKey(t)
	ec, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	rk, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatal(err)
	}
	var more []ssh.Signer
	for _, k := range []any{ec, rk} {
		s, err := ssh.NewSignerFromKey(k)
		if err != nil {
			t.Fatal(err)
		}
		more = append(more, s)
	}
	srv, err := fakessh.StartWith(fakessh.Options{User: "root", Password: "pw", HostKey: ed, MoreHostKeys: more})
	if err != nil {
		t.Fatal(err)
	}
	defer srv.Close()
	var want string
	c, err := ssh.Dial("tcp", srv.Addr, &ssh.ClientConfig{User: "root", Auth: []ssh.AuthMethod{ssh.Password("pw")}, Timeout: 2 * time.Second,
		HostKeyCallback: func(_ string, _ net.Addr, k ssh.PublicKey) error { want = ssh.FingerprintSHA256(k); return nil }})
	if err != nil {
		t.Fatal(err)
	}
	_ = c.Close()
	learned := make(chan string, 1)
	open, _ := Opener(Config{Address: srv.Addr, User: "root", Password: "pw", DialTimeout: 2 * time.Second,
		OnHostKey: func(fp string) { learned <- fp }})
	p, err := open()
	if err != nil {
		t.Fatal(err)
	}
	_ = p.Close()
	if got := <-learned; got != want {
		t.Fatalf("pinned %s, the ssh package's defaults get %s", got, want)
	}
}

func TestRefusedKeyFileSaysWhy(t *testing.T) {
	noOwnKeys(t)
	_, pub := newEd25519(t)
	other, _ := newEd25519(t)
	file := filepath.Join(t.TempDir(), "board_key")
	writeKey(t, file, other)
	both, err := fakessh.StartWith(fakessh.Options{User: "root", Password: "secret", Keys: []ssh.PublicKey{pub}})
	if err != nil {
		t.Fatal(err)
	}
	defer both.Close()
	passwordOnly, err := fakessh.Start("root", "secret")
	if err != nil {
		t.Fatal(err)
	}
	defer passwordOnly.Close()
	for _, tc := range []struct {
		srv      *fakessh.Server
		password string
		want     string
	}{
		{both, "", "the board refused the key file " + file},
		{both, "nope", "the board refused the key file " + file + " and the password for root"},
		{passwordOnly, "", "the board wants a password for root: set it in the console's settings"},
	} {
		open, _ := Opener(Config{Address: tc.srv.Addr, User: "root", KeyFile: file, Password: tc.password, DialTimeout: 2 * time.Second})
		if _, err := open(); err == nil || !strings.HasSuffix(err.Error(), ": "+tc.want) {
			t.Errorf("key file, password %q: %v, want %q", tc.password, err, tc.want)
		}
	}
}

func TestCommandRunsBesideTheShell(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("the fake board runs commands with sh")
	}
	srv, err := fakessh.StartWith(fakessh.Options{User: "root", Password: "secret", ExecDir: t.TempDir()})
	if err != nil {
		t.Fatal(err)
	}
	defer srv.Close()
	open, err := Opener(Config{Address: srv.Addr, User: "root", Password: "secret"})
	if err != nil {
		t.Fatal(err)
	}
	c := stream.NewConsole(stream.ConsoleOptions{Name: "ssh0", Open: open, RetryInterval: 50 * time.Millisecond})
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	go c.Run(ctx)
	waitConnected(t, c)
	ectx, ecancel := context.WithTimeout(ctx, 5*time.Second)
	defer ecancel()
	if _, err := stream.Expect(ectx, c.Ring(), 0, regexp.MustCompile(`# $`)); err != nil {
		t.Fatalf("no prompt: %v", err)
	}
	_, before := c.Ring().Bounds()

	// Bytes go both ways unchanged, NUL and all.
	data := "line 1\nline 2\x00\xff"
	var out strings.Builder
	if err := c.Command(ectx, "cat", strings.NewReader(data), &out); err != nil || out.String() != data {
		t.Fatalf("cat: %q %v", out.String(), err)
	}
	// A failing command says what it printed on stderr, and its status.
	err = c.Command(ectx, "echo 'no such file' >&2; exit 3", nil, io.Discard)
	if err == nil || !strings.Contains(err.Error(), "no such file") || !strings.Contains(err.Error(), "exit status 3") {
		t.Fatalf("failing command: %v", err)
	}
	// The caller going away ends the command.
	cctx, ccancel := context.WithTimeout(ectx, 200*time.Millisecond)
	defer ccancel()
	start := time.Now()
	if err := c.Command(cctx, "sleep 10", nil, io.Discard); err == nil || time.Since(start) > 3*time.Second {
		t.Fatalf("cancelled command: %v after %s", err, time.Since(start))
	}
	// None of it reached the console: watchers of the shell see nothing.
	if _, after := c.Ring().Bounds(); after != before {
		data, _, _ := c.Ring().ReadFrom(before, 1024)
		t.Fatalf("the console got %q", data)
	}
	if !c.Status().Connected {
		t.Fatalf("the shell was closed: %+v", c.Status())
	}
}

func TestCommandOnABoardThatRunsNone(t *testing.T) {
	srv, err := fakessh.Start("root", "secret")
	if err != nil {
		t.Fatal(err)
	}
	defer srv.Close()
	open, err := Opener(Config{Address: srv.Addr, User: "root", Password: "secret"})
	if err != nil {
		t.Fatal(err)
	}
	c := stream.NewConsole(stream.ConsoleOptions{Name: "ssh0", Open: open, RetryInterval: 50 * time.Millisecond})
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	go c.Run(ctx)
	waitConnected(t, c)
	err = c.Command(ctx, "cat", nil, io.Discard)
	if err == nil || !strings.Contains(err.Error(), "does not run commands") {
		t.Fatalf("err = %v", err)
	}
}
