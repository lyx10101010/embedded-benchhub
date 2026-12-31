// Package sshconsole is the console driver for shells reached over SSH: a
// board's Linux login over the network instead of its UART.
//
// The session gets a pseudo terminal and an interactive shell, so the byte
// stream looks like a serial console: prompts, echo and escape sequences.
package sshconsole

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"time"

	"golang.org/x/crypto/ssh"
	"golang.org/x/crypto/ssh/agent"

	"github.com/lyx10101010/embedded-benchhub/internal/stream"
)

// Config describes how to reach the shell.
type Config struct {
	// Address is host or host:port (default port 22).
	Address string
	User    string
	// Password and/or KeyFile (a private key file on the bench machine).
	// Without a key file, the bench machine's own keys are offered too, as
	// ssh offers them: those of its SSH agent and its ~/.ssh/id_ed25519,
	// id_ecdsa and id_rsa.
	Password string
	KeyFile  string
	// HostKey pins the server's key as "SHA256:..." (ssh-keygen -l format).
	// Empty means trust the first key seen and report it through OnHostKey.
	HostKey string
	// OnHostKey is called with the fingerprint the first time a key is
	// accepted without a pin, so the caller can save it.
	OnHostKey func(fingerprint string)
	// Term, Cols and Rows describe the pseudo terminal (defaults xterm,
	// stream.DefaultCols and stream.DefaultRows).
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
		c.Cols = stream.DefaultCols
	}
	if c.Rows <= 0 {
		c.Rows = stream.DefaultRows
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
			return fmt.Errorf("%w: expected %s, server sent %s; another device may have this address now; clear the saved host key only if the board was reinstalled", ErrHostKeyMismatch, pinned, fp)
		}
		return nil
	}
	return func() (stream.Port, error) {
		lg, err := newLogin(cfg)
		if err != nil {
			return nil, err
		}
		defer lg.close()
		var offered, tried []string
		client, err := ssh.Dial("tcp", cfg.Address, &ssh.ClientConfig{
			Config: ssh.Config{
				KeyExchanges: algorithms.KeyExchanges,
				Ciphers:      algorithms.Ciphers,
				MACs:         algorithms.MACs,
			},
			User: cfg.User,
			Auth: lg.methods,
			// Called after every refused attempt, only to learn what the
			// board offers; the ssh package then picks the next method.
			AuthCallback: func(c *ssh.ClientAuthContext) (ssh.AuthMethod, error) {
				offered, tried = c.AllowedMethods, c.TriedMethods
				return nil, nil
			},
			HostKeyCallback: hostKey,
			Timeout:         cfg.DialTimeout,
		})
		if err != nil {
			if why := lg.refused(err, offered, tried); why != nil {
				err = why
			}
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

// algorithms are every key exchange, cipher and MAC the ssh package
// implements, the secure ones first. A board's SSH server, often an old
// dropbear, may offer only ones the package leaves out by default (CBC
// ciphers, 3DES, key exchanges with SHA-1); a newer one agrees on the
// first that both have, which is a secure one. Host key algorithms keep
// the package's default list, which has the old ones (ssh-rsa, ssh-dss)
// already: its order decides which of a board's host keys is sent, and
// another order would make keys pinned by earlier versions mismatch.
var algorithms = func() ssh.Algorithms {
	s, old := ssh.SupportedAlgorithms(), ssh.InsecureAlgorithms()
	return ssh.Algorithms{
		KeyExchanges: slices.Concat(s.KeyExchanges, old.KeyExchanges),
		Ciphers:      slices.Concat(s.Ciphers, old.Ciphers),
		MACs:         slices.Concat(s.MACs, old.MACs),
	}
}()

// ownKeyFiles are the private keys ssh offers without -i, in its order,
// in the ~/.ssh of the user running benchhub.
var ownKeyFiles = []string{"id_ed25519", "id_ecdsa", "id_rsa"}

// login is how one connection attempt logs in: its methods, and what it
// needs to explain a refusal and to clean up.
type login struct {
	cfg     Config
	methods []ssh.AuthMethod
	// own are the bench machine's keys once loaded (loaded says so), and
	// agentConn the SSH agent's connection while its keys may sign.
	own       []ssh.Signer
	loaded    bool
	agentConn io.Closer
}

// newLogin lists the methods for cfg. Without a key file the bench
// machine's own keys are offered too, loaded only if the board asks for a
// key: after a password that is set, which is how the console was told to
// log in, and before the empty password of a console with neither, as ssh
// tries keys first. Servers end a login after a few refusals (OpenSSH
// after six), and every refused key counts.
func newLogin(cfg Config) (*login, error) {
	lg := &login{cfg: cfg}
	methods, err := authMethods(cfg)
	if err != nil {
		return nil, err
	}
	switch {
	case cfg.KeyFile != "":
	case cfg.Password != "":
		methods = append(methods, ssh.PublicKeysCallback(lg.ownSigners))
	default:
		methods = append([]ssh.AuthMethod{ssh.PublicKeysCallback(lg.ownSigners)}, methods...)
	}
	lg.methods = methods
	return lg, nil
}

// ownSigners loads the bench machine's keys: the SSH agent's, then the
// files in ~/.ssh, each key once. Keys that cannot be read, or need a
// passphrase, are left out: a board that takes none of them says so.
func (lg *login) ownSigners() ([]ssh.Signer, error) {
	if lg.loaded {
		return lg.own, nil
	}
	lg.loaded = true
	var signers []ssh.Signer
	seen := func(s ssh.Signer) bool {
		pub := s.PublicKey().Marshal()
		return slices.ContainsFunc(signers, func(o ssh.Signer) bool { return bytes.Equal(o.PublicKey().Marshal(), pub) })
	}
	if conn, err := dialAgent(); err == nil {
		lg.agentConn = conn
		// An agent that hangs, or waits for someone to confirm a key,
		// must not hold the console's connection up for ever.
		if d, ok := conn.(interface{ SetDeadline(time.Time) error }); ok {
			_ = d.SetDeadline(time.Now().Add(lg.cfg.DialTimeout))
		}
		if ss, err := agent.NewClient(conn).Signers(); err == nil {
			signers = append(signers, ss...)
		}
	}
	if home, err := os.UserHomeDir(); err == nil {
		for _, name := range ownKeyFiles {
			pem, err := os.ReadFile(filepath.Join(home, ".ssh", name))
			if err != nil {
				continue
			}
			if s, err := ssh.ParsePrivateKey(pem); err == nil && !seen(s) {
				signers = append(signers, s)
			}
		}
	}
	lg.own = signers
	return signers, nil
}

// close ends the attempt's connection to the SSH agent, if it made one.
func (lg *login) close() {
	if lg.agentConn != nil {
		_ = lg.agentConn.Close()
	}
}

// refused explains a login the board turned down, from the methods it
// offered and those tried; nil for any other error. The ssh package says
// only which methods it tried.
func (lg *login) refused(err error, offered, tried []string) error {
	if !strings.Contains(err.Error(), "unable to authenticate") {
		return nil
	}
	cfg := lg.cfg
	only := strings.Join(offered, ", ")
	keys := slices.Contains(offered, "publickey")
	passwords := slices.Contains(offered, "password") || slices.Contains(offered, "keyboard-interactive")
	triedPassword := slices.Contains(tried, "password") || slices.Contains(tried, "keyboard-interactive")
	triedKeyFile := cfg.KeyFile != "" && slices.Contains(tried, "publickey")
	switch {
	case triedPassword && triedKeyFile:
		return fmt.Errorf("the board refused the key file %s and the password for %s", cfg.KeyFile, cfg.User)
	case triedPassword && cfg.Password == "":
		return fmt.Errorf("the board wants a password for %s: set it in the console's settings", cfg.User)
	case triedPassword:
		return fmt.Errorf("the board refused the password for %s", cfg.User)
	case triedKeyFile && passwords:
		return fmt.Errorf("the board refused the key file %s", cfg.KeyFile)
	case triedKeyFile:
		return fmt.Errorf("the board accepts only keys (it offers %s) and refused the key file %s", only, cfg.KeyFile)
	case passwords:
		// A key file without a password, on a board that takes no keys.
		return fmt.Errorf("the board wants a password for %s: set it in the console's settings", cfg.User)
	case keys && len(lg.own) > 0:
		return fmt.Errorf("the board accepts only keys (it offers %s) and refused those of the bench machine's SSH agent and ~/.ssh: set a key file whose public key is in the board's authorized_keys", only)
	case keys:
		return fmt.Errorf("the board accepts only keys (it offers %s), and the bench machine has none in its SSH agent or ~/.ssh: set a key file whose public key is in the board's authorized_keys", only)
	case len(offered) > 0:
		return fmt.Errorf("the board offers only %s, which benchhub cannot log in with", only)
	}
	return nil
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

// port is one shell session; it implements stream.Port, stream.Breaker,
// stream.Resizer and stream.Commander.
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

// Resize implements stream.Resizer.
func (p *port) Resize(cols, rows int) error { return p.session.WindowChange(rows, cols) }

func (p *port) Close() error {
	p.once.Do(func() {
		close(p.done)
		_ = p.session.Close()
		_ = p.client.Close()
	})
	return nil
}

// stderrMax is how much of a command's stderr an error repeats.
const stderrMax = 4 << 10

// Command runs cmd in a session of its own on the shell's connection, as
// `ssh board cmd` does: no pseudo terminal, so bytes pass unchanged, and
// nothing of it shows in the shell.
func (p *port) Command(ctx context.Context, cmd string, stdin io.Reader, stdout io.Writer) error {
	s, err := p.client.NewSession()
	if err != nil {
		return fmt.Errorf("ssh: cannot open a channel for a command: %w", err)
	}
	defer s.Close()
	var stderr capped
	s.Stdin, s.Stdout, s.Stderr = stdin, stdout, &stderr
	if err := s.Start(cmd); err != nil {
		return fmt.Errorf("ssh: the board does not run commands sent to it: %w", err)
	}
	done := make(chan error, 1)
	go func() { done <- s.Wait() }()
	select {
	case err = <-done:
	case <-ctx.Done():
		// Closing the channel ends the copies, so Wait returns.
		_ = s.Close()
		<-done
		return context.Cause(ctx)
	}
	msg := strings.TrimSpace(stderr.String())
	var exit *ssh.ExitError
	var missing *ssh.ExitMissingError
	switch {
	case err == nil:
		return nil
	case errors.As(err, &exit):
		if msg == "" {
			msg = "the command failed"
		}
		// %v, not %s: the page translates what a %v holds in turn.
		return fmt.Errorf("%v (exit status %d)", msg, exit.ExitStatus())
	case errors.As(err, &missing):
		return errors.New("the board ended the command without saying whether it worked")
	}
	return fmt.Errorf("ssh: %w", err)
}

// capped keeps the first stderrMax bytes written to it.
type capped struct{ bytes.Buffer }

func (c *capped) Write(p []byte) (int, error) {
	if room := stderrMax - c.Len(); room > 0 {
		c.Buffer.Write(p[:min(len(p), room)])
	}
	return len(p), nil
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
