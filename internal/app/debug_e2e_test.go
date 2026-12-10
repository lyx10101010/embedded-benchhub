//go:build !windows

package app

import (
	"bufio"
	"fmt"
	"io"
	"net"
	"net/http"
	"strings"
	"testing"
	"time"

	"golang.org/x/crypto/ssh"

	"github.com/lyx10101010/embedded-benchhub/internal/auth"
	"github.com/lyx10101010/embedded-benchhub/internal/target"
)

// gdb is a person's debugger, as far as these tests need one: it speaks
// the GDB remote protocol over a connection.
type gdb struct {
	t    *testing.T
	conn io.ReadWriteCloser
	r    *bufio.Reader
}

func newGDB(t *testing.T, conn io.ReadWriteCloser) *gdb {
	return &gdb{t: t, conn: conn, r: bufio.NewReader(conn)}
}

// ask sends one packet and returns the reply.
func (g *gdb) ask(pkt string) (string, error) {
	var sum byte
	for i := 0; i < len(pkt); i++ {
		sum += pkt[i]
	}
	if _, err := fmt.Fprintf(g.conn, "$%s#%02x", pkt, sum); err != nil {
		return "", err
	}
	for {
		b, err := g.r.ReadByte()
		if err != nil {
			return "", err
		}
		if b == '$' {
			break
		}
	}
	body, err := g.r.ReadString('#')
	if err != nil {
		return "", err
	}
	if _, err := io.ReadFull(g.r, make([]byte, 2)); err != nil {
		return "", err
	}
	_, _ = g.conn.Write([]byte("+"))
	return strings.TrimSuffix(body, "#"), nil
}

// probeBench is a bench with one J-Link device, connected and free.
func probeBench(t *testing.T) (b *emptyBench, tg *target.Target, agent string) {
	t.Helper()
	tools := fakeJLink(t)
	b = newEmptyBench(t)
	agent = agentSecret
	b.json("POST", "/api/v1/admin/targets", "", map[string]any{"name": "nrf-01", "consoles": []any{},
		"probe": map[string]any{"device": "nRF54L10_M33", "tools_dir": tools}}, 201)
	b.json("POST", "/api/v1/targets/nrf-01/connect", "", nil, 200)
	b.json("POST", "/api/v1/targets/nrf-01/control/release", "", nil, 200)
	tg, _ = b.app.Registry.Get("nrf-01")
	waitProbe(t, tg, "ready")
	return b, tg, agent
}

func gdbPort(t *testing.T, tg *target.Target) int {
	t.Helper()
	deadline := time.Now().Add(3 * time.Second)
	for {
		if p := tg.Status().Probe; p != nil && p.GDBPort != 0 {
			return p.GDBPort
		}
		if time.Now().After(deadline) {
			t.Fatalf("the device offers no GDB port: %+v", tg.Status().Probe)
		}
		time.Sleep(10 * time.Millisecond)
	}
}

// A person debugs the board with their own GDB while benchhub keeps the
// probe: benchhub steps aside for as long as the debugger is attached.
func TestPersonAttachesTheirOwnGDB(t *testing.T) {
	b, tg, agent := probeBench(t)
	mem := "/api/v1/targets/nrf-01/probe/memory?address=0x20000000&length=4"
	b.json("POST", "/api/v1/targets/nrf-01/control/acquire", agent, nil, 200)
	b.json("POST", "/api/v1/targets/nrf-01/probe/memory", agent, map[string]any{"address": "0x20000000", "data": "efbeadde"}, 200)

	port := gdbPort(t, tg)
	// Attaching never takes the board from anyone, even for the bench
	// PC's own user: the debugger is turned away while the agent holds it.
	refused, err := net.Dial("tcp", fmt.Sprintf("127.0.0.1:%d", port))
	if err != nil {
		t.Fatal(err)
	}
	_ = refused.SetReadDeadline(time.Now().Add(5 * time.Second))
	if got, err := newGDB(t, refused).ask("m20000000,4"); err == nil {
		t.Fatalf("a debugger attached while the agent held the board: %q", got)
	}
	_ = refused.Close()
	if !tg.Holds(claudeActor, "") {
		t.Fatalf("the agent lost the board to a refused debugger: %+v", tg.Control())
	}
	// The loopback port is the person at this machine, whom nobody signs
	// in as: once the agent lets go of the board, the debugger takes it.
	b.json("POST", "/api/v1/targets/nrf-01/control/release", agent, nil, 200)
	conn, err := net.Dial("tcp", fmt.Sprintf("127.0.0.1:%d", port))
	if err != nil {
		t.Fatal(err)
	}
	g := newGDB(t, conn)
	if got, err := g.ask("m20000000,4"); err != nil || got != "efbeadde" {
		t.Fatalf("the debugger read %q, %v", got, err)
	}
	st := tg.Status()
	if st.Control.Holder == nil || st.Control.Holder.Kind != target.KindHuman {
		t.Fatalf("control after attaching: %+v", st.Control)
	}
	if st.Probe.Debugger == "" {
		t.Fatalf("the status does not say a debugger is attached: %+v", st.Probe)
	}
	// While it is attached, the probe is the person's: reading is refused
	// because of the debugger, changing because they hold the board.
	for _, c := range []struct{ method, path, code string }{
		{"GET", mem, "debugger_attached"},
		{"POST", "/api/v1/targets/nrf-01/probe/halt", "held"},
		{"POST", "/api/v1/targets/nrf-01/probe/reset", "held"},
	} {
		if code, body := b.call(c.method, c.path, "", nil); code != 409 || !strings.Contains(string(body), `"code":"`+c.code+`"`) {
			t.Fatalf("%s %s while a debugger is attached: %d %s", c.method, c.path, code, body)
		}
	}
	// One debugger at a time.
	second, err := net.Dial("tcp", fmt.Sprintf("127.0.0.1:%d", port))
	if err == nil {
		_ = second.SetReadDeadline(time.Now().Add(2 * time.Second))
		if _, err := second.Read(make([]byte, 1)); err == nil {
			t.Fatal("a second debugger got through")
		}
		_ = second.Close()
	}
	// The debugger writes; after it leaves, benchhub sees the change.
	if got, _ := g.ask("M20000000,4:01020304"); got != "OK" {
		t.Fatalf("write through the debugger: %q", got)
	}
	_ = conn.Close()
	deadline := time.Now().Add(5 * time.Second)
	for {
		code, body := b.call("GET", mem, "", nil)
		if code == 200 && strings.Contains(string(body), "01 02 03 04") {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("benchhub did not get the probe back: %d %s", code, body)
		}
		time.Sleep(20 * time.Millisecond)
	}
	if p := tg.Status().Probe; p.Debugger != "" {
		t.Fatalf("still marked as attached: %+v", p)
	}
	evs, _ := tg.Events().Since(0)
	var seen []string
	for _, e := range evs {
		if e.Kind == "probe" && strings.Contains(e.Detail, "debugger") {
			seen = append(seen, e.Detail)
		}
	}
	// Refusals are in the timeline too: GDB only sees the connection
	// closed, so the page's Activity says why.
	if len(seen) != 4 || !strings.HasPrefix(seen[0], "debugger refused: rtt is controlled by agent:claude since ") ||
		seen[1] != "attached a debugger on this machine's GDB port" || seen[2] != "debugger refused: "+target.ErrDebugger.Error() || seen[3] != "detached the debugger on this machine's GDB port" {
		t.Fatalf("timeline: %q", seen)
	}
	if code, body := b.call("GET", "/api/v1/targets/nrf-01/events", "", nil); code != 200 || !strings.Contains(string(body), "debugger refused: rtt is controlled by agent:claude") {
		t.Fatalf("the events do not show the refusal: %d %s", code, body)
	}

	// The board stays with the person at this machine until someone who
	// manages it takes it back.
	b.json("POST", "/api/v1/targets/nrf-01/control/acquire", "", nil, 200)
	// A disconnected device offers no port.
	b.json("POST", "/api/v1/targets/nrf-01/disconnect", "", nil, 200)
	if c, err := net.DialTimeout("tcp", fmt.Sprintf("127.0.0.1:%d", port), time.Second); err == nil {
		_ = c.Close()
		t.Fatal("the GDB port is open although the device is disconnected")
	}
}

// From another computer the debugger comes through benchhub's SSH server,
// which knows who it is. Nothing else can be reached that way.
func TestGDBThroughTheSSHServer(t *testing.T) {
	tools := fakeJLink(t)
	b := newServedBench(t, "127.0.0.1:0", "")
	web := b.app.Settings().Port
	sshPort := freePort(t)
	if code, _, body := b.admin(web, "PATCH", "/api/v1/admin/settings", map[string]any{"ssh": true, "ssh_port": sshPort}); code != 200 {
		t.Fatalf("ssh on: %d %s", code, body)
	}
	if code, _, body := b.admin(web, "POST", "/api/v1/admin/targets", map[string]any{"name": "nrf-01", "consoles": []any{},
		"probe": map[string]any{"device": "nRF54L10_M33", "tools_dir": tools}}); code != 201 {
		t.Fatalf("add: %d %s", code, body)
	}
	b.admin(web, "POST", "/api/v1/targets/nrf-01/connect", nil)
	b.admin(web, "POST", "/api/v1/targets/nrf-01/control/release", nil)
	tg, _ := b.app.Registry.Get("nrf-01")
	waitProbe(t, tg, "ready")

	login := func(user, password string) *ssh.Client {
		c, err := ssh.Dial("tcp", fmt.Sprintf("127.0.0.1:%d", sshPort), &ssh.ClientConfig{
			User: user, Auth: []ssh.AuthMethod{ssh.Password(password)}, HostKeyCallback: ssh.InsecureIgnoreHostKey(), Timeout: 5 * time.Second,
		})
		if err != nil {
			t.Fatalf("login as %s: %v", user, err)
		}
		t.Cleanup(func() { _ = c.Close() })
		return c
	}
	// An agent may not debug over SSH.
	if c, err := login("nrf-01", viewerSecret).Dial("tcp", "gdb:1"); err == nil {
		_ = c.Close()
		t.Fatal("an agent attached a debugger")
	}
	person := login("nrf-01", humanSecret)
	// The tunnel leads to the device's debugger and nowhere else.
	for _, dest := range []string{fmt.Sprintf("127.0.0.1:%d", web), "localhost:22", "example.com:80"} {
		if c, err := person.Dial("tcp", dest); err == nil {
			_ = c.Close()
			t.Fatalf("the SSH server forwarded to %s", dest)
		}
	}
	if c, err := login("no-such-device", humanSecret).Dial("tcp", "gdb:1"); err == nil {
		_ = c.Close()
		t.Fatal("a tunnel to an unknown device was opened")
	}
	conn, err := person.Dial("tcp", "gdb:1")
	if err != nil {
		t.Fatalf("tunnel: %v", err)
	}
	g := newGDB(t, conn)
	if got, err := g.ask("m20000000,4"); err != nil || len(got) != 8 {
		t.Fatalf("read through the tunnel: %q, %v", got, err)
	}
	if h := tg.Status().Control.Holder; h == nil || h.Kind != target.KindHuman {
		t.Fatalf("control: %+v", tg.Status().Control)
	}
	_ = conn.Close()
}

// Host gdb-<core> leads to that core's debugger; plain gdb is the main
// core's.
func TestGDBThroughTheSSHServerToACore(t *testing.T) {
	tools := fakeJLink(t)
	b := newServedBench(t, "127.0.0.1:0", "")
	web := b.app.Settings().Port
	sshPort := freePort(t)
	if code, _, body := b.admin(web, "PATCH", "/api/v1/admin/settings", map[string]any{"ssh": true, "ssh_port": sshPort}); code != 200 {
		t.Fatalf("ssh on: %d %s", code, body)
	}
	if code, _, body := b.admin(web, "POST", "/api/v1/admin/targets", twoCoreDevice(tools)); code != 201 {
		t.Fatalf("add: %d %s", code, body)
	}
	b.admin(web, "POST", "/api/v1/targets/dk/connect", nil)
	b.admin(web, "POST", "/api/v1/targets/dk/control/release", nil)
	tg, _ := b.app.Registry.Get("dk")
	waitProbe(t, tg, "ready")
	waitCore(t, tg, "net", "standby")
	person, err := ssh.Dial("tcp", fmt.Sprintf("127.0.0.1:%d", sshPort), &ssh.ClientConfig{
		User: "dk", Auth: []ssh.AuthMethod{ssh.Password(humanSecret)}, HostKeyCallback: ssh.InsecureIgnoreHostKey(), Timeout: 5 * time.Second,
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = person.Close() })

	_, err = person.Dial("tcp", "gdb-nope:1")
	if err == nil || !strings.Contains(err.Error(), "its cores are: main, net") {
		t.Fatalf("host gdb-nope: %v", err)
	}
	conn, err := person.Dial("tcp", "gdb-net:1")
	if err != nil {
		t.Fatalf("tunnel to net: %v", err)
	}
	if got, err := newGDB(t, conn).ask("?"); err != nil || got == "" {
		t.Fatalf("the debugger on net asked ?: %q, %v", got, err)
	}
	if st := waitCore(t, tg, "net", "ready"); st.Debugger == "" || tg.Status().Probe.Debugger != "" {
		t.Fatalf("debuggers: net %q, main %q", st.Debugger, tg.Status().Probe.Debugger)
	}
	_ = conn.Close()
	// The network core keeps the probe while its debugger is attached.
	for deadline := time.Now().Add(10 * time.Second); waitCore(t, tg, "net", "ready").Debugger != ""; {
		if time.Now().After(deadline) {
			t.Fatal("the network core's debugger never left")
		}
		time.Sleep(20 * time.Millisecond)
	}
	conn, err = person.Dial("tcp", "gdb:1")
	if err != nil {
		t.Fatalf("tunnel to main: %v", err)
	}
	defer conn.Close()
	if got, err := newGDB(t, conn).ask("m20000000,4"); err != nil || len(got) != 8 {
		t.Fatalf("the debugger on main read %q, %v", got, err)
	}
	if tg.Status().Probe.Debugger == "" {
		t.Fatal("host gdb did not reach the main core")
	}
}

// The loopback GDB port is the one place the person at this machine needs
// no login, as before: GDB cannot sign in, and only this machine can
// reach the port.
func TestGDBPortStillLocal(t *testing.T) {
	b, tg, _ := probeBench(t)
	port := gdbPort(t, tg)
	conn, err := net.Dial("tcp", fmt.Sprintf("127.0.0.1:%d", port))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = conn.Close() })
	if got, err := newGDB(t, conn).ask("m20000000,4"); err != nil || len(got) != 8 {
		t.Fatalf("the debugger read %q, %v", got, err)
	}
	if h := tg.Status().Control.Holder; h == nil || !h.Same(auth.LocalAdmin().Actor) {
		t.Fatalf("control while attached: %+v", tg.Status().Control)
	}
	// The page shows who that is, and nobody can sign in as them: a
	// login is the owner's password, and names nobody.
	if code, body := b.call("POST", "/api/v1/login", "", map[string]any{"name": auth.LocalName, "password": adminPassword}); code != http.StatusBadRequest {
		t.Fatalf("signing in as %q: %d %s", auth.LocalName, code, body)
	}
}

// dialGDB attaches a debugger on the loopback GDB port and reads a word,
// returning the read's error: a refused debugger sees its connection
// closed.
func dialGDB(t *testing.T, port int) (*gdb, error) {
	t.Helper()
	conn, err := net.Dial("tcp", fmt.Sprintf("127.0.0.1:%d", port))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = conn.Close() })
	_ = conn.SetReadDeadline(time.Now().Add(5 * time.Second))
	g := newGDB(t, conn)
	if _, err := g.ask("m20000000,4"); err != nil {
		return nil, err
	}
	return g, nil
}

// lastDebuggerEvent is the latest probe event about a debugger.
func lastDebuggerEvent(t *testing.T, tg *target.Target) target.Event {
	t.Helper()
	evs, _ := tg.Events().Since(0)
	for i := len(evs) - 1; i >= 0; i-- {
		if evs[i].Kind == "probe" && strings.Contains(evs[i].Detail, "debugger") {
			return evs[i]
		}
	}
	t.Fatal("no debugger event")
	return target.Event{}
}

// A person of this hub who takes the whole board in the page, then starts
// GDB on the bench PC, debugs as themselves: the loopback port attaches
// as the board's holder, and the timeline says where it came from.
func TestGDBPortAttachesAsThePersonHoldingTheBoard(t *testing.T) {
	b, tg, _ := probeBench(t)
	port := gdbPort(t, tg)
	alice := target.Actor{Kind: target.KindHuman, Name: "alice"}
	b.json("POST", "/api/v1/targets/nrf-01/control/acquire", humanSecret, nil, 200)
	if _, err := dialGDB(t, port); err != nil {
		t.Fatalf("alice's debugger was refused: %v", err)
	}
	if p := tg.Status().Probe; p.Debugger != alice.String() {
		t.Fatalf("the debugger is %q, want %q", p.Debugger, alice.String())
	}
	if !tg.Holds(alice, "") {
		t.Fatalf("alice lost the board: %+v", tg.Control())
	}
	e := lastDebuggerEvent(t, tg)
	if e.Actor == nil || !e.Actor.Same(alice) || e.Detail != "attached a debugger on this machine's GDB port" {
		t.Fatalf("event %+v", e)
	}
}

// In every other case the loopback port is local, which never takes
// anything from anyone: an agent's board is not used in its name. The
// target package's tests cover a person holding one console and a user
// of another hub.
func TestGDBPortIsLocalUnlessAPersonHoldsTheWholeBoard(t *testing.T) {
	b, tg, agent := probeBench(t)
	port := gdbPort(t, tg)
	local := auth.LocalAdmin().Actor
	claude := claudeActor
	for _, c := range []struct {
		name   string
		secret string
		body   any
		holder target.Actor
	}{
		{"an agent holding the whole board", agent, nil, claude},
	} {
		b.json("POST", "/api/v1/targets/nrf-01/control/acquire", c.secret, c.body, 200)
		if g, err := dialGDB(t, port); err == nil {
			_ = g.conn.Close()
			t.Fatalf("%s: a debugger attached", c.name)
		}
		e := lastDebuggerEvent(t, tg)
		if e.Actor == nil || !e.Actor.Same(local) || !strings.HasPrefix(e.Detail, "debugger refused: rtt is controlled by "+c.holder.String()) {
			t.Fatalf("%s: event %+v", c.name, e)
		}
		if !tg.Holds(c.holder, "") || tg.Status().Probe.Debugger != "" {
			t.Fatalf("%s: control changed: %+v", c.name, tg.Control())
		}
		b.json("POST", "/api/v1/targets/nrf-01/control/release", c.secret, nil, 200)
	}
	// Nobody holds the board: local takes it on the fly, as before.
	if _, err := dialGDB(t, port); err != nil {
		t.Fatalf("a debugger on a free board: %v", err)
	}
	if h := tg.Status().Control.Holder; h == nil || !h.Same(local) {
		t.Fatalf("control while attached: %+v", tg.Control())
	}
}
