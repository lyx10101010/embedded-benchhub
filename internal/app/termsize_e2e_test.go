//go:build !windows

package app

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/coder/websocket"

	"github.com/lyx10101010/embedded-benchhub/internal/config"
	"github.com/lyx10101010/embedded-benchhub/internal/fakedev"
	"github.com/lyx10101010/embedded-benchhub/internal/fakessh"
	"github.com/lyx10101010/embedded-benchhub/internal/target"
)

// newShellBench is a bench whose board-01 has an SSH console "shell" on a
// running fake board, connected.
func newShellBench(t *testing.T) *bench {
	t.Helper()
	srv, err := fakessh.Start("root", "board-pw")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(srv.Close)
	b := newBench(t, func(cfg *config.Config, _ *fakedev.Device) {
		cfg.Targets[0].Consoles = append(cfg.Targets[0].Consoles, config.Console{
			Name: "shell", Driver: "ssh", Address: srv.Addr, User: "root", Password: "board-pw", HostKey: srv.Fingerprint, Newline: "\r", Prompt: `# $`,
		})
	})
	shell, err := board(t, b).Console("shell")
	if err != nil {
		t.Fatal(err)
	}
	eventually(t, "the board's shell is open", func() bool { return shell.Status().Connected })
	return b
}

// output reads the stream until its output, from here on, has want in it,
// and returns that output.
func (s *wsStream) output(want string) string {
	s.t.Helper()
	var out strings.Builder
	for !strings.Contains(out.String(), want) {
		mt, data, err := s.conn.Read(s.ctx)
		if err != nil {
			s.t.Fatalf("waiting for %q: %v; got %q", want, err, out.String())
		}
		if mt == websocket.MessageBinary {
			out.Write(data)
			continue
		}
		var m map[string]any
		if json.Unmarshal(data, &m) == nil && m["type"] == "error" {
			s.t.Fatalf("waiting for %q: %v", want, m)
		}
	}
	return out.String()
}

func (s *wsStream) size(cols, rows int) {
	s.t.Helper()
	s.send(map[string]any{"type": "size", "cols": cols, "rows": rows})
}

func (s *wsStream) line(cmd string) {
	s.t.Helper()
	s.send(map[string]any{"type": "input", "data": cmd + "\r"})
}

// The terminal of an SSH console has the size of the window it is shown
// in, so tmux and other full-screen programs fill it.
func TestTerminalFollowsTheWindow(t *testing.T) {
	b := newShellBench(t)
	ctx, cancel := context.WithTimeout(t.Context(), 7*time.Second)
	defer cancel()
	s := b.stream(ctx, humanSecret, "shell")
	s.message("live")
	s.size(201, 61)
	s.line("stty size")
	s.output("\n61 201\r\n")
	s.size(90, 30)
	s.line("stty size")
	s.output("\n30 90\r\n")

	// The board's next session starts with it.
	for _, op := range []string{"disconnect", "connect"} {
		if code, body := b.rest("POST", "/api/v1/targets/board-01/"+op, humanSecret, nil); code != 200 {
			t.Fatalf("%s: %d %v", op, code, body)
		}
	}
	s.output("built-in shell")
	s.line("stty size")
	s.output("\n30 90\r\n")

	// Nonsense is not passed on, and is not worth an error in the page.
	s.size(0, 0)
	s.size(-1, 1<<20)
	s.line("stty size")
	s.output("\n30 90\r\n")
}

// A serial line has no size: the page tells it all the same, and nothing
// comes of it.
func TestSerialConsoleHasNoSize(t *testing.T) {
	b := newBench(t)
	ctx, cancel := context.WithTimeout(t.Context(), 7*time.Second)
	defer cancel()
	s := b.stream(ctx, humanSecret, "uart0")
	s.message("live")
	s.size(100, 40)
	b.dev.Start()
	s.output("root@")
	s.line("echo still-here")
	s.output("\nstill-here")
}

// A page that joins a full-screen program gets it drawn afresh, and the
// screen is left when the session ends under the program.
func TestFullScreenProgramInTheTerminal(t *testing.T) {
	b := newShellBench(t)
	ctx, cancel := context.WithTimeout(t.Context(), 7*time.Second)
	defer cancel()
	s := b.stream(ctx, humanSecret, "shell")
	s.message("live")
	s.size(120, 40)
	s.line("top")
	s.output("top in 120x40")
	s.size(130, 45)
	s.output("top in 130x45")

	second := b.stream(ctx, humanSecret, "shell")
	second.message("live")
	second.size(130, 45)
	second.output("top in 130x45")

	if code, body := b.rest("POST", "/api/v1/targets/board-01/disconnect", humanSecret, nil); code != 200 {
		t.Fatalf("disconnect: %d %v", code, body)
	}
	if out := s.output("\x1b[?1049l"); !strings.Contains(out, "\x1b[?1000l") || !strings.Contains(out, "\x1b[?25h") {
		t.Errorf("the mouse or the cursor stays as the program had it: %q", out)
	}
}

// An agent reads columns, so a narrow window does not cut them while it
// holds the console; the person who types next has their own size again.
func TestAgentsTerminalIsWide(t *testing.T) {
	b := newShellBench(t)
	ctx, cancel := context.WithTimeout(t.Context(), 7*time.Second)
	defer cancel()
	s := b.stream(ctx, humanSecret, "shell")
	s.message("live")
	s.size(80, 24)
	tg := board(t, b)
	cs := b.mcp(agentSecret)
	size := func(want string) {
		t.Helper()
		if out, isErr := call(t, cs, "console_exec", map[string]any{"target": "board-01", "console": "shell", "cmd": "stty size"}); isErr || !strings.Contains(out, want) {
			t.Errorf("the agent's terminal: %v %s, want %s", isErr, out, want)
		}
	}
	if out, isErr := call(t, cs, "acquire_control", map[string]any{"target": "board-01", "consoles": []string{"shell"}}); isErr {
		t.Fatal(out)
	}
	size("24 160")
	s.size(100, 50)
	eventually(t, "the watching person's window counts", func() bool {
		out, _ := call(t, cs, "console_exec", map[string]any{"target": "board-01", "console": "shell", "cmd": "stty size"})
		return strings.Contains(out, "50 160")
	})
	if out, isErr := call(t, cs, "release_control", map[string]any{"target": "board-01"}); isErr {
		t.Fatal(out)
	}
	eventually(t, "the console is free", func() bool { return !tg.Holds(target.Actor{Kind: target.KindAgent, Name: "claude"}, "shell") })
	s.line("")
	s.line("stty size")
	s.output(fmt.Sprintf("\n%d %d\r\n", 50, 100))
}
