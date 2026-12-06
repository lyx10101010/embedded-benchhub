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

	"golang.org/x/crypto/bcrypt"
	"golang.org/x/crypto/ssh"

	"github.com/lyx10101010/embedded-benchhub/internal/auth"
	"github.com/lyx10101010/embedded-benchhub/internal/stream"
	"github.com/lyx10101010/embedded-benchhub/internal/target"
)

const (
	humanTok  = "human-token-0123456789"
	agentTok  = "agent-token-0123456789"
	viewerTok = "viewer-token-0123456789"
	aliceTok  = "alice-token-0123456789"
	bobTok    = "bob-token-0123456789"
	alicePW   = "alice-password"
	rootPW    = "root-password"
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
	duo  *target.Target
	port *shellPort
	auth *auth.Auth
}

// hashed hashes pw at bcrypt's lowest cost, which keeps the tests fast.
func hashed(t *testing.T, pw string) string {
	t.Helper()
	h, err := bcrypt.GenerateFromPassword([]byte(pw), bcrypt.MinCost)
	if err != nil {
		t.Fatal(err)
	}
	return string(h)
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
		{User: "alice", Level: target.LevelManage},
		{User: "claude", Level: target.LevelOperate},
	}})
	// A board only the administrator sees.
	vault := target.New("vault", "", []target.ConsoleSpec{{Console: stream.NewConsole(stream.ConsoleOptions{Name: "uart0", Open: func() (stream.Port, error) { return newShellPort(), nil }})}}, nil)
	vault.SetAccess(target.Access{Default: target.LevelNone})
	// A board bob sees only because of its shell console.
	duo := target.New("duo", "", []target.ConsoleSpec{
		{Console: stream.NewConsole(stream.ConsoleOptions{Name: "shell", Open: func() (stream.Port, error) { return newShellPort(), nil }})},
		{Console: stream.NewConsole(stream.ConsoleOptions{Name: "uart", Open: func() (stream.Port, error) { return newShellPort(), nil }})},
	}, nil)
	duo.SetAccess(target.Access{Default: target.LevelNone, Grants: []target.Grant{
		{User: "bob", Level: target.LevelOperate, Consoles: []string{"shell"}},
		{User: "share", Level: target.LevelManage},
	}})
	a := auth.New([]auth.User{
		{Name: "share", Kind: target.KindHuman, Token: humanTok},
		{Name: "claude", Kind: target.KindAgent, Token: agentTok},
		{Name: "watcher", Kind: target.KindHuman, Token: viewerTok},
		{Name: "alice", Kind: target.KindHuman, Token: aliceTok, PasswordHash: hashed(t, alicePW)},
		{Name: "bob", Kind: target.KindHuman, Token: bobTok},
		{Name: "root", Kind: target.KindHuman, Admin: true, PasswordHash: hashed(t, rootPW)},
	})
	// The tests fail many logins on purpose; the delay after failures is
	// auth's to test.
	a.SetLoginBackoff(time.Millisecond, 2*time.Millisecond)
	key, err := LoadOrCreateHostKey(filepath.Join(t.TempDir(), "hostkey"))
	if err != nil {
		t.Fatal(err)
	}
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	srv := &Server{Registry: target.NewRegistry(tg, vault, duo), Auth: a, HostKey: key, PublicKey: func(k ssh.PublicKey) (auth.Principal, bool) {
		if bytes.Equal(k.Marshal(), personKey.PublicKey().Marshal()) {
			return auth.Principal{Actor: target.Actor{Kind: target.KindHuman, Name: "alice"}}, true
		}
		return auth.Principal{}, false
	}}
	go func() { _ = srv.Serve(ctx, ln) }()
	for !con.Status().Connected {
		time.Sleep(5 * time.Millisecond)
	}
	return &bench{t: t, addr: ln.Addr().String(), tg: tg, duo: duo, port: port, auth: a}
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
	if _, err := b.tg.Acquire(agent, nil); err == nil {
		t.Fatal("agent took control from a person typing over SSH")
	}

	// Ctrl-] r hands control to the AI; keys are then held back.
	me.send("\x1dr")
	me.waitFor("control released")
	if _, err := b.tg.Acquire(agent, nil); err != nil {
		t.Fatal(err)
	}
	before := b.port.Written()
	me.send("x")
	me.waitFor("agent:claude has control of uart0; your keys are not sent")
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

// The menu takes this console with t, the whole board with w, and
// releases everything with r.
func TestSSHMenuTakesConsoleOrBoard(t *testing.T) {
	b := newBench(t)
	me, err := b.login("duo/uart", humanTok)
	if err != nil {
		t.Fatal(err)
	}
	me.waitFor("Ctrl-] for the menu")
	share := target.Actor{Kind: target.KindHuman, Name: "share"}

	me.send("\x1dt")
	me.waitFor("you have control of uart")
	if !b.duo.Holds(share, "uart") || b.duo.Holds(share, "shell") || b.duo.Holds(share, "") {
		t.Fatalf("t took more or less than uart: %+v", b.duo.Control())
	}
	me.send("\x1dw")
	me.waitFor("you have control of the whole board")
	if !b.duo.Holds(share, "") || !b.duo.Holds(share, "shell") {
		t.Fatalf("w did not take the whole board: %+v", b.duo.Control())
	}
	me.send("\x1dr")
	me.waitFor("control released")
	if c := b.duo.Control(); c.State != "free" {
		t.Fatalf("r left something held: %+v", c)
	}
}

// A person typing over SSH is told when a manager takes their console.
func TestSSHNoticeWhenConsoleTaken(t *testing.T) {
	b := newBench(t)
	me, err := b.login("board", humanTok)
	if err != nil {
		t.Fatal(err)
	}
	me.waitFor("ready")
	me.send("ls\r")
	me.waitFor("ok")
	if !b.tg.Holds(target.Actor{Kind: target.KindHuman, Name: "share"}, "uart0") {
		t.Fatalf("typing did not take uart0: %+v", b.tg.Control())
	}
	if _, err := b.tg.Acquire(target.Actor{Kind: target.KindHuman, Name: "alice"}, []string{"uart0"}); err != nil {
		t.Fatal(err)
	}
	me.waitFor("alice took control")
}

// Only an event that takes this console, or the whole board, from me is
// a notice for me.
func TestTookFrom(t *testing.T) {
	me := target.Actor{Kind: target.KindHuman, Name: "share"}
	for detail, want := range map[string]bool{
		"took control of the whole board from human:share":       true,
		"took control of uart0 from human:share":                 true,
		"took control of shell, uart0 from agent:x, human:share": true,
		"took control of shell from human:share":                 false,
		"took control of uart0 from agent:x":                     false,
		"took control of uart0 from human:sharer":                false,
		"acquired control of uart0":                              false,
		"control released: access changed":                       false,
	} {
		if got := tookFrom(detail, me, "uart0"); got != want {
			t.Errorf("%q: %v, want %v", detail, got, want)
		}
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
	if c := b.tg.Control(); c.Holder == nil || !c.Holder.Same(target.Actor{Kind: target.KindHuman, Name: "alice"}) {
		t.Fatalf("control after typing with a key: %+v", c)
	}
}

func TestSplitLogin(t *testing.T) {
	for _, c := range []struct{ login, user, device string }{
		{"alice+board-01/uart0", "alice", "board-01/uart0"},
		{"alice+board-01", "alice", "board-01"},
		{"board-01", "", "board-01"},
		{"board-01/uart0", "", "board-01/uart0"},
		{"+board-01", "", "board-01"},
		{"alice+", "alice", ""},
		{"alice+a+b", "alice", "a+b"},
		{"", "", ""},
	} {
		if user, device := splitLogin(c.login); user != c.user || device != c.device {
			t.Errorf("splitLogin(%q) = (%q, %q), want (%q, %q)", c.login, user, device, c.user, c.device)
		}
	}
}

func TestSSHPasswordNeedsUser(t *testing.T) {
	b := newBench(t)
	session, _, err := b.auth.Login("", "alice", alicePW)
	if err != nil {
		t.Fatalf("login: %v", err)
	}
	for _, c := range []struct {
		name, login, secret string
		ok                  bool
	}{
		{"password with the user", "alice+board", alicePW, true},
		{"password without a user", "board", alicePW, false},
		{"password of another user", "bob+board", alicePW, false},
		{"password of nobody", "mallory+board", alicePW, false},
		{"wrong password", "alice+board", "not-the-password", false},
		{"token without a user", "board", aliceTok, true},
		{"token with its user", "alice+board", aliceTok, true},
		{"token of another user", "bob+board", aliceTok, false},
		{"session id with its user", "alice+board", session, false},
		{"session id without a user", "board", session, false},
		{"user without a password", "bob+board", "bob-password", false},
		{"empty password", "alice+board", "", false},
	} {
		tm, err := b.login(c.login, c.secret)
		if (err == nil) != c.ok {
			t.Errorf("%s: login %q: err = %v, want ok = %v", c.name, c.login, err, c.ok)
			continue
		}
		if err != nil {
			if !strings.Contains(err.Error(), "unable to authenticate") {
				t.Errorf("%s: %v", c.name, err)
			}
			continue
		}
		tm.waitFor("[benchhub] board · uart0")
		if strings.Contains(tm.text(), "unknown device") {
			t.Errorf("%s: the device part was not split off: %q", c.name, tm.text())
		}
	}
}

func TestSSHPublicKeyNamesTheUser(t *testing.T) {
	b := newBench(t)
	if _, err := b.loginWith("bob+board", ssh.PublicKeys(personKey)); err == nil {
		t.Fatal("alice's key logged in as bob")
	}
	me, err := b.loginWith("alice+board", ssh.PublicKeys(personKey))
	if err != nil {
		t.Fatalf("alice's key as alice: %v", err)
	}
	me.waitFor("Ctrl-] for the menu")
}

func TestSSHWatchOnlyByLevel(t *testing.T) {
	b := newBench(t)
	// watcher has no grant, so the board's default (view) applies.
	v, err := b.login("watcher+board/uart0", viewerTok)
	if err != nil {
		t.Fatal(err)
	}
	v.waitFor("watch only")
	if strings.Contains(v.text(), "Ctrl-] for the menu") {
		t.Fatal("a viewer was offered the menu")
	}
	v.send("reboot\r")
	v.waitFor("can only watch")
	time.Sleep(50 * time.Millisecond)
	if got := b.port.Written(); got != "" {
		t.Fatalf("the device received %q from a viewer", got)
	}
	if c := b.tg.Control(); c.Holder != nil {
		t.Fatalf("a viewer took control: %+v", c)
	}
}

func TestSSHHiddenBoard(t *testing.T) {
	b := newBench(t)
	u, err := b.login("alice+vault", alicePW)
	if err != nil {
		t.Fatal(err)
	}
	u.waitFor(`unknown device "vault"`)
	u.waitFor("<user>+<device>@<bench-pc>")
	<-u.done
	if strings.Contains(u.text(), "devices: board, vault") {
		t.Fatalf("a hidden board is listed: %q", u.text())
	}
	if err := u.session.Wait(); err == nil {
		t.Fatal("a hidden board should exit with an error status")
	}
}

func TestSSHAdminSeesEverything(t *testing.T) {
	b := newBench(t)
	r, err := b.login("root+vault", rootPW)
	if err != nil {
		t.Fatal(err)
	}
	// The admin flag travels from the login into the session.
	r.waitFor("[benchhub] vault · uart0")
	r.waitFor("Ctrl-] for the menu")
}

// Forwarding needs a person who may operate the board.
func TestSSHForwardNeedsOperate(t *testing.T) {
	b := newBench(t)
	dial := func(login, secret string) error {
		client, err := ssh.Dial("tcp", b.addr, &ssh.ClientConfig{
			User: login, Auth: []ssh.AuthMethod{ssh.Password(secret)},
			HostKeyCallback: ssh.InsecureIgnoreHostKey(), Timeout: 5 * time.Second,
		})
		if err != nil {
			t.Fatalf("login %q: %v", login, err)
		}
		defer client.Close()
		c, err := client.Dial("tcp", "gdb:1")
		if err == nil {
			_ = c.Close()
		}
		return err
	}
	if err := dial("bob+board", bobTok); err == nil || !strings.Contains(err.Error(), target.ErrForbidden.Error()) {
		t.Fatalf("a viewer may forward: %v", err)
	}
	if err := dial("claude+board", agentTok); err == nil || !strings.Contains(err.Error(), target.ErrForbidden.Error()) {
		t.Fatalf("an agent may forward: %v", err)
	}
	if err := dial("alice+vault", alicePW); err == nil || !strings.Contains(err.Error(), "unknown device") {
		t.Fatalf("a hidden board may be forwarded to: %v", err)
	}
	// An operator gets past the checks and meets the board's missing probe.
	if err := dial("alice+board", alicePW); err == nil || strings.Contains(err.Error(), target.ErrForbidden.Error()) {
		t.Fatalf("an operator was refused as forbidden: %v", err)
	}
}

// An open SSH session does not keep rights its user has lost: a demoted
// administrator may only watch a board without a grant, and a removed
// user's session ends.
func TestSSHSessionFollowsUserChanges(t *testing.T) {
	b := newBench(t)
	r, err := b.login("root+board", rootPW)
	if err != nil {
		t.Fatal(err)
	}
	r.waitFor("Ctrl-] for the menu")
	r.waitFor("ready")

	b.auth.SetUsers([]auth.User{{Name: "root", Kind: target.KindHuman, PasswordHash: hashed(t, rootPW)}})
	r.send("reboot\r")
	r.waitFor("can only watch")
	r.send("\x1dt")
	r.waitFor("you may only watch this device")
	time.Sleep(50 * time.Millisecond)
	if got := b.port.Written(); got != "" {
		t.Fatalf("the device received %q from a demoted administrator", got)
	}
	if c := b.tg.Control(); c.Holder != nil {
		t.Fatalf("a demoted administrator took control: %+v", c)
	}

	b.auth.SetUsers(nil)
	r.waitFor("your user was removed")
	select {
	case <-r.done:
	case <-time.After(3 * time.Second):
		t.Fatal("the session of a removed user did not end")
	}
}

// A console the user may not watch cannot be attached to, though the
// board is visible because of another console.
func TestSSHConsoleNeedsView(t *testing.T) {
	b := newBench(t)
	u, err := b.login("bob+duo/uart", bobTok)
	if err != nil {
		t.Fatal(err)
	}
	u.waitFor(`you may not watch console "uart"`)
	<-u.done
	if err := u.session.Wait(); err == nil {
		t.Fatal("a console the user may not watch should exit with an error status")
	}
	s, err := b.login("bob+duo/shell", bobTok)
	if err != nil {
		t.Fatal(err)
	}
	s.waitFor("[benchhub] duo · shell · Ctrl-] for the menu")
}

// flood makes the board's uart0 print without pause until the test ends:
// for the first d, far more than an SSH channel's window, then a line
// every millisecond.
func (b *bench) flood(d time.Duration) {
	b.t.Helper()
	c, _ := b.tg.Console("uart0")
	ring := c.Ring()
	chunk := []byte(strings.Repeat(strings.Repeat("y", 62)+"\r\n", 512))
	line := []byte(strings.Repeat("z", 62) + "\r\n")
	stop := make(chan struct{})
	done := make(chan struct{})
	go func() {
		defer close(done)
		calm := time.Now().Add(d)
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

// A session that is busy sending output still ends at once when its user
// is removed or may no longer watch the console: the change must not be
// lost while the session is sending.
func TestBusySSHSessionFollowsUserChanges(t *testing.T) {
	watcher := auth.User{Name: "watcher", Kind: target.KindHuman, Token: viewerTok}
	for name, change := range map[string]func(b *bench){
		"removed": func(b *bench) { b.auth.SetUsers(nil) },
		"loses view": func(b *bench) {
			b.tg.SetAccess(target.Access{Default: target.LevelNone})
			b.auth.SetUsers([]auth.User{watcher})
		},
	} {
		t.Run(name, func(t *testing.T) {
			b := newBench(t)
			client, err := ssh.Dial("tcp", b.addr, &ssh.ClientConfig{
				User: "board", Auth: []ssh.AuthMethod{ssh.Password(viewerTok)},
				HostKeyCallback: ssh.InsecureIgnoreHostKey(), Timeout: 5 * time.Second,
			})
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { _ = client.Close() })
			s, err := client.NewSession()
			if err != nil {
				t.Fatal(err)
			}
			if err := s.RequestPty("xterm", 40, 120, ssh.TerminalModes{}); err != nil {
				t.Fatal(err)
			}
			// An open stdin keeps the session going.
			_, _ = s.StdinPipe()
			stdout, _ := s.StdoutPipe()
			if err := s.Shell(); err != nil {
				t.Fatal(err)
			}
			// Nothing is read until the flood is over, so the session is
			// stuck sending when the change happens.
			b.flood(500 * time.Millisecond)
			time.Sleep(400 * time.Millisecond)
			change(b)
			time.Sleep(200 * time.Millisecond)
			ended := make(chan struct{})
			go func() {
				defer close(ended)
				_, _ = io.Copy(io.Discard, stdout)
			}()
			select {
			case <-ended:
			case <-time.After(3 * time.Second):
				t.Fatal("the session was still open after 3s")
			}
		})
	}
}

// A session opened with a token ends when the token is replaced, for
// example by "New token": whoever had the old one must lose the user's
// rights, which may have grown with the change. A session opened with the
// user's password goes on.
func TestSSHSessionEndsWhenItsTokenIsReplaced(t *testing.T) {
	b := newBench(t)
	byToken, err := b.login("alice+board", aliceTok)
	if err != nil {
		t.Fatal(err)
	}
	byPassword, err := b.login("alice+board", alicePW)
	if err != nil {
		t.Fatal(err)
	}
	byToken.waitFor("ready")
	byPassword.waitFor("ready")

	b.auth.SetUsers([]auth.User{{Name: "alice", Kind: target.KindHuman, Admin: true, Token: "alice-token-replaced-0123", PasswordHash: hashed(t, alicePW)}})
	byToken.waitFor("the token you logged in with was replaced")
	select {
	case <-byToken.done:
	case <-time.After(3 * time.Second):
		t.Fatal("the session of the old token did not end")
	}
	byPassword.send("ls\r")
	deadline := time.Now().Add(3 * time.Second)
	for !strings.Contains(b.port.Written(), "ls") {
		if time.Now().After(deadline) {
			t.Fatalf("the password session stopped working: %q", byPassword.text())
		}
		time.Sleep(10 * time.Millisecond)
	}
	if _, err := b.login("alice+board", aliceTok); err == nil {
		t.Fatal("the old token still logs in")
	}
}

// A user whose name was once removed and given again is a later user of
// that name; an SSH session of theirs works like anyone's.
func TestSSHSessionOfAReusedName(t *testing.T) {
	b := newBench(t)
	b.auth.SetUsers([]auth.User{{Name: "root", Kind: target.KindHuman, Admin: true, PasswordHash: hashed(t, rootPW)}})
	b.auth.SetUsers([]auth.User{
		{Name: "root", Kind: target.KindHuman, Admin: true, PasswordHash: hashed(t, rootPW)},
		{Name: "alice", Kind: target.KindHuman, Token: aliceTok},
	})
	r, err := b.login("alice+board", aliceTok)
	if err != nil {
		t.Fatal(err)
	}
	r.waitFor("ready")
	r.send("ls\r")
	deadline := time.Now().Add(3 * time.Second)
	for !strings.Contains(b.port.Written(), "ls") {
		if time.Now().After(deadline) {
			t.Fatalf("the session of a reused name: %q", r.text())
		}
		time.Sleep(10 * time.Millisecond)
	}
}
