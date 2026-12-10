//go:build linux || darwin

package main

import (
	"bytes"
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/lyx10101010/embedded-benchhub/internal/app"
	"github.com/lyx10101010/embedded-benchhub/internal/client"
	"github.com/lyx10101010/embedded-benchhub/internal/config"
	"github.com/lyx10101010/embedded-benchhub/internal/drivers/ble"
	"github.com/lyx10101010/embedded-benchhub/internal/fakedev"
	"github.com/lyx10101010/embedded-benchhub/internal/fakessh"
)

const (
	humanToken  = "human-secret-0123456789"
	agentToken  = "agent-secret-0123456789"
	viewerToken = "viewer-secret-0123456789"
)

// agentsView lets the bench's agents only watch board-01, so the agent
// watcher is a watch-only caller.
func agentsView(cfg *config.Config) { cfg.Targets[0].Agents = "view" }

// syncBuffer is a buffer that the command writes and the test reads.
type syncBuffer struct {
	mu sync.Mutex
	b  bytes.Buffer
}

func (s *syncBuffer) Write(p []byte) (int, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.b.Write(p)
}

func (s *syncBuffer) String() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.b.String()
}

// cliBench is a benchhub with one simulated board, and a way to run client
// commands against it.
type cliBench struct {
	t   *testing.T
	url string
	dev *fakedev.Device
}

func newCLIBench(t *testing.T, setup ...func(*config.Config)) *cliBench {
	t.Helper()
	dev, err := fakedev.New(300 * time.Millisecond)
	if err != nil {
		t.Skipf("no pty: %v", err)
	}
	t.Cleanup(func() { _ = dev.Close() })
	relay, err := fakedev.WireTo(dev)
	if err != nil {
		t.Skipf("no pty: %v", err)
	}
	t.Cleanup(func() { _ = relay.Close() })
	cfg := &config.Config{
		// Uploads live next to the configuration; keep them out of the
		// source tree.
		Path:   filepath.Join(t.TempDir(), "benchhub.yaml"),
		Listen: "127.0.0.1:0",
		LogDir: filepath.Join(t.TempDir(), "logs"),
		// alice owns the hub; the agents may operate board-01.
		Owner: config.Owner{Name: "alice", Token: humanToken},
		Agents: []config.Agent{
			{ID: "c1a0dec1a0dec1a0dec1a0dec1a0dec1", Name: "claude", Token: agentToken},
			{ID: "3a7c43a7c43a7c43a7c43a7c43a7c43a", Name: "watcher", Token: viewerToken},
		},
		Targets: []config.Target{{
			Name: "board-01",
			Consoles: []config.Console{{
				Name: "uart0", Driver: "serial", Port: dev.Path, Baud: 57600, Newline: `\r`,
				Prompt: `(\S+@[^:\s]+:[^#$]*[#$] |[\w.-]+ # )$`,
			}},
			Power: &config.Power{Driver: config.PowerLCUS, Port: relay.Path, CycleMS: 200},
		}},
	}
	for _, f := range setup {
		f(cfg)
	}
	a, err := app.New(cfg, "test", nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(a.Close)
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)
	a.Start(ctx)
	srv := httptest.NewServer(a.Handler())
	t.Cleanup(srv.Close)
	dev.Start()
	return &cliBench{t: t, url: srv.URL, dev: dev}
}

// run runs one client command with token; "" sends no credential at all.
func (b *cliBench) run(token string, args ...string) (code int, stdout, stderr string) {
	b.t.Helper()
	var out, errOut syncBuffer
	c := &cli{stdin: strings.NewReader(""), stdout: &out, stderr: &errOut, getenv: func(k string) string {
		return map[string]string{"BENCHHUB_URL": b.url, "BENCHHUB_TOKEN": token}[k]
	}}
	code = c.run(args[0], args[1:])
	return code, out.String(), errOut.String()
}

func (b *cliBench) waitShell() {
	b.t.Helper()
	deadline := time.Now().Add(8 * time.Second)
	for {
		_, out, _ := b.run(viewerToken, "read", "-wait", "200ms", "board-01")
		if strings.Contains(out, "root@OpenWrt:/#") {
			return
		}
		if time.Now().After(deadline) {
			b.t.Fatalf("shell never came up: %q", out)
		}
	}
}

func TestClientCommands(t *testing.T) {
	b := newCLIBench(t)

	code, out, _ := b.run(viewerToken, "list")
	if code != exitOK || !strings.Contains(out, "board-01") || !strings.Contains(out, "uart0") {
		t.Fatalf("list: %d %q", code, out)
	}
	if code, out, errOut := b.run(humanToken, "connect", "board-01"); code != exitOK || !strings.Contains(out, "board-01: connected") {
		t.Fatalf("connect: %d %q %q", code, out, errOut)
	}
	b.waitShell()

	// Denials keep the server's reasons and get their own exit code.
	if code, _, errOut := b.run(agentToken, "exec", "board-01", "uname", "-a"); code != exitRefused || !strings.Contains(errOut, "control") {
		t.Fatalf("exec without control: %d %q", code, errOut)
	}
	// No credential: the bench machine is nobody special, and is told to
	// sign in.
	if code, out, errOut := b.run("", "list"); code != exitError || out != "" || !strings.Contains(errOut, "run benchhub login (or set BENCHHUB_TOKEN)") {
		t.Fatalf("list without a credential: %d %q %q", code, out, errOut)
	}
	if code, _, errOut := b.run("wrong-token", "list"); code != exitError || !strings.Contains(errOut, "BENCHHUB_TOKEN") {
		t.Fatalf("wrong token: %d %q", code, errOut)
	}
	if code, _, errOut := b.run(agentToken, "status", "no-such-board"); code != exitError || !strings.Contains(errOut, "no-such-board") {
		t.Fatalf("unknown device: %d %q", code, errOut)
	}
	if code, _, _ := b.run(agentToken, "exec", "board-01"); code != exitUsage {
		t.Fatalf("exec without a command: %d", code)
	}

	if code, out, errOut := b.run(agentToken, "take", "board-01"); code != exitOK || !strings.Contains(out, "agent claude") {
		t.Fatalf("take: %d %q %q", code, out, errOut)
	}
	if code, out, errOut := b.run(agentToken, "exec", "board-01", "uname", "-a"); code != exitOK || !strings.HasPrefix(out, "Linux OpenWrt") || !strings.HasSuffix(out, "\n") {
		t.Fatalf("exec: %d %q %q", code, out, errOut)
	}
	if code, out, _ := b.run(agentToken, "exec", "-json", "-console", "uart0", "board-01", "printf abc"); code != exitOK || !strings.Contains(out, `"output": "abc"`) {
		t.Fatalf("exec -json: %d %q", code, out)
	}
	if code, out, _ := b.run(viewerToken, "status", "board-01"); code != exitOK || !strings.Contains(out, "control: agent claude") || !strings.Contains(out, "open") {
		t.Fatalf("status: %d %q", code, out)
	}
	// A command that does not return in time: what it printed is shown.
	// The board takes longer than this to boot again.
	code, out, errOut := b.run(agentToken, "exec", "-timeout", "100ms", "board-01", "reboot")
	if code != exitTimeout || !strings.Contains(out, "Restarting system") {
		t.Fatalf("timeout: %d %q %q", code, out, errOut)
	}
	if code, out, _ := b.run(agentToken, "release", "board-01"); code != exitOK || !strings.Contains(out, "free") {
		t.Fatalf("release: %d %q", code, out)
	}
}

// TestAttach types into a console like a terminal program and leaves with
// the menu key.
func TestAttach(t *testing.T) {
	// A second console shows that t takes this one only.
	b := newCLIBench(t, withShellConsole(t), agentsView)
	b.run(humanToken, "connect", "board-01")
	b.waitShell()

	keys, keyboard := io.Pipe()
	var out, errOut syncBuffer
	c := &cli{stdin: keys, stdout: &out, stderr: &errOut, getenv: func(k string) string {
		return map[string]string{"BENCHHUB_URL": b.url, "BENCHHUB_TOKEN": humanToken}[k]
	}}
	done := make(chan int, 1)
	go func() { done <- c.run("attach", []string{"board-01"}) }()
	waitFor := func(buf *syncBuffer, want string) {
		t.Helper()
		deadline := time.Now().Add(5 * time.Second)
		for !strings.Contains(buf.String(), want) {
			if time.Now().After(deadline) {
				t.Fatalf("never saw %q in %q (notices: %q)", want, buf.String(), errOut.String())
			}
			time.Sleep(10 * time.Millisecond)
		}
	}
	waitFor(&out, ":/# ") // the history, as the device printed it
	_, _ = keyboard.Write([]byte("echo typed-$((1))\r"))
	waitFor(&out, "typed-$((1))\r\ntyped-")
	// Typing took this console for the person, as in the browser.
	waitFor(&errOut, "control: uart0=human alice")
	waitFor(&errOut, "t takes this console, w the whole board, r releases")
	_, _ = keyboard.Write([]byte{escapeKey, 'r'})
	waitFor(&errOut, "control: free")
	// w takes the whole board, which the text shows as one holder.
	_, _ = keyboard.Write([]byte{escapeKey, 'w'})
	waitFor(&errOut, "control: human alice")
	_, _ = keyboard.Write([]byte{escapeKey, 'r'})
	deadline := time.Now().Add(5 * time.Second)
	for strings.Count(errOut.String(), "control: free") < 2 {
		if time.Now().After(deadline) {
			t.Fatalf("r did not release the board: %q", errOut.String())
		}
		time.Sleep(10 * time.Millisecond)
	}
	// t takes only this console.
	_, _ = keyboard.Write([]byte{escapeKey, 't'})
	for strings.Count(errOut.String(), "control: uart0=human alice") < 2 {
		if time.Now().After(deadline) {
			t.Fatalf("t did not take the console: %q", errOut.String())
		}
		time.Sleep(10 * time.Millisecond)
	}
	_, _ = keyboard.Write([]byte{escapeKey, 'r'})
	_, _ = keyboard.Write([]byte{escapeKey, 'q'})
	select {
	case code := <-done:
		if code != exitOK {
			t.Fatalf("attach exit code %d: %q", code, errOut.String())
		}
	case <-time.After(5 * time.Second):
		t.Fatal("attach did not quit")
	}

	// A watch-only token sees the output and cannot type.
	keys, keyboard = io.Pipe()
	var out2, errOut2 syncBuffer
	c = &cli{stdin: keys, stdout: &out2, stderr: &errOut2, getenv: func(k string) string {
		return map[string]string{"BENCHHUB_URL": b.url, "BENCHHUB_TOKEN": viewerToken}[k]
	}}
	go func() { done <- c.run("attach", []string{"board-01"}) }()
	waitFor(&out2, "typed-")
	_, _ = keyboard.Write([]byte("x"))
	waitFor(&errOut2, "[benchhub] ")
	deadline = time.Now().Add(5 * time.Second)
	for !strings.Contains(strings.ToLower(errOut2.String()), "watch") && !strings.Contains(errOut2.String(), "read") {
		if time.Now().After(deadline) {
			t.Fatalf("viewer typing was not refused: %q", errOut2.String())
		}
		time.Sleep(10 * time.Millisecond)
	}
	_ = keyboard.Close()
	<-done
}

// An agent that may only watch a board is refused what needs operate,
// with the exit code of a refusal.
func TestWatchOnlyAgent(t *testing.T) {
	b := newCLIBench(t, agentsView)
	b.run(humanToken, "connect", "board-01")
	b.waitShell()
	if code, out, errOut := b.run(viewerToken, "list"); code != exitOK || !strings.Contains(out, "board-01") {
		t.Fatalf("list: %d %q %q", code, out, errOut)
	}
	if code, _, errOut := b.run(viewerToken, "take", "board-01"); code != exitRefused {
		t.Fatalf("a watch-only agent took control: %d %q", code, errOut)
	}
	if code, _, errOut := b.run(viewerToken, "power", "board-01", "cycle"); code != exitRefused {
		t.Fatalf("a watch-only agent cycled the power: %d %q", code, errOut)
	}
	file := filepath.Join(t.TempDir(), "x.bin")
	if err := os.WriteFile(file, []byte("x"), 0o644); err != nil {
		t.Fatal(err)
	}
	if code, _, errOut := b.run(viewerToken, "send", "board-01", file); code != exitRefused {
		t.Fatalf("a watch-only agent sent a file: %d %q", code, errOut)
	}
}

func TestPowerCommand(t *testing.T) {
	b := newCLIBench(t)
	b.run(humanToken, "connect", "board-01")
	b.waitShell()
	if code, out, errOut := b.run(viewerToken, "power", "board-01"); code != exitOK || !strings.Contains(out, "power unknown") {
		t.Fatalf("status: %d %q %q", code, out, errOut)
	}
	if code, _, errOut := b.run(agentToken, "power", "board-01", "off"); code != exitRefused || !strings.Contains(errOut, "control") {
		t.Fatalf("an agent without control: %d %q", code, errOut)
	}
	if code, _, errOut := b.run(agentToken, "power", "board-01", "sideways"); code != exitUsage || !strings.Contains(errOut, "on, off, cycle or status") {
		t.Fatalf("unknown operation: %d %q", code, errOut)
	}
	b.run(agentToken, "take", "board-01")
	boots := b.dev.Boots()
	if code, out, errOut := b.run(agentToken, "power", "-off", "100ms", "board-01", "cycle"); code != exitOK || !strings.Contains(out, "board-01: power on") {
		t.Fatalf("cycle: %d %q %q", code, out, errOut)
	}
	deadline := time.Now().Add(3 * time.Second)
	for b.dev.Boots() == boots && time.Now().Before(deadline) {
		time.Sleep(10 * time.Millisecond)
	}
	if b.dev.Boots() != boots+1 {
		t.Fatal("the board did not restart")
	}
	if code, out, _ := b.run(agentToken, "power", "-json", "board-01", "off"); code != exitOK || !strings.Contains(out, `"state": "off"`) {
		t.Fatalf("off: %d %q", code, out)
	}
	if code, out, _ := b.run(agentToken, "power", "board-01", "on"); code != exitOK || !strings.Contains(out, "power on") {
		t.Fatalf("on: %d %q", code, out)
	}
}

func TestSendCommand(t *testing.T) {
	b := newCLIBench(t)
	b.run(humanToken, "connect", "board-01")
	b.waitShell()
	file := filepath.Join(t.TempDir(), "uImage.bin")
	want := bytes.Repeat([]byte{0x00, 0x01, 0x0D, '#', 0xFF, 'x'}, 2000)
	if err := os.WriteFile(file, want, 0o644); err != nil {
		t.Fatal(err)
	}
	if code, _, errOut := b.run(agentToken, "send", "-command", "loadb", "board-01", file); code != exitRefused || !strings.Contains(errOut, "control") {
		t.Fatalf("an agent without control: %d %q", code, errOut)
	}
	if code, _, errOut := b.run(agentToken, "send", "board-01", filepath.Join(t.TempDir(), "missing.bin")); code != exitError || !strings.Contains(errOut, "missing.bin") {
		t.Fatalf("a missing file: %d %q", code, errOut)
	}
	if code, _, _ := b.run(agentToken, "send", "board-01"); code != exitUsage {
		t.Fatalf("no file: %d", code)
	}
	// Into the bootloader: restart the board and answer the countdown.
	b.run(agentToken, "take", "board-01")
	b.dev.SetPower(false)
	b.dev.SetPower(true)
	deadline := time.Now().Add(5 * time.Second)
	for {
		_, out, _ := b.run(agentToken, "read", "-bytes", "200", "board-01")
		if strings.HasSuffix(strings.TrimRight(out, " \n"), "MT7628 #") {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("no bootloader prompt: %q", out)
		}
		b.run(agentToken, "exec", "-timeout", "50ms", "-prompt", "never", "board-01", "4")
	}
	code, out, errOut := b.run(agentToken, "send", "-protocol", "ymodem", "-command", "loady", "board-01", file)
	if code != exitOK || !strings.Contains(out, "sent uImage.bin: 12000 bytes") {
		t.Fatalf("send: %d %q %q", code, out, errOut)
	}
	if name, got := b.dev.Loaded(); name != "uImage.bin" || !bytes.Equal(got, want) {
		t.Fatalf("the board has %q with %d bytes", name, len(got))
	}
	if code, out, errOut := b.run(agentToken, "send", "-json", "-command", "loadb", "board-01", file); code != exitOK || !strings.Contains(out, `"bytes": 12000`) {
		t.Fatalf("send -json: %d %q %q", code, out, errOut)
	}
}

func TestPutAndGetCommands(t *testing.T) {
	dir := t.TempDir()
	srv, err := fakessh.StartWith(fakessh.Options{User: "root", Password: "board-pw", ExecDir: dir})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(srv.Close)
	b := newCLIBench(t, func(cfg *config.Config) {
		cfg.Targets[0].Consoles = append(cfg.Targets[0].Consoles, config.Console{
			Name: "shell", Driver: config.DriverSSH, Address: srv.Addr, User: "root", Password: "board-pw"})
	})
	b.run(humanToken, "connect", "board-01")
	b.waitShell()
	for deadline := time.Now().Add(5 * time.Second); ; {
		if _, out, _ := b.run(viewerToken, "read", "-console", "shell", "-wait", "200ms", "board-01"); strings.Contains(out, fakessh.Prompt) {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("the SSH console never came up")
		}
	}
	local := filepath.Join(t.TempDir(), "app.new")
	want := bytes.Repeat([]byte{0x7f, 'E', 'L', 'F', 0x00, '\n'}, 3000)
	if err := os.WriteFile(local, want, 0o644); err != nil {
		t.Fatal(err)
	}
	remote := filepath.Join(dir, "app")
	if code, _, errOut := b.run(agentToken, "put", "board-01", local, remote); code != exitRefused || !strings.Contains(errOut, "control") {
		t.Fatalf("an agent without control: %d %q", code, errOut)
	}
	if code, _, _ := b.run(agentToken, "put", "board-01", local); code != exitUsage {
		t.Fatalf("no remote path: %d", code)
	}
	// The SSH console is found: the first console is the serial one.
	b.run(agentToken, "take", "board-01", "shell")
	code, out, errOut := b.run(agentToken, "put", "-mode", "755", "board-01", local, remote)
	if code != exitOK || !strings.Contains(out, remote+": 18000 bytes") {
		t.Fatalf("put: %d %q %q", code, out, errOut)
	}
	if fi, err := os.Stat(remote); err != nil || fi.Mode().Perm() != 0o755 {
		t.Fatalf("on the device: %v %v", fi, err)
	}
	back := filepath.Join(t.TempDir(), "back")
	if code, out, errOut := b.run(agentToken, "get", "board-01", remote, back); code != exitOK || !strings.Contains(out, "18000 bytes") {
		t.Fatalf("get: %d %q %q", code, out, errOut)
	}
	if got, _ := os.ReadFile(back); !bytes.Equal(got, want) {
		t.Fatalf("got %d bytes", len(got))
	}
	if code, out, _ := b.run(agentToken, "get", "board-01", remote, "-"); code != exitOK || out != string(want) {
		t.Fatalf("get to stdout: %d, %d bytes", code, len(out))
	}
	// A failed copy leaves no file behind.
	missing := filepath.Join(t.TempDir(), "missing")
	if code, _, errOut := b.run(agentToken, "get", "board-01", filepath.Join(dir, "none"), missing); code != exitError || !strings.Contains(errOut, "no such file") {
		t.Fatalf("a missing file: %d %q", code, errOut)
	}
	if entries, _ := os.ReadDir(filepath.Dir(missing)); len(entries) != 0 {
		t.Fatalf("left behind: %v", entries)
	}
	if code, _, errOut := b.run(agentToken, "get", "-console", "uart0", "board-01", remote, back); code != exitError || !strings.Contains(errOut, "SSH") {
		t.Fatalf("a serial console: %d %q", code, errOut)
	}
}

// TestMain lets this test binary stand in for esptool.
func TestMain(m *testing.M) {
	if os.Getenv(fakedev.EnvEsptool) != "" && strings.HasPrefix(filepath.Base(os.Args[0]), "esptool") {
		os.Exit(fakedev.Esptool(os.Args[1:]))
	}
	os.Exit(m.Run())
}

func TestFlashCommand(t *testing.T) {
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	prog := filepath.Join(t.TempDir(), "esptool")
	if err := os.Symlink(exe, prog); err != nil {
		t.Fatal(err)
	}
	state := t.TempDir()
	t.Setenv(fakedev.EnvEsptool, state)
	b := newCLIBench(t, func(cfg *config.Config) {
		cfg.Targets[0].Consoles[0].Flash = &config.Flash{Tool: config.FlashEsptool, Program: prog}
	})
	if code, _, errOut := b.run(humanToken, "connect", "board-01"); code != exitOK {
		t.Fatalf("connect: %d %q", code, errOut)
	}
	b.run(humanToken, "release", "board-01")
	boot, appBin := filepath.Join(t.TempDir(), "bootloader.bin"), filepath.Join(t.TempDir(), "app.bin")
	for f, data := range map[string]string{boot: "BOOT", appBin: "APP"} {
		if err := os.WriteFile(f, []byte(data), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	for _, bad := range [][]string{
		{"flash", "board-01"},
		{"flash", "board-01", "0x0"},
		{"flash", "board-01", "0x0", boot, "0x10000"},
	} {
		if code, _, _ := b.run(humanToken, bad...); code != exitUsage {
			t.Fatalf("%v: exit code %d", bad, code)
		}
	}
	if code, _, errOut := b.run(viewerToken, "flash", "board-01", "0x0", boot); code != exitRefused {
		t.Fatalf("a viewer flashed: %d %q", code, errOut)
	}
	// Agents may not flash until the bench's owner allows it.
	b.run(agentToken, "take", "board-01")
	if code, _, errOut := b.run(agentToken, "flash", "board-01", "0x0", boot); code != exitRefused || !strings.Contains(errOut, "Settings") {
		t.Fatalf("an agent flashed while it is off: %d %q", code, errOut)
	}
	b.run(agentToken, "release", "board-01")
	// A person takes control by flashing, as by typing.
	if code, _, errOut := b.run(humanToken, "flash", "board-01", "0x0", filepath.Join(t.TempDir(), "missing.bin")); code != exitError || !strings.Contains(errOut, "missing.bin") {
		t.Fatalf("a missing file: %d %q", code, errOut)
	}
	code, out, errOut := b.run(humanToken, "flash", "board-01", "0x0", boot, "0x10000", appBin)
	if code != exitOK || !strings.Contains(out, "Hash of data verified.") || !strings.Contains(out, "flashed") {
		t.Fatalf("flash: %d %q %q", code, out, errOut)
	}
	if got, _ := os.ReadFile(filepath.Join(state, "flash-0x10000.bin")); string(got) != "APP" {
		t.Fatalf("flashed %q", got)
	}
	t.Setenv(fakedev.EnvEsptoolFail, "No serial data received.")
	if code, _, errOut := b.run(humanToken, "flash", "-erase-all", "board-01"); code != exitError || !strings.Contains(errOut, "No serial data received.") {
		t.Fatalf("a failed flash: %d %q", code, errOut)
	}
}

func TestBLEScanCommand(t *testing.T) {
	radio := fakedev.NewRadio(fakedev.NewPeripheral("SimSensor", "C0:00:00:00:00:01"), fakedev.NewPeripheral("", "C0:00:00:00:00:02"))
	old := app.BLEAdapter
	app.BLEAdapter = func() ble.Adapter { return radio }
	t.Cleanup(func() { app.BLEAdapter = old })
	b := newCLIBench(t)
	code, out, errOut := b.run(humanToken, "ble", "scan")
	if code != exitOK || !strings.Contains(out, "C0:00:00:00:00:01   -48 dBm  SimSensor\n") || !strings.Contains(out, "C0:00:00:00:00:02   -48 dBm\n") {
		t.Fatalf("ble scan: %d %q %q", code, out, errOut)
	}
	if code, out, _ := b.run(humanToken, "ble", "-json", "-seconds", "2", "-name", "sim", "scan"); code != exitOK || !strings.Contains(out, `"name": "SimSensor"`) || strings.Contains(out, "C0:00:00:00:00:02") {
		t.Fatalf("ble scan -json -name: %d %q", code, out)
	}
	if code, out, _ := b.run(humanToken, "ble", "-service", "180d", "scan"); code != exitOK || !strings.Contains(out, "no Bluetooth LE device") {
		t.Fatalf("ble scan -service: %d %q", code, out)
	}
	// Agents need the owner's leave, on the command line too.
	if code, _, errOut := b.run(agentToken, "ble", "scan"); code == exitOK || !strings.Contains(errOut, "Bluetooth LE is turned off for agents") {
		t.Fatalf("an agent scanned: %d %q", code, errOut)
	}
	if code, _, _ := b.run(viewerToken, "ble"); code != exitUsage {
		t.Fatalf("ble without a command: %d", code)
	}
	if code, _, errOut := b.run(humanToken, "ble", "connect"); code != exitUsage || !strings.Contains(errOut, "use scan") {
		t.Fatalf("ble connect: %d %q", code, errOut)
	}
	if code, _, _ := b.run("wrong-token-0123456789", "ble", "scan"); code == exitOK {
		t.Fatal("ble scan with a wrong token worked")
	}
	if code, _, _ := b.run(humanToken, "ble", "-seconds", "600", "scan"); code == exitOK {
		t.Fatal("a ten-minute scan was accepted")
	}
}

func TestControlTextPartial(t *testing.T) {
	x := &client.Actor{Kind: "agent", Name: "x"}
	y := &client.Actor{Kind: "human", Name: "yan"}
	for _, tc := range []struct {
		name string
		c    client.Control
		want string
	}{
		{"free", client.Control{State: "free", Consoles: []client.ConsoleControl{{Name: "uart", State: "free"}}}, "free"},
		{"no state", client.Control{}, "free"},
		{"whole board", client.Control{State: "agent", Holder: x}, "agent x"},
		{"one console", client.Control{State: "partial", Consoles: []client.ConsoleControl{
			{Name: "uart", State: "free"}, {Name: "shell", State: "agent", Holder: x},
		}}, "shell=agent x"},
		{"two holders in board order", client.Control{State: "partial", Consoles: []client.ConsoleControl{
			{Name: "uart", State: "human", Holder: y}, {Name: "gps", State: "free"}, {Name: "shell", State: "agent", Holder: x},
		}}, "uart=human yan, shell=agent x"},
		{"a holder the viewer may not see", client.Control{State: "partial", Consoles: []client.ConsoleControl{
			{Name: "uart", State: "human"}, {Name: "shell", State: "agent", Holder: x},
		}}, "uart=human, shell=agent x"},
		{"partial without consoles", client.Control{State: "partial"}, "partial"},
	} {
		if got := controlText(tc.c); got != tc.want {
			t.Errorf("%s: %q, want %q", tc.name, got, tc.want)
		}
	}
}

// withShellConsole gives board-01 a second console, shell, on another
// simulated device.
func withShellConsole(t *testing.T) func(*config.Config) {
	return func(cfg *config.Config) {
		second, err := fakedev.New(time.Second)
		if err != nil {
			t.Skipf("no pty: %v", err)
		}
		t.Cleanup(func() { _ = second.Close() })
		t0 := &cfg.Targets[0]
		t0.Consoles = append(t0.Consoles, config.Console{Name: "shell", Driver: "serial", Port: second.Path, Baud: 57600, Newline: `\r`})
	}
}

// take and release name consoles; without any they act on the whole board.
func TestTakeAndReleaseConsoles(t *testing.T) {
	b := newCLIBench(t, withShellConsole(t))

	if code, out, errOut := b.run(humanToken, "take", "board-01", "shell"); code != exitOK || strings.TrimSpace(out) != "board-01: control: shell=human alice" {
		t.Fatalf("take shell: %d %q %q", code, out, errOut)
	}
	// Someone who only operates cannot take what a manager holds, and the
	// refusal says which console.
	if code, _, errOut := b.run(agentToken, "take", "board-01", "shell"); code != exitRefused || !strings.Contains(errOut, "shell") {
		t.Fatalf("agent took shell: %d %q", code, errOut)
	}
	if code, out, errOut := b.run(agentToken, "take", "board-01", "uart0"); code != exitOK || strings.TrimSpace(out) != "board-01: control: uart0=agent claude, shell=human alice" {
		t.Fatalf("take uart0: %d %q %q", code, out, errOut)
	}
	if code, out, _ := b.run(humanToken, "take", "-json", "board-01", "shell"); code != exitOK || !strings.Contains(out, `"consoles"`) || !strings.Contains(out, `"partial"`) {
		t.Fatalf("take -json: %d %q", code, out)
	}
	if code, _, errOut := b.run(humanToken, "take", "board-01", "nope"); code != exitError || !strings.Contains(errOut, "nope") {
		t.Fatalf("take unknown console: %d %q", code, errOut)
	}
	if code, out, errOut := b.run(humanToken, "release", "board-01", "shell"); code != exitOK || strings.TrimSpace(out) != "board-01: control: uart0=agent claude" {
		t.Fatalf("release shell: %d %q %q", code, out, errOut)
	}
	if code, out, _ := b.run(agentToken, "release", "board-01"); code != exitOK || strings.TrimSpace(out) != "board-01: control: free" {
		t.Fatalf("release everything: %d %q", code, out)
	}
	if code, out, _ := b.run(humanToken, "take", "board-01"); code != exitOK || strings.TrimSpace(out) != "board-01: control: human alice" {
		t.Fatalf("take the board: %d %q", code, out)
	}
	if code, _, errOut := b.run(humanToken, "take"); code != exitUsage {
		t.Fatalf("take without a device: %d %q", code, errOut)
	}
}

// list shows the boards of other hubs after this hub's, under a line
// that names each hub and how far it is.
// Every client command the usage lists reaches the client: main sends
// only the commands in clientCommands there.
func TestUsageClientCommandsAreDispatched(t *testing.T) {
	_, client, ok := strings.Cut(usage, "Client commands talk")
	if !ok {
		t.Fatal("the usage has no client commands")
	}
	cmd := regexp.MustCompile(`(?m)^  benchhub ([a-z]+)`)
	found := 0
	for _, m := range cmd.FindAllStringSubmatch(client, -1) {
		found++
		if !clientCommands[m[1]] {
			t.Errorf("benchhub %s is in the usage but not in clientCommands", m[1])
		}
	}
	if found < 10 {
		t.Fatalf("found only %d client commands in the usage", found)
	}
}

// list's flags become the listing's query, which the server filters by.
func TestListFilterFlags(t *testing.T) {
	var query string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		query = r.URL.RawQuery
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, `[]`)
	}))
	defer srv.Close()
	var out, errOut syncBuffer
	c := &cli{stdin: strings.NewReader(""), stdout: &out, stderr: &errOut, getenv: func(k string) string {
		return map[string]string{"BENCHHUB_URL": srv.URL}[k]
	}}
	if code := c.run("list", []string{"-match", "router gw", "-hub", "lab-c", "-local", "-connected"}); code != exitOK {
		t.Fatalf("list: %d %q", code, errOut.String())
	}
	if query != "connected=1&hub=lab-c&local=1&match=router+gw" {
		t.Fatalf("query %q", query)
	}
}

func TestListGroupsByHub(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/api/v1/targets" {
			http.NotFound(w, r)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, `[
			{"name":"board-01","connected":true,"control":{"state":"free"},"consoles":[{"name":"uart0","connected":true}]},
			{"name":"lab-c/board","connected":false,"hub":"lab-c","path":["lab-b","lab-c"],"control":{"state":"free"},"consoles":[{"name":"uart","connected":false}]},
			{"name":"lab-d/imx","connected":false,"hub":"lab-d","path":["lab-d"],"control":{"state":"free"},"consoles":[]}]`)
	}))
	defer srv.Close()
	var out, errOut syncBuffer
	c := &cli{stdin: strings.NewReader(""), stdout: &out, stderr: &errOut, getenv: func(k string) string {
		return map[string]string{"BENCHHUB_URL": srv.URL}[k]
	}}
	if code := c.run("list", nil); code != exitOK {
		t.Fatalf("list: %d %q", code, errOut.String())
	}
	lines := strings.Split(strings.TrimRight(out.String(), "\n"), "\n")
	if len(lines) != 6 {
		t.Fatalf("list:\n%s", out.String())
	}
	if !strings.HasPrefix(lines[0], "DEVICE") || !strings.HasPrefix(lines[1], "board-01 ") ||
		lines[2] != "lab-c (2 hops)" || !strings.HasPrefix(lines[3], "lab-c/board ") ||
		lines[4] != "lab-d (1 hop)" || !strings.HasPrefix(lines[5], "lab-d/imx ") {
		t.Fatalf("list:\n%s", out.String())
	}
	// One table: the columns line up across hubs.
	if strings.Index(lines[1], "yes") != strings.Index(lines[3], "no") {
		t.Fatalf("columns do not line up:\n%s", out.String())
	}
}
