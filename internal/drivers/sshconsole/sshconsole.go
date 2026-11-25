// Package sshconsole is the console driver for shells reached over SSH: a
// board's Linux login over the network instead of its UART.
//
// The session gets a pseudo terminal and an interactive shell, so the byte
// stream looks like a serial console: prompts, echo and escape sequences.
package sshconsole

import (
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"strings"
	"sync"
	"time"

	"golang.org/x/crypto/ssh"

	"github.com/lyx10101010/embedded-benchhub/internal/stream"
)

// Config describes how to reach the shell.
type Config struct {
	// Address is host or host:port (default port 22).
	Address string
	User    string
	// Password and/or KeyFile (a private key file on the bench machine).
	Password string
	KeyFile  string
	// HostKey pins the server's key as "SHA256:..." (ssh-keygen -l format).
	// Empty means trust the first key seen and report it through OnHostKey.
	HostKey string
	// OnHostKey is called with the fingerprint the first time a key is
	// accepted without a pin, so the caller can save it.
	OnHostKey func(fingerprint string)
	// Term, Cols and Rows describe the pseudo terminal (defaults xterm,
	// 160x48).
	Term       string
	Cols, Rows int
	// DialTimeout bounds connecting and logging in (default 10s).
	DialTimeout time.Duration
	// KeepAlive is the interval of keep-alive requests that detect a dead
	// connection, for example a board that rebooted (default 15s).
	KeepAlive time.Duration
}

// ErrHostKeyMismatch means the server presented a different key than the
// one pinned for it.
var ErrHostKeyMismatch = errors.New("host key mismatch")

// Normalize fills in defaults and validates cfg.
func (c *Config) Normalize() error {
	c.Address = strings.TrimSpace(c.Address)
	if c.Address == "" {
		return errors.New("ssh: address is required")
	}
	if _, _, err := net.SplitHostPort(c.Address); err != nil {
		c.Address = net.JoinHostPort(strings.Trim(c.Address, "[]"), "22")
	}
	if c.User == "" {
		return errors.New("ssh: user is required")
	}
	if c.Term == "" {
		c.Term = "xterm"
	}
	if c.Cols <= 0 {
		c.Cols = 160
	}
	if c.Rows <= 0 {
		c.Rows = 48
	}
	if c.DialTimeout <= 0 {
		c.DialTimeout = 10 * time.Second
	}
	if c.KeepAlive <= 0 {
		c.KeepAlive = 15 * time.Second
	}
	return nil
}

// Opener returns a function that opens a new shell session for each call.
func Opener(cfg Config) (stream.Opener, error) {
	if err := cfg.Normalize(); err != nil {
		return nil, err
	}
	// The pin learned on first use is kept here, so reconnects in the same
	// run already require it.
	var (
		mu     sync.Mutex
		pinned = cfg.HostKey
	)
	hostKey := func(_ string, _ net.Addr, key ssh.PublicKey) error {
		fp := ssh.FingerprintSHA256(key)
		mu.Lock()
		defer mu.Unlock()
		switch {
		case pinned == "":
			pinned = fp
			if cfg.OnHostKey != nil {
				go cfg.OnHostKey(fp)
			}
			return nil
		case pinned != fp:
			return fmt.Errorf("%w: expected %s, server sent %s; if the board was reinstalled, clear the saved host key", ErrHostKeyMismatch, pinned, fp)
		}
		return nil
	}
	return func() (stream.Port, error) {
		auth, err := authMethods(cfg)
		if err != nil {
			return nil, err
		}
		client, err := ssh.Dial("tcp", cfg.Address, &ssh.ClientConfig{
			User:            cfg.User,
			Auth:            auth,
			HostKeyCallback: hostKey,
			Timeout:         cfg.DialTimeout,
		})
		if err != nil {
			return nil, fmt.Errorf("ssh %s@%s: %w", cfg.User, cfg.Address, err)
		}
		p, err := startShell(client, cfg)
		if err != nil {
			_ = client.Close()
			return nil, err
		}
		return p, nil
	}, nil
}

func authMethods(cfg Config) ([]ssh.AuthMethod, error) {
	var methods []ssh.AuthMethod
	if cfg.KeyFile != "" {
		pem, err := os.ReadFile(cfg.KeyFile)
		if err != nil {
			return nil, fmt.Errorf("ssh key file: %w", err)
		}
		var signer ssh.Signer
		if cfg.Password != "" {
			// The password may also unlock an encrypted key.
			signer, err = ssh.ParsePrivateKeyWithPassphrase(pem, []byte(cfg.Password))
			if err != nil {
				signer, err = ssh.ParsePrivateKey(pem)
			}
		} else {
			signer, err = ssh.ParsePrivateKey(pem)
		}
		if err != nil {
			return nil, fmt.Errorf("ssh key file %s: %w", cfg.KeyFile, err)
		}
		methods = append(methods, ssh.PublicKeys(signer))
	}
	// With neither a password nor a key, log in the way a board without a
	// password allows: the "none" method (tried first by the ssh package),
	// then an empty password.
	if cfg.Password != "" || cfg.KeyFile == "" {
		pw := cfg.Password
		methods = append(methods,
			ssh.Password(pw),
			// Some embedded servers only offer keyboard-interactive.
			ssh.KeyboardInteractive(func(_, _ string, questions []string, _ []bool) ([]string, error) {
				answers := make([]string, len(questions))
				for i := range answers {
					answers[i] = pw
				}
				return answers, nil
			}),
		)
	}
	return methods, nil
}

// port is one shell session; it implements stream.Port and stream.Breaker.
type port struct {
	client  *ssh.Client
	session *ssh.Session
	stdin   io.WriteCloser
	stdout  io.Reader
	done    chan struct{}
	once    sync.Once
}

func startShell(client *ssh.Client, cfg Config) (*port, error) {
	session, err := client.NewSession()
	if err != nil {
		return nil, fmt.Errorf("ssh session: %w", err)
	}
	modes := ssh.TerminalModes{ssh.ECHO: 1, ssh.TTY_OP_ISPEED: 115200, ssh.TTY_OP_OSPEED: 115200}
	if err := session.RequestPty(cfg.Term, cfg.Rows, cfg.Cols, modes); err != nil {
		_ = session.Close()
		return nil, fmt.Errorf("ssh pty: %w", err)
	}
	stdin, err := session.StdinPipe()
	if err != nil {
		_ = session.Close()
		return nil, err
	}
	stdout, err := session.StdoutPipe()
	if err != nil {
		_ = session.Close()
		return nil, err
	}
	// With a pseudo terminal stderr is merged by the server; drain it anyway.
	session.Stderr = io.Discard
	if err := session.Shell(); err != nil {
		_ = session.Close()
		return nil, fmt.Errorf("ssh shell: %w", err)
	}
	p := &port{client: client, session: session, stdin: stdin, stdout: stdout, done: make(chan struct{})}
	go p.keepAlive(cfg.KeepAlive)
	return p, nil
}

// keepAlive closes the connection when the server stops answering, so the
// console notices a rebooted or unplugged board and reconnects.
func (p *port) keepAlive(every time.Duration) {
	t := time.NewTicker(every)
	defer t.Stop()
	for {
		select {
		case <-p.done:
			return
		case <-t.C:
			res := make(chan error, 1)
			go func() {
				_, _, err := p.client.SendRequest("keepalive@openssh.com", true, nil)
				res <- err
			}()
			select {
			case err := <-res:
				if err != nil {
					_ = p.Close()
					return
				}
			case <-time.After(every):
				_ = p.Close()
				return
			case <-p.done:
				return
			}
		}
	}
}

func (p *port) Read(b []byte) (int, error) {
	n, err := p.stdout.Read(b)
	if errors.Is(err, io.EOF) {
		return n, errors.New("ssh session ended")
	}
	return n, err
}

func (p *port) Write(b []byte) (int, error) { return p.stdin.Write(b) }

func (p *port) Close() error {
	p.once.Do(func() {
		close(p.done)
		_ = p.session.Close()
		_ = p.client.Close()
	})
	return nil
}

// Break sends an SSH break request (RFC 4335); the server turns it into a
// break on its terminal, much like a serial break.
func (p *port) Break(d time.Duration) error {
	ms := uint32(d / time.Millisecond)
	ok, err := p.session.SendRequest("break", true, ssh.Marshal(struct{ Ms uint32 }{ms}))
	if err != nil {
		return err
	}
	if !ok {
		return stream.ErrUnsupported
	}
	return nil
}
