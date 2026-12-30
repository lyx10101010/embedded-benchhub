//go:build !windows

package app

import (
	"crypto/ed25519"
	"crypto/rand"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"golang.org/x/crypto/ssh"

	"github.com/lyx10101010/embedded-benchhub/internal/config"
	"github.com/lyx10101010/embedded-benchhub/internal/drivers/serial"
	"github.com/lyx10101010/embedded-benchhub/internal/fakedev"
	"github.com/lyx10101010/embedded-benchhub/internal/fakessh"
)

func newHostKey(t *testing.T) ssh.Signer {
	t.Helper()
	_, key, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	signer, err := ssh.NewSignerFromKey(key)
	if err != nil {
		t.Fatal(err)
	}
	return signer
}

// sshBoard starts a fake board's SSH server with a host key.
func sshBoard(t *testing.T, key ssh.Signer) *fakessh.Server {
	t.Helper()
	srv, err := fakessh.StartWithKey("root", "board-pw", key)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(srv.Close)
	return srv
}

// withShellAt adds the SSH console "shell" at srv, with its key saved.
func withShellAt(srv *fakessh.Server) func(*config.Config, *fakedev.Device) {
	return func(cfg *config.Config, _ *fakedev.Device) {
		cfg.Targets[0].Consoles = append(cfg.Targets[0].Consoles, config.Console{
			Name: "shell", Driver: "ssh", Address: srv.Addr, User: "root", Password: "board-pw", HostKey: srv.Fingerprint, Newline: "\r", Prompt: `# $`,
		})
	}
}

// fakePorts are the serial ports this machine has in a test.
type fakePorts struct {
	mu   sync.Mutex
	list []serial.PortInfo
}

func (f *fakePorts) set(ports ...serial.PortInfo) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.list = ports
}

// replacePorts makes this machine have the serial ports a test sets.
func replacePorts(t *testing.T) *fakePorts {
	f := &fakePorts{}
	old := listPorts
	listPorts = func() ([]serial.PortInfo, error) {
		f.mu.Lock()
		defer f.mu.Unlock()
		return slices.Clone(f.list), nil
	}
	t.Cleanup(func() { listPorts = old })
	return f
}

// wants checks that out has all of want.
func wants(t *testing.T, what, out string, want ...string) {
	t.Helper()
	for _, w := range want {
		if !strings.Contains(out, w) {
			t.Errorf("%s: %q is missing in\n%s", what, w, out)
		}
	}
}

// A board comes back from an upgrade with another IP address, and later
// with another host key. The agent finds the address out and changes it,
// while a human goes on working on the board's serial console.
func TestAgentFollowsABoardToAnotherAddress(t *testing.T) {
	key := newHostKey(t)
	was, now, reinstalled := sshBoard(t, key), sshBoard(t, key), sshBoard(t, newHostKey(t))
	b := newBench(t, withShellAt(was))
	tg := board(t, b)
	shell, _ := tg.Console("shell")
	uart, _ := tg.Console("uart0")
	eventually(t, "the shell is open", func() bool { return shell.Status().Connected })

	cs := b.mcp(agentSecret)
	move := func(args map[string]any) (string, bool) {
		args["console"] = "shell"
		return call(t, cs, "console_address", args)
	}
	out, isErr := move(map[string]any{})
	if isErr || out != "board-01/shell: root@"+was.Addr+"\nsaved host key: "+was.Fingerprint {
		t.Fatalf("showing it without control: %v %s", isErr, out)
	}
	if out, isErr := move(map[string]any{"address": now.Addr}); !isErr || !strings.Contains(out, "[not_holder]") {
		t.Fatalf("without control: %s", out)
	}

	const base = "/api/v1/targets/board-01"
	if code, body := b.rest("POST", base+"/control/acquire", humanSecret, map[string]any{"consoles": []string{"uart0"}}); code != http.StatusOK {
		t.Fatalf("alice takes the serial console: %d %v", code, body)
	}
	if out, isErr := call(t, cs, "acquire_control", map[string]any{"consoles": []string{"shell"}}); isErr {
		t.Fatalf("claude takes the shell: %s", out)
	}
	if out, isErr := move(map[string]any{"address": "admin@" + now.Addr}); !isErr || !strings.Contains(out, "[bad_request]") {
		t.Fatalf("another user: %s", out)
	}
	if out, isErr := move(map[string]any{"port": "/dev/ttyUSB0"}); !isErr || !strings.Contains(out, "[bad_request]") {
		t.Fatalf("a serial port for an SSH console: %s", out)
	}
	if out, isErr := move(map[string]any{"address": was.Addr}); isErr || !strings.Contains(out, "nothing was changed") || !strings.Contains(out, "is open") {
		t.Fatalf("the address it has: %s", out)
	}

	_, before := shell.Ring().Bounds()
	out, isErr = move(map[string]any{"address": now.Addr})
	if isErr {
		t.Fatalf("the new address: %s", out)
	}
	wants(t, "the new address", out, "board-01/shell: root@"+now.Addr+" (was root@"+was.Addr+"), host key unchanged", fmt.Sprintf("connected; new output starts at since=%d", before))
	if out, isErr := call(t, cs, "console_exec", map[string]any{"console": "shell", "cmd": "uname -a"}); isErr || !strings.Contains(out, "Linux sshdev") || now.Sessions() != 1 {
		t.Fatalf("a command on the new address: %s", out)
	}

	// The board got a new key. It is not trusted, and the password does
	// not leave the PC, until the agent says that the key is to go.
	out, isErr = move(map[string]any{"address": reinstalled.Addr})
	if isErr {
		t.Fatalf("an address with another key: %s", out)
	}
	wants(t, "an address with another key", out, "NOT connected: ", "host key mismatch", "another device may have this address now", "change it back")
	if n := reinstalled.Passwords(); n != 0 {
		t.Fatalf("%d passwords were sent to a server with another key", n)
	}
	out, isErr = move(map[string]any{"forget_host_key": true})
	if isErr {
		t.Fatalf("forgetting the key: %s", out)
	}
	wants(t, "forgetting the key", out, "saved host key forgotten: "+was.Fingerprint, "\nconnected; ")
	if strings.Contains(out, "(was ") {
		t.Errorf("only the key changed: %s", out)
	}

	// Saved, with the new key, as a restart would find it.
	saved := func() config.Console {
		cfg, err := config.Load(b.app.cfg.Path)
		if err != nil {
			t.Fatal(err)
		}
		return cfg.Targets[0].Consoles[1]
	}
	eventually(t, "the new key is saved", func() bool { return saved().HostKey == reinstalled.Fingerprint })
	if c := saved(); c.Address != reinstalled.Addr || c.Password != "board-pw" || c.User != "root" {
		t.Errorf("saved %+v", c)
	}
	if strings.Contains(out, "board-pw") {
		t.Error("the password is in the reply")
	}

	// alice noticed nothing, and the timeline says who did what.
	if alice, _ := b.app.Auth.Lookup(humanSecret); !tg.Holds(alice.Actor, "uart0") {
		t.Errorf("alice lost the serial console: %+v", tg.Control())
	}
	evs, _ := tg.Events().Since(0)
	var changes []string
	for _, e := range evs {
		if e.Kind == "port" && e.Console == "uart0" && strings.Contains(e.Detail, "closed") {
			t.Errorf("the serial console was closed: %+v", e)
		}
		if e.Kind == "config" && e.Console == "shell" {
			if e.Actor == nil || e.Actor.Name != "claude" {
				t.Errorf("by whom? %+v", e)
			}
			changes = append(changes, e.Detail)
		}
	}
	if want := []string{
		"SSH address changed to root@" + now.Addr + " (was root@" + was.Addr + ")",
		"SSH address changed to root@" + reinstalled.Addr + " (was root@" + now.Addr + ")",
		"saved SSH host key forgotten: " + was.Fingerprint,
	}; !slices.Equal(changes, want) {
		t.Errorf("timeline:\n%s", strings.Join(changes, "\n"))
	}
	if !uart.Status().Connected {
		t.Error("the serial console is closed")
	}
}

// A disconnected board can be given its new address too: it opens there
// when someone connects it.
func TestAddressOfADisconnectedBoard(t *testing.T) {
	key := newHostKey(t)
	was, now := sshBoard(t, key), sshBoard(t, key)
	b := newDisconnectedBench(t, withShellAt(was))
	cs := b.mcp(agentSecret)
	call(t, cs, "acquire_control", nil)
	out, isErr := call(t, cs, "console_address", map[string]any{"console": "shell", "address": now.Addr})
	if isErr || !strings.Contains(out, "the board is disconnected: connect opens the console there") {
		t.Fatalf("%s", out)
	}
	if out, isErr := call(t, cs, "connect", nil); isErr {
		t.Fatal(out)
	}
	eventually(t, "the shell opens at the new address", func() bool { return now.Sessions() == 1 })
	if was.Sessions() != 0 {
		t.Error("the old address was used")
	}
}

// A USB adapter gets another COM port. The agent sees which ports the PC
// has and who uses them, moves the console, and flashes over the new port.
func TestAgentFollowsABoardToAnotherPort(t *testing.T) {
	setup, state := withEsptool(t)
	ports := replacePorts(t)
	second, err := fakedev.New(time.Second)
	if err != nil {
		t.Skipf("no pty: %v", err)
	}
	defer second.Close()
	b := newBench(t, setup, func(cfg *config.Config, dev *fakedev.Device) {
		cfg.MCPToolsOn = []string{"serial_flash"}
		cfg.Targets = append(cfg.Targets,
			config.Target{Name: "board-02", Consoles: []config.Console{{Name: "uart0", Driver: "serial", Port: "/dev/ttyBUSY"}}},
			config.Target{Name: "hidden-03", Agents: "none", Consoles: []config.Console{{Name: "uart0", Driver: "serial", Port: "/dev/ttySECRET"}}},
			config.Target{Name: "board-04", Consoles: []config.Console{{Name: "uart0", Driver: "serial", Port: "/dev/ttyIDLE"}}})
	})
	usb := func(name string) serial.PortInfo {
		return serial.PortInfo{Name: name, IsUSB: true, VID: "1A86", PID: "7523", Product: "USB Serial"}
	}
	busy, secret, idle := usb("/dev/ttyBUSY"), usb("/dev/ttySECRET"), usb("/dev/ttyIDLE")
	was := usb(b.dev.Path)
	ports.set(was, busy, secret, idle)
	for _, n := range []string{"board-02", "hidden-03"} {
		if code, body := b.rest("POST", "/api/v1/targets/"+n+"/connect", humanSecret, nil); code != http.StatusOK {
			t.Fatalf("connect %s: %d %v", n, code, body)
		}
	}
	cs := b.mcp(agentSecret)
	out, isErr := call(t, cs, "console_address", map[string]any{"target": "board-01"})
	if isErr {
		t.Fatal(out)
	}
	if want := "board-01/uart0: " + b.dev.Path + "\nserial ports of the PC:" +
		"\n  " + b.dev.Path + "  USB Serial (1A86:7523)  this console's port" +
		"\n  /dev/ttyBUSY  USB Serial (1A86:7523)  in use by board-02" +
		"\n  /dev/ttySECRET  USB Serial (1A86:7523)  in use by another board" +
		"\n  /dev/ttyIDLE  USB Serial (1A86:7523)  free, but set for board-04, which is disconnected"; out != want {
		t.Errorf("the ports:\n%s\nwant\n%s", out, want)
	}

	// A port whose driver Windows could not start is nobody's, but no
	// choice either.
	broken := usb("/dev/ttyBROKEN")
	broken.Failed = true
	ports.set(was, broken)
	out, _ = call(t, cs, "console_address", map[string]any{"target": "board-01"})
	wants(t, "a failed driver", out, "/dev/ttyBROKEN  USB Serial (1A86:7523)  not working: Windows has not started its driver")

	// An open port that the system does not list, like a link under
	// /dev/serial/by-id, is there.
	ports.set(busy, secret, idle, usb(second.Path))
	if out, _ := call(t, cs, "console_address", map[string]any{"target": "board-01"}); strings.Contains(out, "not there now") {
		t.Errorf("the port is open: %s", out)
	}

	// Plugged in again: the port has another name.
	_ = b.dev.Close()
	eventually(t, "the old port is gone", func() bool { return !board(t, b).Status().Consoles[0].Connected })
	out, _ = call(t, cs, "console_address", map[string]any{"target": "board-01"})
	wants(t, "after the reboot", out, "board-01/uart0: "+b.dev.Path+" (not there now)", second.Path+"  USB Serial (1A86:7523)  free")

	call(t, cs, "acquire_control", map[string]any{"target": "board-01"})
	for port, want := range map[string]string{
		"/dev/ttyNONE":   "[bad_request] there is no port /dev/ttyNONE on the bench PC: it has /dev/ttyBUSY, ",
		"/dev/ttyBUSY":   "[in_use] /dev/ttyBUSY is in use by device board-02",
		"/dev/ttySECRET": "[in_use] /dev/ttySECRET is in use by another device",
	} {
		if out, isErr := call(t, cs, "console_address", map[string]any{"target": "board-01", "port": port}); !isErr || !strings.HasPrefix(out, want) || strings.Contains(out, "hidden-03") {
			t.Errorf("%s: %s", port, out)
		}
	}
	if out, isErr := call(t, cs, "console_address", map[string]any{"target": "board-01", "address": "10.0.0.9"}); !isErr || !strings.Contains(out, "is a serial port") {
		t.Errorf("an address for a serial console: %s", out)
	}
	out, isErr = call(t, cs, "console_address", map[string]any{"target": "board-01", "port": second.Path})
	if isErr {
		t.Fatal(out)
	}
	wants(t, "the new port", out, "board-01/uart0: "+second.Path+" (was "+b.dev.Path+")\nconnected; new output starts at since=")
	second.Start()
	if out, isErr := call(t, cs, "console_expect", map[string]any{"target": "board-01", "pattern": "U-Boot", "since": 0, "timeout_ms": 5000}); isErr {
		t.Fatalf("nothing from the new port: %s", out)
	}
	if out, isErr := call(t, cs, "esptool", map[string]any{"target": "board-01", "args": []string{"read_flash", "0x0", "0x4", "head.bin"}}); isErr {
		t.Fatal(out)
	}
	if calls, _ := os.ReadFile(filepath.Join(state, "calls")); !strings.HasPrefix(string(calls), "--port "+second.Path+" ") {
		t.Errorf("esptool was run with %q", calls)
	}
	if got := b.savedConfig().Targets[0].Consoles[0]; got.Port != second.Path || got.USBSerial != "" {
		t.Errorf("saved %+v", got)
	}
}

// A console that follows its USB adapter follows the new one.
func TestNewPortOfAConsoleThatFollowsItsAdapter(t *testing.T) {
	ports := replacePorts(t)
	second, err := fakedev.New(time.Second)
	if err != nil {
		t.Skipf("no pty: %v", err)
	}
	defer second.Close()
	b := newBench(t, func(cfg *config.Config, dev *fakedev.Device) {
		cfg.Targets[0].Consoles[0].USBSerial = "A1"
		ports.set(serial.PortInfo{Name: dev.Path, IsUSB: true, SerialNumber: "A1"}, serial.PortInfo{Name: second.Path, IsUSB: true, SerialNumber: "B2"})
	})
	cs := b.mcp(agentSecret)
	call(t, cs, "acquire_control", nil)
	out, isErr := call(t, cs, "console_address", map[string]any{"port": second.Path})
	if isErr {
		t.Fatal(out)
	}
	wants(t, "the new port", out, "board-01/uart0: "+second.Path+" (USB adapter B2) (was "+b.dev.Path+" (USB adapter A1))\nconnected;")
	if got := b.savedConfig().Targets[0].Consoles[0]; got.Port != second.Path || got.USBSerial != "B2" {
		t.Errorf("saved %+v", got)
	}
}

// The owner can keep the tool from agents, and a board that agents may
// only watch keeps its address.
func TestOwnerKeepsAddressesFromAgents(t *testing.T) {
	srv := sshBoard(t, newHostKey(t))
	b := newBench(t, withShellAt(srv))
	names, instructions := b.toolNames()
	if !slices.Contains(names, "console_address") || !strings.Contains(instructions, "forget_host_key") {
		t.Fatalf("not offered: %v", names)
	}
	// Clients cut long instructions short, and an agent that never read of
	// the tool reports that nothing can change an address.
	if i := strings.Index(instructions, "console_address"); i > 1000 {
		t.Errorf("the instructions first name console_address after %d bytes", i)
	}
	srv.Close()
	failing := func() string {
		out := ""
		eventually(t, "the shell does not open", func() bool {
			out, _ = call(t, b.mcp(agentSecret), "status", nil)
			return strings.Contains(out, `"last_error"`)
		})
		return out
	}
	const hint = "\n\nConsole shell does not open. If the board has another address, SSH host key or serial port now, console_address shows and changes it."
	if out := failing(); !strings.HasSuffix(out, hint) {
		t.Errorf("status of a board that moved: %s", out)
	}
	b.agentsAt("view")
	cs := b.mcp(agentSecret)
	for _, args := range []map[string]any{{}, {"console": "shell", "address": "10.0.0.9"}, {"console": "shell", "forget_host_key": true}} {
		if out, isErr := call(t, cs, "console_address", args); !isErr || !strings.HasPrefix(out, "[forbidden]") {
			t.Errorf("an agent that may only watch, %v: %s", args, out)
		}
	}
	b.agentsAt("")
	if code, body := b.admin("PATCH", "/api/v1/admin/settings", map[string]any{"mcp_tools_off": []string{"address"}}); code != http.StatusOK {
		t.Fatalf("turning it off: %d %v", code, body)
	}
	names, instructions = b.toolNames()
	if slices.Contains(names, "console_address") || strings.Contains(instructions, "forget_host_key") {
		t.Errorf("still offered: %v", names)
	}
	if out := failing(); strings.Contains(out, "console_address") {
		t.Errorf("status names a tool that is not offered: %s", out)
	}
	if c := b.savedConfig().Targets[0].Consoles[1]; c.Address != srv.Addr || c.HostKey != srv.Fingerprint {
		t.Errorf("changed to %+v", c)
	}
}

// An agent of another hub may change it as it may flash: when it may
// operate the board and both hubs offer the tool.
func TestMeshConsoleAddress(t *testing.T) {
	key := newHostKey(t)
	was, now := sshBoard(t, key), sshBoard(t, key)
	mb := newMeshBenches(t, line3, map[string]func(*config.Config, *fakedev.Device){"lab-c": withShellAt(was)})
	a, c := mb.hub("lab-a"), mb.hub("lab-c")
	cs := a.mcp(agentSecret)
	tgt := map[string]any{"target": "lab-c/board-01", "console": "shell"}
	with := func(k, v string) map[string]any {
		return map[string]any{"target": tgt["target"], "console": tgt["console"], k: v}
	}
	if out, isErr := call(t, cs, "acquire_control", map[string]any{"target": "lab-c/board-01"}); isErr {
		t.Fatal(out)
	}
	out, isErr := call(t, cs, "console_address", with("address", now.Addr))
	if isErr {
		t.Fatal(out)
	}
	wants(t, "from lab-a", out, "lab-c/board-01/shell: root@"+now.Addr+" (was root@"+was.Addr+"), host key unchanged\nconnected; ")

	off := map[string]any{"mcp_tools_off": []string{"address"}}
	if code, body := c.admin("PATCH", "/api/v1/admin/settings", off); code != http.StatusOK {
		t.Fatalf("off on lab-c: %d %v", code, body)
	}
	eventually(t, "lab-c refuses it", func() bool {
		out, isErr = call(t, cs, "console_address", tgt)
		return isErr && strings.HasPrefix(out, "[tool_off] lab-c does not offer the address tools to agents")
	})
	if code, body := c.admin("PATCH", "/api/v1/admin/settings", map[string]any{"mcp_tools_off": []string{}}); code != http.StatusOK {
		t.Fatalf("on again on lab-c: %d %v", code, body)
	}
	eventually(t, "lab-c offers it again", func() bool { _, isErr = call(t, cs, "console_address", tgt); return !isErr })
	if code, body := a.admin("PATCH", "/api/v1/admin/settings", off); code != http.StatusOK {
		t.Fatalf("off on lab-a: %d %v", code, body)
	}
	if out, isErr := call(t, a.mcp(agentSecret), "console_address", tgt); !isErr || !strings.HasPrefix(out, "[tool_off] the address tools are turned off for agents on this hub") {
		t.Errorf("off on lab-a: %s", out)
	}
}

// An address without a port keeps the old one, and what is no address is
// refused before anything is saved.
func TestNewAddress(t *testing.T) {
	for _, tc := range []struct{ was, to, want string }{
		{"10.0.0.5:22", "10.0.0.9", "10.0.0.9:22"},
		{"10.0.0.5:2222", " 10.0.0.9 ", "10.0.0.9:2222"},
		{"10.0.0.5:2222", "10.0.0.9:22", "10.0.0.9:22"},
		{"10.0.0.5", "gw.example", "gw.example"},
		{"10.0.0.5:22", "2001:db8::9", "[2001:db8::9]:22"},
		{"10.0.0.5:22", "[2001:db8::9]", "[2001:db8::9]:22"},
		{"10.0.0.5:22", "[fe80::1%eth0]:2022", "[fe80::1%eth0]:2022"},
	} {
		if got, err := newAddress(tc.was, tc.to); err != nil || got != tc.want {
			t.Errorf("%s to %q: %q, %v; want %q", tc.was, tc.to, got, err, tc.want)
		}
	}
	for _, to := range []string{"root@10.0.0.9", "10.0.0.9:", "10.0.0.9:ssh", "10.0.0.9:70000", ":22", "ssh://10.0.0.9", "10.0.0.9 -p 22", "a:b:c"} {
		if got, err := newAddress("10.0.0.5:22", to); err == nil {
			t.Errorf("%q was taken as %q", to, got)
		}
	}
}

// What an attempt at the old address or port finds out after the console
// was moved is not saved: neither a key, nor the port of an adapter that
// has the same serial number as the new one, as cheap adapters do.
func TestLateFindingsOfTheOldAddressAreNotSaved(t *testing.T) {
	b := newDisconnectedBench(t, func(cfg *config.Config, _ *fakedev.Device) {
		cfg.Targets[0].Consoles = []config.Console{
			{Name: "uart0", Driver: "serial", Port: "COM5", USBSerial: "0001"},
			{Name: "shell", Driver: "ssh", Address: "10.0.0.5:22", User: "root", Password: "x"},
		}
	})
	replacePorts(t).set(serial.PortInfo{Name: "COM5", IsUSB: true, SerialNumber: "0001"}, serial.PortInfo{Name: "COM9", IsUSB: true, SerialNumber: "0001"})
	cs := b.mcp(agentSecret)
	call(t, cs, "acquire_control", nil)
	for _, args := range []map[string]any{{"console": "uart0", "port": "COM9"}, {"console": "shell", "address": "10.0.0.9"}} {
		if out, isErr := call(t, cs, "console_address", args); isErr {
			t.Fatal(out)
		}
	}
	b.app.movePort("board-01", "uart0", "0001", "COM5", "COM5")
	b.app.pinHostKey("board-01", "shell", "10.0.0.5:22", "SHA256:old")
	saved := b.savedConfig().Targets[0].Consoles
	if saved[0].Port != "COM9" || saved[1].HostKey != "" || saved[1].Address != "10.0.0.9:22" {
		t.Errorf("saved %+v", saved)
	}
	if got := board(t, b).ConsolePort("uart0"); got != "COM9" {
		t.Errorf("the status shows %q", got)
	}

	// The new port is followed when the adapter moves again.
	b.app.movePort("board-01", "uart0", "0001", "COM9", "COM12")
	if got := b.savedConfig().Targets[0].Consoles[0].Port; got != "COM12" {
		t.Errorf("after another move: %q", got)
	}
}
