// Package sshserver lets people use their own terminal (OpenSSH, PuTTY) on
// benchhub's consoles: "ssh -p 7322 <device>@<bench-pc>" attaches to the
// device's console with the same control rules as the browser.
//
// The login name is "<device>" or "<device>/<console>". The hub's owner
// logs in with the password or one of the owner's public keys; the owner
// or an agent may also use a token as the password. Then they may do the
// same as over HTTP.
// Ctrl-] opens a small menu: then t takes this console, w the whole board,
// r releases, b sends a break, q quits.
package sshserver

import (
	"bytes"
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"encoding/pem"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"sort"
	"strings"
	"sync"
	"time"

	"golang.org/x/crypto/ssh"

	"github.com/lyx10101010/embedded-benchhub/internal/api"
	"github.com/lyx10101010/embedded-benchhub/internal/auth"
	"github.com/lyx10101010/embedded-benchhub/internal/stream"
	"github.com/lyx10101010/embedded-benchhub/internal/target"
)

// MenuKey is Ctrl-], the key that opens the menu (as in telnet).
const MenuKey = 0x1d

// replayBytes is how much recent output a new session receives.
const replayBytes = 16 << 10

// Server serves consoles over SSH.
type Server struct {
	Registry *target.Registry
	Auth     *auth.Auth
	HostKey  ssh.Signer
	Logger   *slog.Logger
	Version  string
	// PublicKey, when set, lets the owner log in with a public key instead
	// of a password. It returns the owner when the key is one of the
	// owner's.
	PublicKey func(ssh.PublicKey) (auth.Principal, bool)
}

// LoadOrCreateHostKey reads an ed25519 host key from path, creating it with
// private permissions on first use.
func LoadOrCreateHostKey(path string) (ssh.Signer, error) {
	if data, err := os.ReadFile(path); err == nil {
		return ssh.ParsePrivateKey(data)
	} else if !errors.Is(err, os.ErrNotExist) {
		return nil, err
	}
	_, key, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		return nil, err
	}
	block, err := ssh.MarshalPrivateKey(key, "benchhub host key")
	if err != nil {
		return nil, err
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return nil, err
	}
	if err := os.WriteFile(path, pem.EncodeToMemory(block), 0o600); err != nil {
		return nil, err
	}
	return ssh.NewSignerFromKey(key)
}

// errWrongLogin is the one answer to a refused password or token.
var errWrongLogin = errors.New("wrong password or token")

func (s *Server) config() *ssh.ServerConfig {
	// The principal travels whole: rebuilt from its name, it would lose
	// which agent and which token the session was opened with
	// (auth.Auth.Current).
	perms := func(p auth.Principal) *ssh.Permissions {
		return &ssh.Permissions{ExtraData: map[any]any{principalKey{}: p}}
	}
	cfg := &ssh.ServerConfig{
		PasswordCallback: func(c ssh.ConnMetadata, pw []byte) (*ssh.Permissions, error) {
			secret := string(pw)
			// A browser session is not a password: it would let anyone who
			// saw one in a log or a URL use it for a shell on the hardware.
			// Token never accepts one.
			if p, ok := s.Auth.Token(secret); ok {
				return perms(p), nil
			}
			from, _, _ := net.SplitHostPort(c.RemoteAddr().String())
			// A refusal for too many failures is logged by Auth and fails
			// like a wrong password: an SSH client shows no reason anyway.
			if p, err := s.Auth.Password(from, secret); err == nil {
				return perms(p), nil
			}
			return nil, errWrongLogin
		},
		ServerVersion: "SSH-2.0-benchhub",
	}
	if s.PublicKey != nil {
		cfg.PublicKeyCallback = func(c ssh.ConnMetadata, key ssh.PublicKey) (*ssh.Permissions, error) {
			p, ok := s.PublicKey(key)
			if !ok {
				return nil, errors.New("unknown public key")
			}
			return perms(p), nil
		}
	}
	cfg.AddHostKey(s.HostKey)
	return cfg
}

// Serve accepts connections until ln is closed.
func (s *Server) Serve(ctx context.Context, ln net.Listener) error {
	cfg := s.config()
	go func() {
		<-ctx.Done()
		_ = ln.Close()
	}()
	for {
		c, err := ln.Accept()
		if err != nil {
			if ctx.Err() != nil {
				return nil
			}
			return err
		}
		go s.handleConn(ctx, c, cfg)
	}
}

func (s *Server) handleConn(ctx context.Context, c net.Conn, cfg *ssh.ServerConfig) {
	_ = c.SetDeadline(time.Now().Add(30 * time.Second))
	conn, chans, reqs, err := ssh.NewServerConn(c, cfg)
	if err != nil {
		_ = c.Close()
		return
	}
	_ = c.SetDeadline(time.Time{})
	defer conn.Close()
	// Stopping the server (SSH turned off in Settings) ends the session.
	defer context.AfterFunc(ctx, func() { _ = conn.Close() })()
	go ssh.DiscardRequests(reqs)
	principal, ok := conn.Permissions.ExtraData[principalKey{}].(auth.Principal)
	if !ok {
		return
	}
	device := conn.User()
	if s.Logger != nil {
		// The login name holds no secret; the password never reaches here.
		s.Logger.Info("ssh session", "login", conn.User(), "actor", principal.Actor.String(), "from", c.RemoteAddr().String())
	}
	for nc := range chans {
		if nc.ChannelType() == "direct-tcpip" {
			go s.forward(ctx, nc, device, principal)
			continue
		}
		if nc.ChannelType() != "session" {
			_ = nc.Reject(ssh.UnknownChannelType, "only interactive sessions are supported")
			continue
		}
		ch, requests, err := nc.Accept()
		if err != nil {
			continue
		}
		go s.session(ctx, ch, requests, device, principal)
	}
}

// principalKey is where the login callbacks leave the principal in
// ssh.Permissions.ExtraData.
type principalKey struct{}

// errUserGone ends the session of an agent that was removed.
var errUserGone = errors.New("this agent was removed from the hub")

// errTokenReplaced ends a session opened with a token that was replaced.
var errTokenReplaced = errors.New("the token you logged in with was replaced; log in again")

// errLoginGone ends the owner's session opened with a password that was
// changed since, or with an SSH key that was removed.
var errLoginGone = errors.New("the password or SSH key you logged in with is no longer the owner's; log in again")

// whyGone says why the session of p, whom Current no longer knows, ends.
func (s *Server) whyGone(p auth.Principal) error {
	switch {
	case s.Auth.TokenReplaced(p):
		return errTokenReplaced
	case p.Kind == target.KindHuman:
		return errLoginGone
	}
	return errUserGone
}

// current returns who p is now. A session lives for hours; rights lost
// meanwhile must not live on in it.
func (s *Server) current(p auth.Principal) (target.Actor, bool) {
	now, ok := s.Auth.Current(p)
	return now.Actor, ok
}

// GDBHost is the only destination the server forwards to: the debug probe
// of the device the SSH user names. GDBHost-<core> is one of its cores.
const GDBHost = "gdb"

// gdbCore is the probe core a forward's host names: "" for GDBHost, the
// core for GDBHost-<core>. ok is false for any other host.
func gdbCore(host string) (core string, ok bool) {
	if host == GDBHost {
		return "", true
	}
	core, ok = strings.CutPrefix(host, GDBHost+"-")
	return core, ok && core != ""
}

// forward handles a port forward ("ssh -L"). It is not a way into the
// bench's network: the one destination is the GDB server of the device
// named by the device part of the SSH login, so that a person can attach
// their own debugger from another machine, as who they logged in as.
func (s *Server) forward(ctx context.Context, nc ssh.NewChannel, device string, p auth.Principal) {
	actor, ok := s.current(p)
	if !ok {
		_ = nc.Reject(ssh.Prohibited, s.whyGone(p).Error())
		return
	}
	var dest struct {
		Host       string
		Port       uint32
		OriginHost string
		OriginPort uint32
	}
	err := ssh.Unmarshal(nc.ExtraData(), &dest)
	core, ok := gdbCore(dest.Host)
	if err != nil || !ok {
		_ = nc.Reject(ssh.Prohibited, "benchhub forwards only to a device's debugger: use -L <port>:gdb:1 (or gdb-<core>:1) and log in as <device>")
		return
	}
	name, _, _ := strings.Cut(device, "/")
	t, err := s.Registry.GetFor(actor, name)
	if err != nil || name == "" {
		_ = nc.Reject(ssh.ConnectionFailed, fmt.Sprintf("unknown device %q: log in as <device>", name))
		return
	}
	// Refuse before accepting, so the client's debugger sees a failed
	// connection and not one that closes at once.
	if actor.Kind != target.KindHuman || t.Level(actor, "") < target.LevelOperate {
		_ = nc.Reject(ssh.Prohibited, target.ErrForbidden.Error())
		return
	}
	if _, err := t.Probe(); err != nil {
		_ = nc.Reject(ssh.ConnectionFailed, err.Error())
		return
	}
	if err := t.CheckProbeCore(core); err != nil {
		_ = nc.Reject(ssh.ConnectionFailed, err.Error())
		return
	}
	if !t.Connected() {
		_ = nc.Reject(ssh.ConnectionFailed, target.ErrDisconnected.Error())
		return
	}
	ch, reqs, err := nc.Accept()
	if err != nil {
		return
	}
	go ssh.DiscardRequests(reqs)
	if err := t.ServeDebugger(ctx, actor, core, ch); err != nil && s.Logger != nil {
		s.Logger.Info("a debugger over SSH was turned away", "device", name, "core", core, "actor", actor.String(), "reason", err)
	}
}

// session waits for a shell request, then attaches the channel to the
// console named by the device part of the SSH login ("device" or
// "device/console").
func (s *Server) session(ctx context.Context, ch ssh.Channel, requests <-chan *ssh.Request, device string, p auth.Principal) {
	defer ch.Close()
	started := make(chan struct{})
	win := &window{changed: make(chan struct{}, 1)}
	var once sync.Once
	go func() {
		for req := range requests {
			switch req.Type {
			case "pty-req":
				var p struct {
					Term                      string
					Cols, Rows, Width, Height uint32
					Modes                     string
				}
				if ssh.Unmarshal(req.Payload, &p) == nil {
					win.set(p.Cols, p.Rows)
				}
				_ = req.Reply(true, nil)
			case "window-change":
				var p struct{ Cols, Rows, Width, Height uint32 }
				if ssh.Unmarshal(req.Payload, &p) == nil {
					win.set(p.Cols, p.Rows)
				}
				_ = req.Reply(true, nil)
			case "env":
				_ = req.Reply(true, nil)
			case "shell":
				_ = req.Reply(true, nil)
				once.Do(func() { close(started) })
			case "exec":
				_ = req.Reply(false, nil)
				_, _ = io.WriteString(ch.Stderr(), "benchhub: commands are not supported; log in without a command to get the console\r\n")
				_ = exitStatus(ch, 1)
				_ = ch.Close()
				return
			default:
				_ = req.Reply(false, nil)
			}
		}
	}()
	select {
	case <-started:
	case <-ctx.Done():
		return
	case <-time.After(30 * time.Second):
		return
	}
	code := s.attach(ctx, ch, win, device, p)
	_ = exitStatus(ch, code)
}

// window is the size of the user's terminal as their SSH client tells it.
type window struct {
	mu         sync.Mutex
	cols, rows int
	// joined says that the screen was drawn afresh for it (see resize).
	joined bool
	// changed gets a value when the size changes.
	changed chan struct{}
}

func (w *window) set(cols, rows uint32) {
	w.mu.Lock()
	w.cols, w.rows = int(min(cols, 1<<16)), int(min(rows, 1<<16))
	w.mu.Unlock()
	select {
	case w.changed <- struct{}{}:
	default:
	}
}

// resize gives the console the size of the user's terminal, when theirs
// counts. The first time a program on the whole screen is drawn afresh,
// since the user has only the end of what it printed.
func (w *window) resize(t *target.Target, console string, a target.Actor) {
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.cols == 0 {
		return
	}
	var held *target.HeldError
	if err := t.Resize(a, console, w.cols, w.rows, !w.joined); err == nil || errors.As(err, &held) {
		w.joined = true
	}
}

func exitStatus(ch ssh.Channel, code uint32) error {
	_, err := ch.SendRequest("exit-status", false, ssh.Marshal(struct{ Status uint32 }{code}))
	return err
}

func (s *Server) notice(w io.Writer, format string, args ...any) {
	_, _ = fmt.Fprintf(w, "\r\n\x1b[33m[benchhub] "+format+"\x1b[0m\r\n", args...)
}

// lookup resolves "device" or "device/console" among the devices actor
// may see.
func (s *Server) lookup(device string, actor target.Actor) (*target.Target, *stream.Console, error) {
	tname, cname, _ := strings.Cut(device, "/")
	t, err := s.Registry.GetFor(actor, tname)
	if err != nil {
		var names []string
		for _, v := range s.Registry.Visible(actor) {
			names = append(names, v.Name)
		}
		sort.Strings(names)
		return nil, nil, fmt.Errorf("unknown device %q; devices: %s", tname, strings.Join(names, ", "))
	}
	c, err := t.Console(cname)
	if err != nil {
		return nil, nil, err
	}
	if err := t.MayRead(actor, c.Name()); err != nil {
		return nil, nil, err
	}
	return t, c, nil
}

// queries matches terminal queries in replayed output. Sending them again
// would make the user's terminal answer old questions, and those answers
// would arrive as keystrokes.
var queries = regexp.MustCompile(`\x1b\[(?:[0-9]*n|[>=]?[0-9]*c|\?[0-9;]*\$p)`)

func (s *Server) attach(ctx context.Context, ch ssh.Channel, win *window, device string, p auth.Principal) uint32 {
	// Taken before the user is looked up, so no change after the lookup
	// goes unnoticed. The output loop takes the next one as soon as this
	// one fires, before it looks the user up again: a channel taken
	// anywhere else could be one that a change already replaced.
	users := s.Auth.Changed()
	actor, ok := s.current(p)
	if !ok {
		_, _ = fmt.Fprintf(ch, "benchhub: %v\r\n", s.whyGone(p))
		return 1
	}
	t, console, err := s.lookup(device, actor)
	if err != nil {
		_, _ = fmt.Fprintf(ch, "benchhub: %v\r\nConnect with: ssh -p <port> <device>@<bench-pc>\r\n", err)
		return 1
	}
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()

	var wmu sync.Mutex
	write := func(p []byte) error {
		wmu.Lock()
		defer wmu.Unlock()
		_, err := ch.Write(p)
		return err
	}
	who := "watch only"
	if t.Level(actor, console.Name()) >= target.LevelOperate {
		who = "Ctrl-] for the menu"
	}
	_ = write([]byte(fmt.Sprintf("\x1b[2m[benchhub] %s · %s · %s\x1b[0m\r\n", t.Name, console.Name(), who)))
	if !t.Connected() {
		wmu.Lock()
		s.notice(ch, "%s is disconnected; Ctrl-] then c connects it", t.Name)
		wmu.Unlock()
	}

	ring := console.Ring()
	_, end := ring.Bounds()
	from := max(0, end-replayBytes)
	before := console.ScreenBefore(from)
	history, pos, _ := ring.ReadFrom(from, replayBytes)
	if err := write(append(before, queries.ReplaceAll(history, nil)...)); err != nil {
		return 0
	}

	// Output to the user, and notices when control changes hands. The
	// loop below refreshes actor; who the user is stays the same.
	me := actor
	go func() {
		defer cancel()
		_, lastSeq := latest(t)
		for {
			changed := ring.Changed()
			evs, evCh := t.Events().Since(lastSeq)
			for _, e := range evs {
				lastSeq = e.Seq
				if e.Kind == "control" && e.Actor != nil && !e.Actor.Same(me) && tookFrom(e.Detail, me, console.Name()) {
					wmu.Lock()
					s.notice(ch, "%s took control", displayName(*e.Actor))
					wmu.Unlock()
				}
			}
			for {
				data, next, _ := ring.ReadFrom(pos, 32<<10)
				if len(data) == 0 {
					break
				}
				pos = next
				if write(data) != nil {
					return
				}
			}
			select {
			case <-ctx.Done():
				return
			case <-t.Done():
				wmu.Lock()
				s.notice(ch, "the device was removed or reconfigured; reconnect")
				wmu.Unlock()
				_ = ch.Close()
				return
			case <-users:
				users = s.Auth.Changed()
				now, ok := s.current(p)
				var err error
				if !ok {
					err = s.whyGone(p)
				} else {
					// The level may have changed with the owner or the agents.
					err = t.MayRead(now, console.Name())
				}
				if err != nil {
					wmu.Lock()
					s.notice(ch, "%v", err)
					wmu.Unlock()
					_ = ch.Close()
					return
				}
			case <-win.changed:
				if now, ok := s.current(p); ok {
					win.resize(t, console.Name(), now)
				}
			case <-changed:
			case <-evCh:
			}
		}
	}()

	// Keys from the user.
	buf := make([]byte, 4096)
	menu := false
	var lastDenied time.Time
	for {
		n, err := ch.Read(buf)
		if err != nil || ctx.Err() != nil {
			return 0
		}
		// Every key and menu choice acts as the user is configured now.
		if actor, ok = s.current(p); !ok {
			wmu.Lock()
			s.notice(ch, "%v", s.whyGone(p))
			wmu.Unlock()
			return 1
		}
		data := buf[:n]
		if menu {
			menu = false
			if quit := s.menuChoice(ctx, ch, win, &wmu, t, console.Name(), actor, data[0]); quit {
				return 0
			}
			data = data[1:]
		}
		if i := bytes.IndexByte(data, MenuKey); i >= 0 {
			s.send(ctx, ch, win, &wmu, t, console.Name(), actor, data[:i], &lastDenied)
			menu = true
			wmu.Lock()
			_, _ = io.WriteString(ch, "\r\n\x1b[36m[benchhub] t: take this console · w: take the whole board · r: release · b: break · c: connect · d: disconnect · q: quit · any other key: back\x1b[0m\r\n")
			wmu.Unlock()
			if rest := data[i+1:]; len(rest) > 0 {
				menu = false
				if quit := s.menuChoice(ctx, ch, win, &wmu, t, console.Name(), actor, rest[0]); quit {
					return 0
				}
			}
			continue
		}
		s.send(ctx, ch, win, &wmu, t, console.Name(), actor, data, &lastDenied)
	}
}

// send types data on the console with the browser's rules.
func (s *Server) send(ctx context.Context, ch ssh.Channel, win *window, wmu *sync.Mutex, t *target.Target, console string, actor target.Actor, data []byte, lastDenied *time.Time) {
	if len(data) == 0 {
		return
	}
	report := api.IsTerminalReport(string(data))
	if report {
		if !t.Holds(actor, console) {
			return
		}
	}
	err := t.Write(ctx, actor, console, data, target.WriteOptions{AutoAcquire: true, Quiet: true})
	if err == nil && !report {
		// Whoever types sees the console in their own size.
		win.resize(t, console, actor)
	}
	if err == nil || time.Since(*lastDenied) < 3*time.Second {
		return
	}
	*lastDenied = time.Now()
	wmu.Lock()
	defer wmu.Unlock()
	var held *target.HeldError
	switch {
	case errors.Is(err, target.ErrForbidden):
		s.notice(ch, "this login can only watch")
	case errors.As(err, &held):
		s.notice(ch, "%s has control of %s; your keys are not sent. Ctrl-] then t takes control", held.Holder, held.Resource)
	default:
		s.notice(ch, "%v", err)
	}
}

// menuChoice runs one menu command; it reports whether to quit.
func (s *Server) menuChoice(ctx context.Context, ch ssh.Channel, win *window, wmu *sync.Mutex, t *target.Target, console string, actor target.Actor, key byte) bool {
	wmu.Lock()
	defer wmu.Unlock()
	switch key {
	case 't', 'T':
		if _, err := t.Acquire(actor, []string{console}); err != nil {
			s.notice(ch, "%v", err)
		} else {
			s.notice(ch, "you have control of %s", console)
		}
	case 'w', 'W':
		if _, err := t.Acquire(actor, nil); err != nil {
			s.notice(ch, "%v", err)
		} else {
			s.notice(ch, "you have control of the whole board")
		}
	case 'r', 'R':
		// Everything the user holds on the board, not only this console:
		// the menu's way of handing the bench to an AI agent.
		t.Release(actor, nil)
		s.notice(ch, "control released; an AI agent can take it now")
	case 'b', 'B':
		if err := t.Break(ctx, actor, console, 250*time.Millisecond); err != nil {
			s.notice(ch, "%v", err)
		} else {
			s.notice(ch, "break sent")
		}
	case 'c', 'C':
		if err := t.Connect(ctx, actor, false); err != nil {
			s.notice(ch, "%v", err)
		} else {
			s.notice(ch, "connected")
		}
	case 'd', 'D':
		if err := t.Disconnect(ctx, actor); err != nil {
			s.notice(ch, "%v", err)
		} else {
			s.notice(ch, "disconnected; Ctrl-] then c connects again")
		}
	case 'q', 'Q':
		s.notice(ch, "bye")
		return true
	case MenuKey:
		// Ctrl-] twice sends a literal Ctrl-].
		wmu.Unlock()
		var last time.Time
		s.send(ctx, ch, win, wmu, t, console, actor, []byte{MenuKey}, &last)
		wmu.Lock()
	}
	return false
}

func latest(t *target.Target) (target.Event, int64) {
	evs, _ := t.Events().Since(0)
	if len(evs) == 0 {
		return target.Event{}, 0
	}
	e := evs[len(evs)-1]
	return e, e.Seq
}

// tookFrom reports whether a control event's detail, "took control of
// <what> from <holders>", says console or the whole board was taken from
// me.
func tookFrom(detail string, me target.Actor, console string) bool {
	rest, ok := strings.CutPrefix(detail, "took control of ")
	if !ok {
		return false
	}
	i := strings.LastIndex(rest, " from ")
	if i < 0 {
		return false
	}
	what, from := rest[:i], rest[i+len(" from "):]
	if !slices.Contains(strings.Split(from, ", "), me.String()) {
		return false
	}
	return what == "the whole board" || slices.Contains(strings.Split(what, ", "), console)
}

// displayName is a's name as a notice shows it: with the hub of a caller
// of another hub.
func displayName(a target.Actor) string {
	if a.Origin != "" {
		return a.Name + "@" + a.Origin
	}
	return a.Name
}
