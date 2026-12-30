// Package fakessh runs an in-process SSH server with a tiny shell, standing
// in for a board's SSH login in tests and demos.
package fakessh

import (
	"bytes"
	"crypto/ed25519"
	"crypto/rand"
	"errors"
	"fmt"
	"io"
	"net"
	"os/exec"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"golang.org/x/crypto/ssh"
)

// Prompt is the shell prompt of the fake board.
const Prompt = "root@sshdev:~# "

// Server is a running fake SSH server.
type Server struct {
	// Addr is host:port to dial.
	Addr string
	// Fingerprint is the host key fingerprint ("SHA256:...").
	Fingerprint string

	ln       net.Listener
	config   *ssh.ServerConfig
	execDir  string
	delay    time.Duration
	breaks   atomic.Int32
	sessions atomic.Int32
	execs    atomic.Int32
	// passwords counts the passwords clients sent, right or wrong.
	passwords atomic.Int32
	mu        sync.Mutex
	conns     []net.Conn
	closed    bool
}

// Start listens on a random localhost port and accepts user/password.
func Start(user, password string) (*Server, error) {
	return StartWith(Options{User: user, Password: password})
}

// StartWithKey is Start with a given host key, to simulate a reinstalled
// board (new key) or the same board coming back (same key).
func StartWithKey(user, password string, hostKey ssh.Signer) (*Server, error) {
	return StartWith(Options{User: user, Password: password, HostKey: hostKey})
}

// Options says how a fake board lets people in, and which algorithms its
// SSH server speaks.
type Options struct {
	// User and Password are the login.
	User, Password string
	// NoPassword turns password logins off, as on a board that takes only
	// keys.
	NoPassword bool
	// Keys are the public keys the board accepts for User, as in its
	// authorized_keys.
	Keys []ssh.PublicKey
	// HostKey is the server's key; nil means a new one. MoreHostKeys are
	// other keys it has, as a stock OpenSSH has an RSA, an ECDSA and an
	// Ed25519 key; the client's preference picks the one it sends.
	HostKey      ssh.Signer
	MoreHostKeys []ssh.Signer
	// KeyExchanges, Ciphers and MACs, when set, are the only algorithms
	// the server speaks, like an old server's.
	KeyExchanges, Ciphers, MACs []string
	// ExecDir, when set, makes the board run commands sent to it (exec
	// requests, as `ssh board cmd` sends) with this machine's sh, in that
	// directory. Without it the board refuses them. Only tests set it: it
	// is a real shell on the machine running them.
	ExecDir string
	// LoginDelay is how long the shell takes to print its banner and its
	// first prompt after the session has begun.
	LoginDelay time.Duration
}

// StartWith listens on a random localhost port for logins as o says.
func StartWith(o Options) (*Server, error) {
	hostKey := o.HostKey
	if hostKey == nil {
		_, key, err := ed25519.GenerateKey(rand.Reader)
		if err != nil {
			return nil, err
		}
		if hostKey, err = ssh.NewSignerFromKey(key); err != nil {
			return nil, err
		}
	}
	cfg := &ssh.ServerConfig{
		Config: ssh.Config{KeyExchanges: o.KeyExchanges, Ciphers: o.Ciphers, MACs: o.MACs},
	}
	s := &Server{config: cfg, execDir: o.ExecDir, delay: o.LoginDelay}
	if !o.NoPassword {
		cfg.PasswordCallback = func(c ssh.ConnMetadata, pw []byte) (*ssh.Permissions, error) {
			s.passwords.Add(1)
			if c.User() == o.User && string(pw) == o.Password {
				return nil, nil
			}
			return nil, fmt.Errorf("access denied")
		}
	}
	if len(o.Keys) > 0 {
		cfg.PublicKeyCallback = func(c ssh.ConnMetadata, key ssh.PublicKey) (*ssh.Permissions, error) {
			for _, k := range o.Keys {
				if c.User() == o.User && bytes.Equal(k.Marshal(), key.Marshal()) {
					return nil, nil
				}
			}
			return nil, fmt.Errorf("unknown key")
		}
	}
	cfg.AddHostKey(hostKey)
	for _, k := range o.MoreHostKeys {
		cfg.AddHostKey(k)
	}
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		return nil, err
	}
	s.Addr, s.Fingerprint, s.ln = ln.Addr().String(), ssh.FingerprintSHA256(hostKey.PublicKey()), ln
	go s.accept()
	return s, nil
}

// Breaks reports how many break requests arrived.
func (s *Server) Breaks() int { return int(s.breaks.Load()) }

// Passwords reports how many passwords clients sent, right or wrong.
func (s *Server) Passwords() int { return int(s.passwords.Load()) }

// Sessions reports how many shells were started.
func (s *Server) Sessions() int { return int(s.sessions.Load()) }

// Execs reports how many commands were run (see Options.ExecDir).
func (s *Server) Execs() int { return int(s.execs.Load()) }

// DropAll cuts every connection, like a board that rebooted.
func (s *Server) DropAll() {
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, c := range s.conns {
		_ = c.Close()
	}
	s.conns = nil
}

// Close stops the server.
func (s *Server) Close() {
	s.mu.Lock()
	s.closed = true
	s.mu.Unlock()
	_ = s.ln.Close()
	s.DropAll()
}

func (s *Server) accept() {
	for {
		c, err := s.ln.Accept()
		if err != nil {
			return
		}
		s.mu.Lock()
		if s.closed {
			s.mu.Unlock()
			_ = c.Close()
			return
		}
		s.conns = append(s.conns, c)
		s.mu.Unlock()
		go s.serve(c)
	}
}

func (s *Server) serve(c net.Conn) {
	conn, chans, reqs, err := ssh.NewServerConn(c, s.config)
	if err != nil {
		_ = c.Close()
		return
	}
	defer conn.Close()
	go ssh.DiscardRequests(reqs)
	for nc := range chans {
		if nc.ChannelType() != "session" {
			_ = nc.Reject(ssh.UnknownChannelType, "only sessions")
			continue
		}
		ch, requests, err := nc.Accept()
		if err != nil {
			continue
		}
		go s.session(ch, requests)
	}
}

func (s *Server) session(ch ssh.Channel, requests <-chan *ssh.Request) {
	defer ch.Close()
	started := false
	tty := &tty{ch: ch}
	for req := range requests {
		switch req.Type {
		case "pty-req":
			var p struct {
				Term                      string
				Cols, Rows, Width, Height uint32
				Modes                     string
			}
			_ = req.Reply(ssh.Unmarshal(req.Payload, &p) == nil, nil)
			tty.resize(int(p.Cols), int(p.Rows))
		case "window-change":
			var p struct{ Cols, Rows, Width, Height uint32 }
			if ssh.Unmarshal(req.Payload, &p) == nil {
				tty.resize(int(p.Cols), int(p.Rows))
			}
		case "env":
			_ = req.Reply(true, nil)
		case "break":
			s.breaks.Add(1)
			_ = req.Reply(true, nil)
			_, _ = io.WriteString(ch, "^Break\r\n"+Prompt)
		case "shell":
			_ = req.Reply(true, nil)
			if !started {
				started = true
				s.sessions.Add(1)
				go func() {
					time.Sleep(s.delay)
					tty.shell()
					_ = ch.Close()
				}()
			}
		case "exec":
			var p struct{ Command string }
			if s.execDir == "" || started || ssh.Unmarshal(req.Payload, &p) != nil {
				_ = req.Reply(false, nil)
				continue
			}
			_ = req.Reply(true, nil)
			started = true
			s.execs.Add(1)
			go func() {
				status := s.run(ch, p.Command)
				_, _ = ch.SendRequest("exit-status", false, ssh.Marshal(struct{ Status uint32 }{status}))
				_ = ch.Close()
			}()
		default:
			_ = req.Reply(false, nil)
		}
	}
}

// run runs one command with sh in the exec directory and returns its exit
// status.
func (s *Server) run(ch ssh.Channel, command string) uint32 {
	cmd := exec.Command("sh", "-c", command)
	cmd.Dir = s.execDir
	cmd.Stdin, cmd.Stdout, cmd.Stderr = ch, ch, ch.Stderr()
	// The client may keep its side open after the command is done.
	cmd.WaitDelay = time.Second
	err := cmd.Run()
	var exit *exec.ExitError
	switch {
	case err == nil:
		return 0
	case errors.As(err, &exit) && exit.ExitCode() > 0:
		return uint32(exit.ExitCode())
	}
	return 255
}

// Screen is what the full-screen program of the fake board draws in a
// terminal of that size.
func Screen(cols, rows int) string { return fmt.Sprintf("\x1b[H\x1b[2Jtop in %dx%d", cols, rows) }

// tty is the pseudo terminal of one login.
type tty struct {
	ch ssh.Channel

	mu         sync.Mutex
	cols, rows int
	// top is set while the full-screen program runs.
	top bool
}

// resize changes the terminal's size. A full-screen program draws itself
// afresh then, also when the size is the one it had, as real ones do.
func (t *tty) resize(cols, rows int) {
	t.mu.Lock()
	defer t.mu.Unlock()
	t.cols, t.rows = cols, rows
	if t.top {
		_, _ = io.WriteString(t.ch, Screen(cols, rows))
	}
}

// full starts or ends the full-screen program, which has the alternate
// screen, the mouse and no cursor, as top and tmux do.
func (t *tty) full(on bool) {
	t.mu.Lock()
	defer t.mu.Unlock()
	t.top = on
	if on {
		_, _ = io.WriteString(t.ch, "\x1b[?1049h\x1b[?1000;1006h\x1b[?25l"+Screen(t.cols, t.rows))
		return
	}
	_, _ = io.WriteString(t.ch, "\x1b[?25h\x1b[?1000;1006l\x1b[?1049l")
}

func (t *tty) size() string {
	t.mu.Lock()
	defer t.mu.Unlock()
	return fmt.Sprintf("%d %d", t.rows, t.cols)
}

// shell echoes input and answers a few commands, like a busybox login.
// "stty size" tells the terminal's size and "top" is a full-screen program
// that q ends.
func (t *tty) shell() {
	ch := t.ch
	_, _ = io.WriteString(ch, "\r\nBusyBox v1.36.1 (fake ssh) built-in shell (ash)\r\n\r\n"+Prompt)
	var line []byte
	buf := make([]byte, 256)
	for {
		n, err := ch.Read(buf)
		if err != nil {
			return
		}
		for _, b := range buf[:n] {
			if t.top { // only this goroutine changes it
				if b == 'q' {
					t.full(false)
					_, _ = io.WriteString(ch, Prompt)
				}
				continue
			}
			switch b {
			case '\r', '\n':
				cmd := strings.TrimSpace(string(line))
				line = line[:0]
				_, _ = io.WriteString(ch, "\r\n")
				switch cmd {
				case "exit":
					return
				case "top":
					t.full(true)
				case "stty size":
					_, _ = io.WriteString(ch, t.size()+"\r\n"+Prompt)
				default:
					_, _ = io.WriteString(ch, answer(cmd)+Prompt)
				}
			case 0x03:
				line = line[:0]
				_, _ = io.WriteString(ch, "^C\r\n"+Prompt)
			case 0x7f, 0x08:
				if len(line) > 0 {
					line = line[:len(line)-1]
					_, _ = io.WriteString(ch, "\b \b")
				}
			default:
				line = append(line, b)
				_, _ = ch.Write([]byte{b})
			}
		}
	}
}

func answer(cmd string) string {
	switch {
	case cmd == "":
		return ""
	case cmd == "uname -a":
		return "Linux sshdev 6.1.0 #1 SMP aarch64 GNU/Linux\r\n"
	case strings.HasPrefix(cmd, "printf "):
		return strings.TrimPrefix(cmd, "printf ")
	case strings.HasPrefix(cmd, "echo "):
		return strings.TrimPrefix(cmd, "echo ") + "\r\n"
	}
	return "-sh: " + cmd + ": not found\r\n"
}
