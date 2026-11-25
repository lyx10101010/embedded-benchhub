package sshconsole

import (
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"errors"
	"regexp"
	"strings"
	"sync"
	"testing"
	"time"

	"golang.org/x/crypto/ssh"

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
