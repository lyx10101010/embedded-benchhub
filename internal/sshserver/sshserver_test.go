package sshserver

import (
	"bytes"
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"io"
	"net"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"golang.org/x/crypto/ssh"

	"github.com/lyx10101010/embedded-benchhub/internal/auth"
	"github.com/lyx10101010/embedded-benchhub/internal/stream"
	"github.com/lyx10101010/embedded-benchhub/internal/target"
)

const (
	humanTok  = "human-token-0123456789"
	agentTok  = "agent-token-0123456789"
	viewerTok = "viewer-token-0123456789"
)

var agent = target.Actor{Kind: target.KindAgent, Name: "claude"}

// personKey is a key the server knows; strangerKey is one it does not.
var personKey, strangerKey = newSigner(), newSigner()

func newSigner() ssh.Signer {
	_, k, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		panic(err)
	}
	s, err := ssh.NewSignerFromKey(k)
	if err != nil {
		panic(err)
	}
	return s
}

// shellPort is a fake device: it echoes keys and answers Enter with "ok".
type shellPort struct {
	mu      sync.Mutex
	in      chan []byte
	written []byte
	closed  chan struct{}
	once    sync.Once
}

func newShellPort() *shellPort {
	return &shellPort{in: make(chan []byte, 64), closed: make(chan struct{})}
}

func (p *shellPort) Read(b []byte) (int, error) {
	select {
	case d := <-p.in:
		return copy(b, d), nil
	case <-p.closed:
		return 0, io.EOF
	}
}

func (p *shellPort) Write(b []byte) (int, error) {
	p.mu.Lock()
	p.written = append(p.written, b...)
	p.mu.Unlock()
	out := strings.ReplaceAll(string(b), "\r", "\r\nok\r\n# ")
	p.in <- []byte(out)
	return len(b), nil
}

func (p *shellPort) Close() error { p.once.Do(func() { close(p.closed) }); return nil }

func (p *shellPort) Written() string {
	p.mu.Lock()
	defer p.mu.Unlock()
	return string(p.written)
}

type bench struct {
	t    *testing.T
	addr string
	tg   *target.Target
	port *shellPort
}

func newBench(t *testing.T) *bench {
	t.Helper()
	port := newShellPort()
	con := stream.NewConsole(stream.ConsoleOptions{Name: "uart0", Open: func() (stream.Port, error) { return port, nil }})
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)
	go con.Run(ctx)
	// History with a terminal query that must not be replayed.
	con.Ring().Write([]byte("boot\r\n\x1b[6nready\r\n# "))
	tg := target.New("board", "", []target.ConsoleSpec{{Console: con}}, nil)
	// watcher has no grant, so it only watches.
	tg.SetAccess(target.Access{Default: target.LevelView, Grants: []target.Grant{
		{User: "share", Level: target.LevelManage},
		{User: "alice@laptop", Level: target.LevelManage},
		{User: "claude", Level: target.LevelOperate},
	}})
	a := auth.New([]auth.Token{
		{Name: "share", Kind: target.KindHuman, Secret: humanTok},
		{Name: "claude", Kind: target.KindAgent, Secret: agentTok},
		{Name: "watcher", Kind: target.KindHuman, Secret: viewerTok},
	})
	key, err := LoadOrCreateHostKey(filepath.Join(t.TempDir(), "hostkey"))
	if err != nil {
		t.Fatal(err)
	}
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	srv := &Server{Registry: target.NewRegistry(tg), Auth: a, HostKey: key, PublicKey: func(k ssh.PublicKey) (target.Actor, bool) {
		if bytes.Equal(k.Marshal(), personKey.PublicKey().Marshal()) {
			return target.Actor{Kind: target.KindHuman, Name: "alice@laptop"}, true
		}
		return target.Actor{}, false
	}}
	go func() { _ = srv.Serve(ctx, ln) }()
	for !con.Status().Connected {
		time.Sleep(5 * time.Millisecond)
	}
	return &bench{t: t, addr: ln.Addr().String(), tg: tg, port: port}
}

// term is one interactive SSH session.
type term struct {
	t       *testing.T
	session *ssh.Session
	stdin   io.Writer
	mu      sync.Mutex
	out     strings.Builder
	done    chan struct{}
}

func (b *bench) login(user, password string) (*term, error) {
	b.t.Helper()
	return b.loginWith(user, ssh.Password(password))
}

func (b *bench) loginWith(user string, method ssh.AuthMethod) (*term, error) {
	b.t.Helper()
	client, err := ssh.Dial("tcp", b.addr, &ssh.ClientConfig{
		User: user, Auth: []ssh.AuthMethod{method},
		HostKeyCallback: ssh.InsecureIgnoreHostKey(), Timeout: 5 * time.Second,
	})
	if err != nil {
		return nil, err
	}
	b.t.Cleanup(func() { _ = client.Close() })
	s, err := client.NewSession()
	if err != nil {
		return nil, err
	}
	if err := s.RequestPty("xterm", 40, 120, ssh.TerminalModes{}); err != nil {
		return nil, err
	}
	stdin, _ := s.StdinPipe()
	stdout, _ := s.StdoutPipe()
	if err := s.Shell(); err != nil {
		return nil, err
	}
	tm := &term{t: b.t, session: s, stdin: stdin, done: make(chan struct{})}
	go func() {
		defer close(tm.done)
		buf := make([]byte, 1024)
		for {
			n, err := stdout.Read(buf)
			tm.mu.Lock()
			tm.out.Write(buf[:n])
			tm.mu.Unlock()
			if err != nil {
				return
			}
		}
	}()
	return tm, nil
}

func (tm *term) send(s string) {
	tm.t.Helper()
	if _, err := io.WriteString(tm.stdin, s); err != nil {
		tm.t.Fatal(err)
	}
}

func (tm *term) text() string {
	tm.mu.Lock()
	defer tm.mu.Unlock()
	return tm.out.String()
}

func (tm *term) waitFor(substr string) {
	tm.t.Helper()
	deadline := time.Now().Add(3 * time.Second)
	for !strings.Contains(tm.text(), substr) {
		if time.Now().After(deadline) {
			tm.t.Fatalf("never saw %q; got %q", substr, tm.text())
		}
		time.Sleep(10 * time.Millisecond)
	}
}

func TestPersonTypesAndUsesTheMenu(t *testing.T) {
	b := newBench(t)
	me, err := b.login("board", humanTok)
	if err != nil {
		t.Fatal(err)
	}
	me.waitFor("[benchhub] board · uart0")
	me.waitFor("ready")
	if strings.Contains(me.text(), "\x1b[6n") {
		t.Fatal("a terminal query was replayed")
	}

	// Typing on a free device takes control, like the browser.
	me.send("ls\r")
	me.waitFor("ok")
	if c := b.tg.Control(); c.Holder == nil || c.Holder.Name != "share" {
		t.Fatalf("control after typing: %+v", c)
	}
	if _, err := b.tg.Acquire(agent); err == nil {
		t.Fatal("agent took control from a person typing over SSH")
	}

	// Ctrl-] r hands control to the AI; keys are then held back.
	me.send("\x1dr")
	me.waitFor("control released")
	if _, err := b.tg.Acquire(agent); err != nil {
		t.Fatal(err)
	}
	before := b.port.Written()
	me.send("x")
	me.waitFor("has control; your keys are not sent")
	time.Sleep(50 * time.Millisecond)
	if b.port.Written() != before {
		t.Fatal("keys reached the device while the agent held control")
	}

	// Ctrl-] t takes it back; the agent's pending calls are revoked.
	me.send("\x1dt")
	me.waitFor("you have control")
	if c := b.tg.Control(); c.Holder == nil || c.Holder.Kind != target.KindHuman {
		t.Fatalf("control after take: %+v", c)
	}

	// Ctrl-] b sends a break (unsupported by this fake port: reported).
	me.send("\x1db")
	me.waitFor("operation not supported")

	// Ctrl-] q quits with exit status 0.
	me.send("\x1dq")
	select {
	case <-me.done:
	case <-time.After(3 * time.Second):
		t.Fatal("session did not end")
	}
	if err := me.session.Wait(); err != nil {
		t.Fatalf("exit: %v", err)
	}
}

func TestWatchOnlyAndBadLogins(t *testing.T) {
	b := newBench(t)
	v, err := b.login("board/uart0", viewerTok)
	if err != nil {
		t.Fatal(err)
	}
	v.waitFor("watch only")
	v.send("reboot\r")
	v.waitFor("can only watch")
	if strings.Contains(b.port.Written(), "reboot") {
		t.Fatal("a viewer's keys reached the device")
	}

	if _, err := b.login("board", "wrong-token-0123456789"); err == nil {
		t.Fatal("wrong token accepted")
	}

	u, err := b.login("nope", humanTok)
	if err != nil {
		t.Fatal(err)
	}
	u.waitFor(`unknown device "nope"`)
	u.waitFor("devices: board")
	<-u.done
	if err := u.session.Wait(); err == nil {
		t.Fatal("unknown device should exit with an error status")
	}
}

func TestHostKeyIsKept(t *testing.T) {
	path := filepath.Join(t.TempDir(), "k")
	a, err := LoadOrCreateHostKey(path)
	if err != nil {
		t.Fatal(err)
	}
	b, err := LoadOrCreateHostKey(path)
	if err != nil {
		t.Fatal(err)
	}
	if ssh.FingerprintSHA256(a.PublicKey()) != ssh.FingerprintSHA256(b.PublicKey()) {
		t.Fatal("host key changed between starts")
	}
}

func TestPublicKeyLogin(t *testing.T) {
	b := newBench(t)
	if _, err := b.loginWith("board", ssh.PublicKeys(strangerKey)); err == nil {
		t.Fatal("an unknown public key logged in")
	}
	me, err := b.loginWith("board", ssh.PublicKeys(personKey))
	if err != nil {
		t.Fatalf("listed key refused: %v", err)
	}
	me.waitFor("Ctrl-] for the menu")
	me.send("id\r")
	me.waitFor("ok")
	if c := b.tg.Control(); c.Holder == nil || !c.Holder.Same(target.Actor{Kind: target.KindHuman, Name: "alice@laptop"}) {
		t.Fatalf("control after typing with a key: %+v", c)
	}
}
