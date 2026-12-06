package app

import (
	"bytes"
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"path/filepath"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"golang.org/x/crypto/ssh"

	"github.com/lyx10101010/embedded-benchhub/internal/api"
	"github.com/lyx10101010/embedded-benchhub/internal/config"
	"github.com/lyx10101010/embedded-benchhub/internal/drivers/ble"
	"github.com/lyx10101010/embedded-benchhub/internal/fakedev"
	"github.com/lyx10101010/embedded-benchhub/internal/mesh"
	"github.com/lyx10101010/embedded-benchhub/internal/target"
)

// servedBench runs benchhub on real ports, as main does.
type servedBench struct {
	t    *testing.T
	app  *App
	path string
	done chan error
}

func newServedBench(t *testing.T, listen, override string, setup ...func(*config.Config)) *servedBench {
	t.Helper()
	b, err := tryServedBench(t, listen, override, setup...)
	if err != nil {
		t.Fatal(err)
	}
	return b
}

// tryServedBench is newServedBench, returning the error of opening the
// ports instead of failing the test.
func tryServedBench(t *testing.T, listen, override string, setup ...func(*config.Config)) (*servedBench, error) {
	t.Helper()
	path := filepath.Join(t.TempDir(), "benchhub.yaml")
	cfg, _, err := config.LoadOrCreate(path)
	if err != nil {
		t.Fatal(err)
	}
	cfg.Listen = listen
	cfg.Users = benchUsers()
	for _, f := range setup {
		f(cfg)
	}
	if err := cfg.Save(); err != nil {
		t.Fatal(err)
	}
	a, err := New(cfg, "test", nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(a.Close)
	if err := a.Listen(override); err != nil {
		return nil, err
	}
	ctx, cancel := context.WithCancel(context.Background())
	a.Start(ctx)
	b := &servedBench{t: t, app: a, path: path, done: make(chan error, 1)}
	go func() { b.done <- a.Serve(ctx) }()
	t.Cleanup(func() {
		cancel()
		select {
		case <-b.done:
		case <-time.After(5 * time.Second):
			t.Error("Serve did not return")
		}
	})
	return b, nil
}

// admin calls the admin API on port as the administrator ada, on a new
// connection each time.
func (b *servedBench) admin(port int, method, path string, body any) (int, api.Settings, string) {
	b.t.Helper()
	var rd io.Reader
	if body != nil {
		j, _ := json.Marshal(body)
		rd = bytes.NewReader(j)
	}
	req, _ := http.NewRequest(method, fmt.Sprintf("http://127.0.0.1:%d%s", port, path), rd)
	req.Header.Set("Authorization", "Bearer "+adminSecret)
	client := &http.Client{Transport: &http.Transport{DisableKeepAlives: true}, Timeout: 5 * time.Second}
	resp, err := client.Do(req)
	if err != nil {
		return 0, api.Settings{}, err.Error()
	}
	defer resp.Body.Close()
	data, _ := io.ReadAll(resp.Body)
	var st api.Settings
	_ = json.Unmarshal(data, &st)
	return resp.StatusCode, st, string(data)
}

func (b *servedBench) saved() *config.Config {
	b.t.Helper()
	c, err := config.Load(b.path)
	if err != nil {
		b.t.Fatal(err)
	}
	return c
}

func freePort(t *testing.T) int {
	t.Helper()
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer l.Close()
	return l.Addr().(*net.TCPAddr).Port
}

func TestWebPortMovesWithoutARestart(t *testing.T) {
	old := retireGrace
	retireGrace = 100 * time.Millisecond
	t.Cleanup(func() { retireGrace = old })

	b := newServedBench(t, "127.0.0.1:0", "")
	from := b.app.Settings().Port
	// A connection opened before the move is closed after the grace time.
	early, err := net.Dial("tcp", fmt.Sprintf("127.0.0.1:%d", from))
	if err != nil {
		t.Fatal(err)
	}
	defer early.Close()

	to := freePort(t)
	code, st, body := b.admin(from, "PATCH", "/api/v1/admin/settings", map[string]any{"port": to})
	if code != 200 || st.Port != to || st.Listen != fmt.Sprintf("127.0.0.1:%d", to) {
		t.Fatalf("move: %d %s", code, body)
	}
	if code, _, _ := b.admin(to, "GET", "/api/v1/admin/settings", nil); code != 200 {
		t.Fatalf("new port answers %d", code)
	}
	if code, _, msg := b.admin(from, "GET", "/api/v1/admin/settings", nil); code != 0 {
		t.Fatalf("old port still answers: %d %s", code, msg)
	}
	_ = early.SetReadDeadline(time.Now().Add(3 * time.Second))
	if _, err := early.Read(make([]byte, 1)); err != io.EOF {
		t.Fatalf("connection on the old port: %v, want EOF", err)
	}
	if got := b.saved().Listen; got != fmt.Sprintf("127.0.0.1:%d", to) {
		t.Fatalf("saved listen %q", got)
	}

	// A port another program uses is refused and nothing changes.
	busy, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer busy.Close()
	taken := busy.Addr().(*net.TCPAddr).Port
	code, _, body = b.admin(to, "PATCH", "/api/v1/admin/settings", map[string]any{"port": taken, "idle_release": "1"})
	if code != 400 || !strings.Contains(body, fmt.Sprintf("cannot use port %d", taken)) {
		t.Fatalf("taken port: %d %s", code, body)
	}
	if c := b.saved(); c.Listen != fmt.Sprintf("127.0.0.1:%d", to) || c.IdleRelease != "" {
		t.Fatalf("a refused change was saved: %q %q", c.Listen, c.IdleRelease)
	}
	for _, p := range []int{0, 70000} {
		if code, _, _ := b.admin(to, "PATCH", "/api/v1/admin/settings", map[string]any{"port": p}); code != 400 {
			t.Fatalf("port %d accepted: %d", p, code)
		}
	}
}

func TestListenFlagIsNotSaved(t *testing.T) {
	b := newServedBench(t, "0.0.0.0:7300", "127.0.0.1:0")
	st := b.app.Settings()
	if !strings.HasPrefix(st.Listen, "127.0.0.1:") || !st.LocalOnly {
		t.Fatalf("settings %+v", st)
	}
	if code, _, body := b.admin(st.Port, "PATCH", "/api/v1/admin/settings", map[string]any{"idle_release": "2"}); code != 200 {
		t.Fatalf("idle: %d %s", code, body)
	}
	if got := b.saved().Listen; got != "0.0.0.0:7300" {
		t.Fatalf("the -listen address was saved: %q", got)
	}
	// Moving the port keeps the flag's host for this run and saves the port.
	to := freePort(t)
	code, st, body := b.admin(st.Port, "PATCH", "/api/v1/admin/settings", map[string]any{"port": to})
	if code != 200 || st.Listen != fmt.Sprintf("127.0.0.1:%d", to) {
		t.Fatalf("move: %d %s", code, body)
	}
	if got := b.saved().Listen; got != fmt.Sprintf("0.0.0.0:%d", to) {
		t.Fatalf("saved %q", got)
	}
}

func sshLogin(t *testing.T, port int, password string) (*ssh.Client, error) {
	t.Helper()
	return ssh.Dial("tcp", fmt.Sprintf("127.0.0.1:%d", port), &ssh.ClientConfig{
		User:            "nobody",
		Auth:            []ssh.AuthMethod{ssh.Password(password)},
		HostKeyCallback: ssh.InsecureIgnoreHostKey(),
		Timeout:         5 * time.Second,
	})
}

func TestSSHIsTurnedOnMovedAndOffInSettings(t *testing.T) {
	b := newServedBench(t, "127.0.0.1:0", "")
	st := b.app.Settings()
	web := st.Port
	if st.SSH || st.SSHPort != config.DefaultSSHPort {
		t.Fatalf("SSH on by default: %+v", st)
	}
	token := humanSecret

	p1 := freePort(t)
	code, st, body := b.admin(web, "PATCH", "/api/v1/admin/settings", map[string]any{"ssh": true, "ssh_port": p1})
	if code != 200 || !st.SSH || st.SSHPort != p1 || st.SSHError != "" {
		t.Fatalf("turn on: %d %s", code, body)
	}
	if got := b.saved().SSHListen; got != fmt.Sprintf("127.0.0.1:%d", p1) {
		t.Fatalf("saved ssh_listen %q (SSH should listen where the web page does)", got)
	}
	c1, err := sshLogin(t, p1, token)
	if err != nil {
		t.Fatalf("login: %v", err)
	}
	defer c1.Close()

	p2 := freePort(t)
	if code, st, body = b.admin(web, "PATCH", "/api/v1/admin/settings", map[string]any{"ssh_port": p2}); code != 200 || st.SSHPort != p2 {
		t.Fatalf("move: %d %s", code, body)
	}
	if _, err := sshLogin(t, p1, token); err == nil {
		t.Fatal("the old SSH port still accepts logins")
	}
	c2, err := sshLogin(t, p2, token)
	if err != nil {
		t.Fatalf("login on the new port: %v", err)
	}
	defer c2.Close()

	if code, _, body := b.admin(web, "PATCH", "/api/v1/admin/settings", map[string]any{"ssh_port": web}); code != 400 || !strings.Contains(body, "web port") {
		t.Fatalf("SSH on the web port: %d %s", code, body)
	}

	if code, st, body = b.admin(web, "PATCH", "/api/v1/admin/settings", map[string]any{"ssh": false}); code != 200 || st.SSH {
		t.Fatalf("turn off: %d %s", code, body)
	}
	ended := make(chan error, 1)
	go func() { ended <- c2.Wait() }()
	select {
	case <-ended:
	case <-time.After(3 * time.Second):
		t.Fatal("an SSH session survived turning SSH off")
	}
	if _, err := sshLogin(t, p2, token); err == nil {
		t.Fatal("SSH still accepts logins after it was turned off")
	}
	if got := b.saved().SSHListen; got != "" {
		t.Fatalf("saved ssh_listen %q after turning SSH off", got)
	}
}

func TestTakenSSHPortIsReportedAndRetried(t *testing.T) {
	busy, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	port := busy.Addr().(*net.TCPAddr).Port

	path := filepath.Join(t.TempDir(), "benchhub.yaml")
	cfg, _, err := config.LoadOrCreate(path)
	if err != nil {
		t.Fatal(err)
	}
	cfg.Listen, cfg.SSHListen = "127.0.0.1:0", fmt.Sprintf("127.0.0.1:%d", port)
	a, err := New(cfg, "test", nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(a.Close)
	if err := a.Listen(""); err != nil {
		t.Fatalf("a taken SSH port stopped benchhub: %v", err)
	}
	st := a.Settings()
	if !st.SSH || !strings.Contains(st.SSHError, "cannot listen") {
		t.Fatalf("settings %+v", st)
	}
	// Other changes do not depend on the SSH port.
	idle := "3"
	if _, err := a.UpdateSettings(api.SettingsUpdate{IdleRelease: &idle}); err != nil {
		t.Fatalf("idle change refused while the SSH port is taken: %v", err)
	}
	// Saving the SSH settings again tries the port again.
	if _, err := a.UpdateSettings(api.SettingsUpdate{SSHPort: &port}); err == nil {
		t.Fatal("no error while the SSH port is still taken")
	}
	_ = busy.Close()
	on := true
	if st, err = a.UpdateSettings(api.SettingsUpdate{SSH: &on, SSHPort: &port}); err != nil || st.SSHError != "" || st.SSHPort != port {
		t.Fatalf("retry: %+v %v", st, err)
	}
}

// A public key logs in over SSH as the user it belongs to, with that
// user's grants; a key nobody has does not log in.
func TestUserKeysLogIn(t *testing.T) {
	keyOf := func() (ssh.Signer, string) {
		_, priv, err := ed25519.GenerateKey(rand.Reader)
		if err != nil {
			t.Fatal(err)
		}
		signer, err := ssh.NewSignerFromKey(priv)
		if err != nil {
			t.Fatal(err)
		}
		return signer, strings.TrimSpace(string(ssh.MarshalAuthorizedKey(signer.PublicKey()))) + " alice@laptop"
	}
	aliceKey, line := keyOf()
	strangerKey, _ := keyOf()
	b := newServedBench(t, "127.0.0.1:0", "", func(c *config.Config) {
		c.Users[0].SSHKeys = []string{line}
	})
	web := b.app.Settings().Port
	sshPort := freePort(t)
	if code, _, body := b.admin(web, "PATCH", "/api/v1/admin/settings", map[string]any{"ssh": true, "ssh_port": sshPort}); code != 200 {
		t.Fatalf("ssh on: %d %s", code, body)
	}
	if who, ok := b.app.sshKeyOwner(aliceKey.PublicKey()); !ok || who.Name != "alice" || who.Kind != target.KindHuman || who.Admin {
		t.Fatalf("owner of alice's key: %+v %v", who, ok)
	}
	login := func(key ssh.Signer) error {
		client, err := ssh.Dial("tcp", fmt.Sprintf("127.0.0.1:%d", sshPort), &ssh.ClientConfig{
			User: "nobody", Auth: []ssh.AuthMethod{ssh.PublicKeys(key)},
			HostKeyCallback: ssh.InsecureIgnoreHostKey(), Timeout: 5 * time.Second,
		})
		if err == nil {
			_ = client.Close()
		}
		return err
	}
	if err := login(aliceKey); err != nil {
		t.Fatalf("key login: %v", err)
	}
	if err := login(strangerKey); err == nil {
		t.Fatal("a key nobody has logged in")
	}
}

// Removing a key from a user in Settings, Users ends its SSH logins at
// once, without a restart; adding it back lets it in again.
func TestRemovedUserKeyStopsLogIn(t *testing.T) {
	_, priv, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	key, err := ssh.NewSignerFromKey(priv)
	if err != nil {
		t.Fatal(err)
	}
	line := strings.TrimSpace(string(ssh.MarshalAuthorizedKey(key.PublicKey()))) + " alice@laptop"
	b := newServedBench(t, "127.0.0.1:0", "", func(c *config.Config) {
		c.Users[0].SSHKeys = []string{line}
	})
	web := b.app.Settings().Port
	sshPort := freePort(t)
	if code, _, body := b.admin(web, "PATCH", "/api/v1/admin/settings", map[string]any{"ssh": true, "ssh_port": sshPort}); code != 200 {
		t.Fatalf("ssh on: %d %s", code, body)
	}
	login := func() error {
		client, err := ssh.Dial("tcp", fmt.Sprintf("127.0.0.1:%d", sshPort), &ssh.ClientConfig{
			User: "nobody", Auth: []ssh.AuthMethod{ssh.PublicKeys(key)},
			HostKeyCallback: ssh.InsecureIgnoreHostKey(), Timeout: 5 * time.Second,
		})
		if err == nil {
			_ = client.Close()
		}
		return err
	}
	if err := login(); err != nil {
		t.Fatalf("key login: %v", err)
	}
	if code, _, body := b.admin(web, "PATCH", "/api/v1/admin/users/alice", map[string]any{"ssh_keys": []string{}}); code != 200 || !strings.Contains(body, `"ssh_keys":[]`) {
		t.Fatalf("remove alice's key: %d %s", code, body)
	}
	if err := login(); err == nil {
		t.Fatal("a removed key still logs in")
	}
	if u, _ := b.saved().User("alice"); len(u.SSHKeys) != 0 {
		t.Fatalf("the removed key is saved: %v", u.SSHKeys)
	}
	if code, _, body := b.admin(web, "PATCH", "/api/v1/admin/users/alice", map[string]any{"ssh_keys": []string{line}}); code != 200 {
		t.Fatalf("add alice's key back: %d %s", code, body)
	}
	if err := login(); err != nil {
		t.Fatalf("key login after adding it back: %v", err)
	}
}

// Stopping, as for the restart after an update, must neither wait for
// requests that wait for news, such as a page's long polls, nor fail
// because of them: main restarts only after a clean stop.
func TestStoppingEndsWaitingRequests(t *testing.T) {
	old := BLEAdapter
	BLEAdapter = func() ble.Adapter { return fakedev.NewRadio() }
	t.Cleanup(func() { BLEAdapter = old })
	path := filepath.Join(t.TempDir(), "benchhub.yaml")
	cfg, _, err := config.LoadOrCreate(path)
	if err != nil {
		t.Fatal(err)
	}
	port := freePort(t)
	cfg.Listen = fmt.Sprintf("127.0.0.1:%d", port)
	cfg.Users = benchUsers()
	a, err := New(cfg, "test", nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(a.Close)
	if err := a.Listen(""); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	a.Start(ctx)
	served := make(chan error, 1)
	go func() { served <- a.Serve(ctx) }()

	// The Bluetooth page waits up to 25 s for the next activity.
	polled := make(chan struct{})
	go func() {
		defer close(polled)
		req, _ := http.NewRequest("GET", fmt.Sprintf("http://127.0.0.1:%d/api/v1/ble/events?timeout_ms=25000", port), nil)
		req.Header.Set("Authorization", "Bearer "+adminSecret)
		if resp, err := http.DefaultClient.Do(req); err == nil {
			resp.Body.Close()
		}
	}()
	time.Sleep(300 * time.Millisecond)
	start := time.Now()
	cancel()
	select {
	case err := <-served:
		if err != nil {
			t.Fatalf("stopping failed: %v", err)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("Serve did not return")
	}
	if d := time.Since(start); d > 2*time.Second {
		t.Errorf("stopping waited %v for the long poll", d)
	}
	<-polled
}

func TestListenAddressChangesInSettings(t *testing.T) {
	b := newServedBench(t, "127.0.0.1:0", "")
	port := b.app.Settings().Port
	local := fmt.Sprintf("127.0.0.1:%d", port)

	// Every network, on the same port: the bench machine's browser still
	// reaches it.
	code, st, body := b.admin(port, "PATCH", "/api/v1/admin/settings", map[string]any{"host": "0.0.0.0"})
	if code != 200 || st.Host != "0.0.0.0" || st.Listen != fmt.Sprintf("0.0.0.0:%d", port) || st.LocalOnly {
		t.Fatalf("every network: %d %s", code, body)
	}
	if code, _, body := b.admin(port, "GET", "/api/v1/admin/settings", nil); code != 200 {
		t.Fatalf("after the move: %d %s", code, body)
	}
	if h, _, _ := net.SplitHostPort(b.saved().Listen); h != "0.0.0.0" {
		t.Fatalf("saved listen %q", b.saved().Listen)
	}

	// SSH listens where the web page does, and moves with it.
	sshPort := freePort(t)
	if code, _, body := b.admin(port, "PATCH", "/api/v1/admin/settings", map[string]any{"ssh": true, "ssh_port": sshPort}); code != 200 {
		t.Fatalf("SSH on: %d %s", code, body)
	}
	code, st, body = b.admin(port, "PATCH", "/api/v1/admin/settings", map[string]any{"host": "127.0.0.1"})
	if code != 200 || st.Host != "127.0.0.1" || st.Listen != local || !st.LocalOnly || st.SSHError != "" {
		t.Fatalf("this machine only: %d %s", code, body)
	}
	if got := b.saved().SSHListen; got != fmt.Sprintf("127.0.0.1:%d", sshPort) {
		t.Fatalf("saved ssh_listen %q; want it to follow the web page", got)
	}
	c, err := sshLogin(t, sshPort, humanSecret)
	if err != nil {
		t.Fatalf("SSH after the move: %v", err)
	}
	_ = c.Close()

	// Addresses that are not this machine's are refused; nothing changes.
	for host, want := range map[string]string{"bench-pc": "IP address", "192.0.2.1": "cannot listen on 192.0.2.1"} {
		code, _, body := b.admin(port, "PATCH", "/api/v1/admin/settings", map[string]any{"host": host, "idle_release": "7"})
		if code != 400 || !strings.Contains(body, want) {
			t.Fatalf("host %s: %d %s", host, code, body)
		}
	}
	if c := b.saved(); c.Listen != "127.0.0.1:0" && c.Listen != local || c.IdleRelease != "" {
		t.Fatalf("a refused change was saved: %q %q", c.Listen, c.IdleRelease)
	}
	if code, st, body := b.admin(port, "GET", "/api/v1/admin/settings", nil); code != 200 || st.Listen != local {
		t.Fatalf("after a refused move: %d %s", code, body)
	}
}

// A port benchhub has just closed is tried again for a while when the
// kernel still calls it in use, and only then: other errors, and a port
// that stays taken, fail.
func TestRetryInUse(t *testing.T) {
	inUse := fmt.Errorf("listen: %w", syscall.EADDRINUSE)
	calls := 0
	got, err := retryInUse(time.Second, func() (int, error) {
		if calls++; calls < 3 {
			return 0, inUse
		}
		return 7, nil
	})
	if got != 7 || err != nil || calls != 3 {
		t.Fatalf("in use twice: %d, %v after %d calls", got, err, calls)
	}
	calls = 0
	other := errors.New("permission denied")
	if _, err := retryInUse(time.Second, func() (int, error) { calls++; return 0, other }); err != other || calls != 1 {
		t.Fatalf("another error: %v after %d calls", err, calls)
	}
	start := time.Now()
	if _, err := retryInUse(20*time.Millisecond, func() (int, error) { return 0, inUse }); !errors.Is(err, syscall.EADDRINUSE) || time.Since(start) > time.Second {
		t.Fatalf("a port that stays taken: %v after %v", err, time.Since(start))
	}
}

// lanIP returns one of this machine's LAN addresses, or skips the test.
func lanIP(t *testing.T) string {
	t.Helper()
	for _, a := range lanAddresses() {
		if l, err := net.Listen("tcp", net.JoinHostPort(a.ip, "0")); err == nil {
			_ = l.Close()
			return a.ip
		}
	}
	t.Skip("this machine has no LAN address to listen on")
	return ""
}

// On one LAN address only, benchhub also listens on 127.0.0.1, so the
// address the launcher opens on the bench machine keeps working.
func TestALANAddressKeepsThisMachinesBrowser(t *testing.T) {
	ip := lanIP(t)
	b := newServedBench(t, "127.0.0.1:0", "")
	port := b.app.Settings().Port
	code, st, body := b.admin(port, "PATCH", "/api/v1/admin/settings", map[string]any{"host": ip})
	if code != 200 || st.Host != ip || st.Listen != net.JoinHostPort(ip, fmt.Sprint(port)) || st.LocalOnly {
		t.Fatalf("LAN address: %d %s", code, body)
	}
	if code, _, body := b.admin(port, "GET", "/api/v1/admin/settings", nil); code != 200 {
		t.Fatalf("this machine's browser lost Settings: %d %s", code, body)
	}
	lan := func() error {
		c, err := net.DialTimeout("tcp", net.JoinHostPort(ip, fmt.Sprint(port)), 2*time.Second)
		if err == nil {
			_ = c.Close()
		}
		return err
	}
	if err := lan(); err != nil {
		t.Fatalf("not reachable on the LAN address: %v", err)
	}
	// And back to this machine only: the LAN address closes.
	if code, _, body := b.admin(port, "PATCH", "/api/v1/admin/settings", map[string]any{"host": "127.0.0.1"}); code != 200 {
		t.Fatalf("back: %d %s", code, body)
	}
	if err := lan(); err == nil {
		t.Fatal("the LAN address still accepts connections")
	}

	// The same holds when benchhub starts with a LAN address. Port 0 picks
	// a port that is free on the LAN address, and another program may
	// hold the same port on 127.0.0.1: then benchhub rightly refuses, and
	// the test tries another port.
	var b2 *servedBench
	for try := 0; b2 == nil; try++ {
		var err error
		b2, err = tryServedBench(t, net.JoinHostPort(ip, "0"), "")
		if err != nil && (try == 4 || !errors.Is(err, syscall.EADDRINUSE)) {
			t.Fatal(err)
		}
	}
	if code, _, body := b2.admin(b2.app.Settings().Port, "GET", "/api/v1/admin/settings", nil); code != 200 {
		t.Fatalf("started on a LAN address, this machine's browser: %d %s", code, body)
	}
}

// A hub listening on 0.0.0.0 runs LAN discovery: in tests it gets a fake
// network, so that no test opens UDP port 7300 or broadcasts.
func init() { meshDiscovery = (&testLAN{}).net() }

// testUDP is a discovery socket that never touches the network: it reads
// nothing and keeps what is sent.
type testUDP struct {
	closed chan struct{}
	once   sync.Once
	mu     sync.Mutex
	sent   [][]byte
}

func (c *testUDP) ReadFrom([]byte) (int, net.Addr, error) {
	<-c.closed
	return 0, nil, net.ErrClosed
}

func (c *testUDP) WriteTo(p []byte, _ net.Addr) (int, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.sent = append(c.sent, bytes.Clone(p))
	return len(p), nil
}

func (c *testUDP) Close() error {
	c.once.Do(func() { close(c.closed) })
	return nil
}

func (c *testUDP) isClosed() bool {
	select {
	case <-c.closed:
		return true
	default:
		return false
	}
}

func (c *testUDP) LocalAddr() net.Addr {
	return &net.UDPAddr{IP: net.IPv4zero, Port: mesh.DiscoveryPort}
}
func (c *testUDP) SetDeadline(time.Time) error      { return nil }
func (c *testUDP) SetReadDeadline(time.Time) error  { return nil }
func (c *testUDP) SetWriteDeadline(time.Time) error { return nil }

// testLAN is the network an App's LAN discovery sees in tests: the
// sockets it opened.
type testLAN struct {
	mu    sync.Mutex
	socks []*testUDP
}

func (l *testLAN) net() mesh.DiscoveryNet {
	return mesh.DiscoveryNet{
		Listen: func() (net.PacketConn, error) {
			l.mu.Lock()
			defer l.mu.Unlock()
			c := &testUDP{closed: make(chan struct{})}
			l.socks = append(l.socks, c)
			return c, nil
		},
		Targets: func() []net.Addr { return []net.Addr{&net.UDPAddr{IP: net.IPv4bcast, Port: mesh.DiscoveryPort}} },
	}
}

// announcedPort is the web port the open discovery socket announced last;
// 0 when no socket is open or it sent nothing.
func (l *testLAN) announcedPort(t *testing.T, id string) int {
	t.Helper()
	l.mu.Lock()
	defer l.mu.Unlock()
	for _, c := range l.socks {
		if c.isClosed() {
			continue
		}
		c.mu.Lock()
		defer c.mu.Unlock()
		if len(c.sent) == 0 {
			return 0
		}
		var p struct {
			ID      string `json:"id"`
			WebPort int    `json:"web_port"`
		}
		if err := json.Unmarshal(c.sent[len(c.sent)-1], &p); err != nil || p.ID != id {
			t.Fatalf("announcement %q", c.sent[len(c.sent)-1])
		}
		return p.WebPort
	}
	return 0
}

func (l *testLAN) open() bool {
	l.mu.Lock()
	defer l.mu.Unlock()
	for _, c := range l.socks {
		if !c.isClosed() {
			return true
		}
	}
	return false
}

// The mesh learns the web port and whether it is on the LAN: it presents
// the port to hubs that dial back, and announces the hub only on the LAN.
func TestWebPortReachesTheMesh(t *testing.T) {
	lan := &testLAN{}
	old := meshDiscovery
	meshDiscovery = lan.net()
	t.Cleanup(func() { meshDiscovery = old })

	b := newServedBench(t, "0.0.0.0:0", "")
	port := b.app.Settings().Port
	id := b.app.node.ID()
	waitFor(t, "the hub announces its web port", func() bool { return lan.announcedPort(t, id) == port })

	// This machine only: discovery stops.
	if code, _, body := b.admin(port, "PATCH", "/api/v1/admin/settings", map[string]any{"host": "127.0.0.1"}); code != 200 {
		t.Fatalf("this machine only: %d %s", code, body)
	}
	waitFor(t, "discovery stops", func() bool { return !lan.open() })

	// Every network on another port: it starts again, with that port.
	to := freePort(t)
	if code, _, body := b.admin(port, "PATCH", "/api/v1/admin/settings", map[string]any{"host": "0.0.0.0", "port": to}); code != 200 {
		t.Fatalf("every network: %d %s", code, body)
	}
	waitFor(t, "the hub announces its new port", func() bool { return lan.announcedPort(t, id) == to })
}

// waitFor waits up to 5 s for ok.
func waitFor(t *testing.T, what string, ok func() bool) {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for !ok() {
		if time.Now().After(deadline) {
			t.Fatalf("not within 5s: %s", what)
		}
		time.Sleep(10 * time.Millisecond)
	}
}

func TestOnLAN(t *testing.T) {
	for host, want := range map[string]bool{
		"": true, "0.0.0.0": true, "::": true, "192.0.2.10": true, "bench-pc": true,
		"127.0.0.1": false, "::1": false, "localhost": false, "127.0.0.2": false,
	} {
		if got := onLAN(host); got != want {
			t.Errorf("onLAN(%q) = %v, want %v", host, got, want)
		}
	}
}
