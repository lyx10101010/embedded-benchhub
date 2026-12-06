package app

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"net"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"

	"golang.org/x/crypto/ssh"

	"github.com/lyx10101010/embedded-benchhub/internal/api"
	"github.com/lyx10101010/embedded-benchhub/internal/config"
	"github.com/lyx10101010/embedded-benchhub/internal/sshserver"
)

// retireGrace is how long connections to a port that was moved stay open,
// so the reply to the request that moved it still arrives.
var retireGrace = 2 * time.Second

// ports is the network side of an App: the web port (web UI, REST, MCP)
// and the SSH server. Settings can move both while benchhub runs. All
// fields are guarded by App.mu.
type ports struct {
	override string           // the -listen flag: this run only, never saved
	web      *trackedListener // nil until Listen
	srv      *http.Server     // nil until Serve
	ctx      context.Context  // Serve's context
	fatal    chan error       // the web port failed
	ssh      *sshPort         // nil when SSH is off or could not listen
	sshErr   error            // why SSH is not running although it is on
	hostKey  ssh.Signer
}

// sshPort is an open SSH port; cancel is set once it is served.
type sshPort struct {
	ln     net.Listener
	cancel context.CancelFunc
}

// Listen opens the web port, and the SSH port when SSH is on. listen, when
// not empty, replaces the configured web address for this run only (the
// -listen flag); it is never saved. A web port that is taken is an error. An
// SSH port that is taken only leaves SSH off; Settings shows why.
func (a *App) Listen(listen string) error {
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.net.web != nil {
		return errors.New("already listening")
	}
	a.net.override = listen
	addr := a.webAddrLocked()
	ln, err := openWeb(addr)
	if err != nil {
		return fmt.Errorf("cannot listen on %s: %w (is benchhub already running?)", addr, err)
	}
	a.net.web = ln
	if addr := a.cfg.SSHAddress(); addr != "" {
		ln, err := a.listenSSHLocked(addr)
		if err != nil {
			a.net.sshErr = err
			a.logger.Warn("SSH server not started", "error", err)
		} else {
			a.net.ssh = &sshPort{ln: ln}
		}
	}
	a.tellMeshWebLocked()
	return nil
}

// tellMeshWebLocked tells the mesh node the web port in use, which it
// presents to other hubs so they can dial back, and whether that port is
// on the LAN, where the node announces this hub. Every network (0.0.0.0)
// counts as the LAN; loopback alone does not.
func (a *App) tellMeshWebLocked() {
	if a.net.web == nil || a.node == nil {
		return
	}
	a.node.SetWeb(listenerPort(a.net.web), onLAN(hostOf(a.net.web.Addr().String())))
}

// onLAN tells whether a web port on host is reachable from other
// machines.
func onLAN(host string) bool {
	if host == "" || needsLoopback(host) {
		return true
	}
	ip := net.ParseIP(host)
	return ip != nil && ip.IsUnspecified()
}

// Serve serves the ports opened by Listen until ctx is cancelled or the web
// port fails.
func (a *App) Serve(ctx context.Context) error {
	a.mu.Lock()
	if a.net.web == nil || a.net.srv != nil {
		a.mu.Unlock()
		return errors.New("call Listen once before Serve")
	}
	// Requests end with ctx: long polls (a page waiting for activity, an
	// agent waiting for output) return at once when benchhub stops,
	// instead of holding up the restart after an update.
	srv := &http.Server{Handler: a.handler, ReadHeaderTimeout: 10 * time.Second,
		BaseContext: func(net.Listener) context.Context { return ctx }}
	a.net.srv, a.net.ctx, a.net.fatal = srv, ctx, make(chan error, 1)
	web := a.net.web
	if a.net.ssh != nil {
		a.serveSSHLocked()
	}
	fatal := a.net.fatal
	a.mu.Unlock()

	go a.serveWeb(srv, web)
	var err error
	select {
	case err = <-fatal:
	case <-ctx.Done():
	}
	a.logger.Info("shutting down")
	for _, t := range a.Registry.All() {
		if what, serial := t.Flashing(); serial {
			a.logger.Warn("stopping a serial flash; the chip may be half-written", "device", t.Name, "flash", what)
		}
	}
	a.mu.Lock()
	a.stopSSHLocked()
	a.mu.Unlock()
	sctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if serr := srv.Shutdown(sctx); serr != nil {
		// A request that does not end is no reason to fail the stop.
		a.logger.Warn("closing web connections that did not end", "error", serr)
		_ = srv.Close()
	}
	return err
}

// serveWeb serves one web port. A failure matters only while it is the
// port in use; a port that was moved away from is closed on purpose.
func (a *App) serveWeb(srv *http.Server, ln *trackedListener) {
	err := srv.Serve(ln)
	if errors.Is(err, http.ErrServerClosed) {
		return
	}
	a.mu.Lock()
	current, fatal := a.net.web == ln, a.net.fatal
	a.mu.Unlock()
	if current {
		select {
		case fatal <- err:
		default:
		}
	}
}

// webAddrLocked is the web address in effect: the -listen flag, or the
// configuration.
func (a *App) webAddrLocked() string {
	if a.net.override != "" {
		return a.net.override
	}
	return a.cfg.Listen
}

// openWeb opens the web port at addr. On one LAN address it also opens the
// same port on 127.0.0.1, so http://localhost:<port>/, the address the
// launcher opens on this machine, keeps working.
func openWeb(addr string) (*trackedListener, error) {
	ln, err := net.Listen("tcp", addr)
	if err != nil {
		return nil, err
	}
	host, _, _ := net.SplitHostPort(addr)
	if !needsLoopback(host) {
		return track(ln), nil
	}
	lo, err := net.Listen("tcp", net.JoinHostPort("127.0.0.1", strconv.Itoa(listenerPort(ln))))
	if err != nil {
		_ = ln.Close()
		return nil, fmt.Errorf("this machine's browser needs the same port on 127.0.0.1: %w", err)
	}
	return track(joinListeners(ln, lo)), nil
}

// inUseRetry is how long benchhub tries again to open an address whose
// listener it has just closed itself, while the kernel still says the
// address is in use.
const inUseRetry = time.Second

// openWebAgain is openWeb on an address whose listener benchhub has just
// closed, as a move to the same port on another address does. Right after
// that close, binding the address can fail with EADDRINUSE for a moment
// although nothing listens on it any more: only connections the closed
// listener accepted (one of them the request making the move) and their
// TIME_WAIT sockets remain. Seen on Linux 6.5 under load, with no other
// process holding the socket; a try 0.1 ms later works. Without the
// retry, moving the web page from a LAN address back to 127.0.0.1 failed
// now and then, and so could reopening the old port, which stops
// benchhub.
func openWebAgain(addr string) (*trackedListener, error) {
	return retryInUse(inUseRetry, func() (*trackedListener, error) { return openWeb(addr) })
}

// retryInUse calls open until it does not fail with EADDRINUSE, for at
// most wait. Any other error is returned at once.
func retryInUse[L any](wait time.Duration, open func() (L, error)) (L, error) {
	deadline := time.Now().Add(wait)
	for {
		l, err := open()
		if err == nil || !errors.Is(err, syscall.EADDRINUSE) || time.Now().After(deadline) {
			return l, err
		}
		time.Sleep(time.Millisecond)
	}
}

// needsLoopback tells whether a web port on host leaves out 127.0.0.1.
func needsLoopback(host string) bool {
	if host == "" || strings.EqualFold(host, "localhost") {
		return false
	}
	ip := net.ParseIP(host)
	return ip == nil || !ip.IsLoopback() && !ip.IsUnspecified()
}

// checkHost checks an address for the web port given in Settings.
func checkHost(host string) error {
	if ip := net.ParseIP(host); ip == nil {
		return fmt.Errorf("listen address %q: give an IP address of this machine, such as 0.0.0.0 (every network) or 127.0.0.1 (this machine only)", host)
	}
	return nil
}

// withHost replaces the host of a host:port address.
func withHost(addr, host string) string {
	_, port, err := net.SplitHostPort(addr)
	if err != nil {
		port = "0"
	}
	return net.JoinHostPort(host, port)
}

func hostOf(addr string) string {
	host, _, _ := net.SplitHostPort(addr)
	return host
}

// listenSSHLocked opens an SSH port, creating the host key on first use.
func (a *App) listenSSHLocked(addr string) (net.Listener, error) {
	if a.net.hostKey == nil {
		key, err := sshserver.LoadOrCreateHostKey(a.cfg.ResolvedSSHHostKey())
		if err != nil {
			return nil, fmt.Errorf("SSH host key: %w", err)
		}
		a.net.hostKey = key
	}
	ln, err := net.Listen("tcp", addr)
	if err != nil {
		return nil, fmt.Errorf("cannot listen on %s for SSH: %w", addr, err)
	}
	return ln, nil
}

func (a *App) serveSSHLocked() {
	p := a.net.ssh
	ctx, cancel := context.WithCancel(a.net.ctx)
	p.cancel = cancel
	srv := &sshserver.Server{Registry: a.Registry, Auth: a.Auth, HostKey: a.net.hostKey, Logger: a.logger, Version: a.version,
		PublicKey: a.sshKeyOwner}
	go func() {
		if err := srv.Serve(ctx, p.ln); err != nil {
			a.logger.Warn("SSH server stopped", "error", err)
			a.mu.Lock()
			if a.net.ssh == p {
				a.net.ssh, a.net.sshErr = nil, err
			}
			a.mu.Unlock()
		}
	}()
}

// stopSSHLocked closes the SSH port and ends its sessions.
func (a *App) stopSSHLocked() {
	p := a.net.ssh
	if p == nil {
		return
	}
	a.net.ssh = nil
	if p.cancel != nil {
		p.cancel()
	}
	// Closed here too, not only by the server once it sees the cancel, so
	// the port is free when this returns.
	_ = p.ln.Close()
}

// portMove is a change of ports that is open but not in use yet.
type portMove struct {
	web      *trackedListener // the new web port, or nil
	override string           // the -listen address with the new port
	ssh      bool             // the SSH server changes
	sshLn    net.Listener     // its new port; nil turns it off
	undo     []func()         // reopen what planning had to close early
}

func (m *portMove) abort() {
	if m.web != nil {
		_ = m.web.Listener.Close()
	}
	if m.sshLn != nil {
		_ = m.sshLn.Close()
	}
	for _, f := range m.undo {
		f()
	}
}

// planPortsLocked applies the port fields of u to next, and opens the new
// ports when benchhub is listening, so a port that is taken is reported
// before anything changes.
func (a *App) planPortsLocked(next *config.Config, u api.SettingsUpdate) (*portMove, error) {
	m := &portMove{}
	if u.Host != nil {
		host := strings.TrimSpace(*u.Host)
		if err := checkHost(host); err != nil {
			return nil, errConfig{err}
		}
		next.Listen = withHost(next.Listen, host)
		if a.net.override != "" {
			m.override = withHost(a.net.override, host)
		}
		// SSH listens where the web page does.
		if next.SSHAddress() != "" {
			next.SSHListen = withHost(next.SSHAddress(), host)
		}
	}
	if u.Port != nil {
		if *u.Port < 1 || *u.Port > 65535 {
			return nil, errConfig{errors.New("the web port must be between 1 and 65535")}
		}
		next.Listen = withPort(next.Listen, *u.Port)
		if a.net.override != "" {
			m.override = withPort(cmp.Or(m.override, a.net.override), *u.Port)
		}
	}
	if u.SSH != nil || u.SSHPort != nil {
		on := next.SSHAddress() != ""
		if u.SSH != nil {
			on = *u.SSH
		}
		port := next.SSHPort()
		if u.SSHPort != nil {
			if *u.SSHPort < 1 || *u.SSHPort > 65535 {
				return nil, errConfig{errors.New("the SSH port must be between 1 and 65535")}
			}
			port = *u.SSHPort
		}
		switch {
		case !on:
			next.SSHListen = ""
		case next.SSHAddress() != "":
			next.SSHListen = withPort(next.SSHAddress(), port)
		default:
			// SSH listens where the web page does.
			next.SSHListen = withPort(cmp.Or(m.override, a.net.override, next.Listen), port)
		}
	}
	if err := next.CheckAddresses(); err != nil {
		return nil, errConfig{err}
	}
	if a.net.web == nil {
		return m, nil // not listening (tests): the change is only saved
	}
	webPort := listenerPort(a.net.web)
	if u.Port != nil {
		webPort = *u.Port
	}
	if next.SSHAddress() != "" && next.SSHPort() == webPort {
		return nil, errConfig{fmt.Errorf("the SSH port %d is already the web port; choose another", webPort)}
	}
	from := net.JoinHostPort(hostOf(a.webAddrLocked()), strconv.Itoa(listenerPort(a.net.web)))
	to := net.JoinHostPort(hostOf(cmp.Or(m.override, a.net.override, next.Listen)), strconv.Itoa(webPort))
	if to != from {
		ln, err := openWeb(to)
		if err != nil && webPort == listenerPort(a.net.web) {
			// The same port on another address: Linux does not let 0.0.0.0
			// share a port with one address, and 127.0.0.1 may be open for
			// this machine's browser already. Close the old port first;
			// its connections, such as this request's, stay open.
			_ = a.net.web.Listener.Close()
			if ln, err = openWebAgain(to); err != nil {
				a.reopenWebLocked(from)
			} else {
				m.undo = append(m.undo, func() { a.reopenWebLocked(from) })
			}
		}
		if err != nil {
			if u.Port != nil && *u.Port != listenerPort(a.net.web) {
				return nil, errConfig{fmt.Errorf("cannot use port %d: %w", *u.Port, err)}
			}
			return nil, errConfig{fmt.Errorf("cannot listen on %s: %w", to, err)}
		}
		m.web = ln
	}
	// Saving the SSH settings again also retries a port that was taken.
	addr := next.SSHAddress()
	retry := (u.SSH != nil || u.SSHPort != nil) && addr != "" && a.net.ssh == nil
	if addr != a.cfg.SSHAddress() || retry {
		m.ssh = true
		if addr != "" {
			ln, err := a.listenSSHLocked(addr)
			if err != nil && a.net.ssh != nil && listenerPort(a.net.ssh.ln) == next.SSHPort() {
				// The same port on another address, as for the web port.
				// Its sessions end with the move anyway.
				old := a.cfg.SSHAddress()
				a.stopSSHLocked()
				if ln, err = retryInUse(inUseRetry, func() (net.Listener, error) { return a.listenSSHLocked(addr) }); err != nil {
					a.reopenSSHLocked(old)
				} else {
					m.undo = append(m.undo, func() { a.reopenSSHLocked(old) })
				}
			}
			if err != nil {
				m.abort()
				return nil, errConfig{err}
			}
			m.sshLn = ln
		}
	}
	return m, nil
}

// reopenWebLocked opens the web port at addr again after a move that
// closed it failed. Without it benchhub cannot be reached, so Serve ends.
func (a *App) reopenWebLocked(addr string) {
	ln, err := openWebAgain(addr)
	if err != nil {
		a.logger.Error("cannot open the web port again", "listen", addr, "error", err)
		if a.net.fatal != nil {
			select {
			case a.net.fatal <- fmt.Errorf("cannot open the web port again on %s: %w", addr, err):
			default:
			}
		}
		return
	}
	a.net.web = ln
	if a.net.srv != nil {
		go a.serveWeb(a.net.srv, ln)
	}
	a.tellMeshWebLocked()
}

// reopenSSHLocked opens the SSH port at addr again after a move that
// closed it failed.
func (a *App) reopenSSHLocked(addr string) {
	ln, err := a.listenSSHLocked(addr)
	if err != nil {
		a.net.sshErr = err
		a.logger.Warn("cannot open the SSH port again", "error", err)
		return
	}
	a.net.ssh = &sshPort{ln: ln}
	if a.net.ctx != nil {
		a.serveSSHLocked()
	}
}

// commitLocked puts the ports of m in use and closes the old ones.
func (a *App) commitLocked(m *portMove) {
	if m.web != nil {
		old := a.net.web
		a.net.web = m.web
		if m.override != "" {
			a.net.override = m.override
		}
		if a.net.srv != nil {
			go a.serveWeb(a.net.srv, m.web)
		}
		old.retire(retireGrace)
		a.logger.Info("web port moved", "listen", m.web.Addr().String())
		a.tellMeshWebLocked()
	}
	if m.ssh {
		a.stopSSHLocked()
		a.net.sshErr = nil
		if m.sshLn != nil {
			a.net.ssh = &sshPort{ln: m.sshLn}
			if a.net.ctx != nil {
				a.serveSSHLocked()
			}
			a.logger.Info("SSH server on", "listen", m.sshLn.Addr().String())
		} else {
			a.logger.Info("SSH server off")
		}
	}
}

// withPort replaces the port of a host:port address.
func withPort(addr string, port int) string {
	host, _, err := net.SplitHostPort(addr)
	if err != nil {
		host = ""
	}
	return net.JoinHostPort(host, strconv.Itoa(port))
}

func listenerPort(l net.Listener) int {
	if tcp, ok := l.Addr().(*net.TCPAddr); ok {
		return tcp.Port
	}
	return 0
}

// trackedListener remembers its open connections, so moving to another
// port can close them too instead of leaving clients on the old port.
type trackedListener struct {
	net.Listener
	mu      sync.Mutex
	conns   map[*trackedConn]struct{}
	retired bool
}

func track(l net.Listener) *trackedListener {
	return &trackedListener{Listener: l, conns: make(map[*trackedConn]struct{})}
}

// Accept implements net.Listener.
func (l *trackedListener) Accept() (net.Conn, error) {
	c, err := l.Listener.Accept()
	if err != nil {
		return nil, err
	}
	tc := &trackedConn{Conn: c, l: l}
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.retired {
		_ = c.Close()
		return nil, net.ErrClosed
	}
	l.conns[tc] = struct{}{}
	return tc, nil
}

// retire stops accepting at once and closes the open connections, also
// WebSockets, after grace.
func (l *trackedListener) retire(grace time.Duration) {
	_ = l.Listener.Close()
	time.AfterFunc(grace, func() {
		l.mu.Lock()
		l.retired = true
		conns := l.conns
		l.conns = map[*trackedConn]struct{}{}
		l.mu.Unlock()
		for c := range conns {
			_ = c.Conn.Close()
		}
	})
}

type trackedConn struct {
	net.Conn
	l    *trackedListener
	once sync.Once
}

// Close implements net.Conn.
func (c *trackedConn) Close() error {
	c.once.Do(func() {
		c.l.mu.Lock()
		delete(c.l.conns, c)
		c.l.mu.Unlock()
	})
	return c.Conn.Close()
}

// multiListener accepts on several listeners as one; its address is the
// first one's.
type multiListener struct {
	ls    []net.Listener
	conns chan net.Conn
	errs  chan error
	done  chan struct{}
	once  sync.Once
}

func joinListeners(ls ...net.Listener) net.Listener {
	m := &multiListener{ls: ls, conns: make(chan net.Conn), errs: make(chan error), done: make(chan struct{})}
	for _, l := range ls {
		go m.accept(l)
	}
	return m
}

func (m *multiListener) accept(l net.Listener) {
	for {
		c, err := l.Accept()
		if errors.Is(err, net.ErrClosed) {
			return
		}
		if err != nil {
			// http.Server decides: it tries again after a temporary
			// error (too many open files) and stops after any other.
			select {
			case m.errs <- err:
			case <-m.done:
				return
			}
			time.Sleep(5 * time.Millisecond)
			continue
		}
		select {
		case m.conns <- c:
		case <-m.done:
			_ = c.Close()
			return
		}
	}
}

// Accept implements net.Listener.
func (m *multiListener) Accept() (net.Conn, error) {
	select {
	case c := <-m.conns:
		return c, nil
	case err := <-m.errs:
		return nil, err
	case <-m.done:
		return nil, net.ErrClosed
	}
}

// Close implements net.Listener.
func (m *multiListener) Close() error {
	m.once.Do(func() { close(m.done) })
	var first error
	for _, l := range m.ls {
		if err := l.Close(); err != nil && first == nil && !errors.Is(err, net.ErrClosed) {
			first = err
		}
	}
	return first
}

// Addr implements net.Listener.
func (m *multiListener) Addr() net.Addr { return m.ls[0].Addr() }
