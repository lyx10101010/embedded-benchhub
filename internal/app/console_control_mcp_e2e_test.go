//go:build !windows

package app

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/lyx10101010/embedded-benchhub/internal/config"
	"github.com/lyx10101010/embedded-benchhub/internal/fakedev"
	"github.com/lyx10101010/embedded-benchhub/internal/target"
)

// withBootedShell gives board-01 a second console, shell, on a simulated
// device that boots into its shell by itself and has the first console's
// prompt. The first console is uart0.
func withBootedShell(t *testing.T) func(*config.Config, *fakedev.Device) {
	return func(cfg *config.Config, _ *fakedev.Device) {
		second, err := fakedev.New(100 * time.Millisecond)
		if err != nil {
			t.Skipf("no pty: %v", err)
		}
		t.Cleanup(func() { _ = second.Close() })
		second.Start()
		cfg.Targets[0].Consoles = append(cfg.Targets[0].Consoles, config.Console{
			Name: "shell", Driver: "serial", Port: second.Path, Baud: 57600, Newline: `\r`,
			Prompt: cfg.Targets[0].Consoles[0].Prompt,
		})
	}
}

// waitOutput waits until console of board-01 has printed substr.
func waitOutput(t *testing.T, b *bench, console, substr string) {
	t.Helper()
	c, err := board(t, b).Console(console)
	if err != nil {
		t.Fatal(err)
	}
	eventually(t, console+" prints "+substr, func() bool {
		data, _, _ := c.Ring().ReadFrom(0, 1<<20)
		return strings.Contains(string(data), substr)
	})
}

// An agent takes the consoles it uses, writes on them, and is told what to
// acquire when it writes on another one.
func TestAcquireControlConsoles(t *testing.T) {
	b := newBench(t, withBootedShell(t))
	agent := b.mcp(agentSecret)
	waitOutput(t, b, "shell", "root@OpenWrt")

	out, isErr := call(t, agent, "acquire_control", map[string]any{"consoles": []string{"shell"}})
	if isErr || !strings.HasPrefix(out, "control acquired\n") {
		t.Fatalf("acquire_control: %v %s", isErr, out)
	}
	tg := board(t, b)
	claude := target.Actor{Kind: target.KindAgent, Name: "claude"}
	if !tg.Holds(claude, "shell") || tg.Holds(claude, "uart0") || tg.Holds(claude, "") {
		t.Fatalf("holds after acquiring shell: %+v", tg.Control())
	}
	// The answer is the board's control: shell is the agent's, uart0 free.
	if !strings.Contains(out, `"state": "partial"`) || !strings.Contains(out, `"name": "claude"`) {
		t.Fatalf("the answer does not show the partial control: %s", out)
	}

	out, isErr = call(t, agent, "console_exec", map[string]any{"console": "shell", "cmd": "echo ok-shell"})
	if isErr || !strings.Contains(out, "ok-shell") {
		t.Fatalf("console_exec on shell: %v %s", isErr, out)
	}
	out, isErr = call(t, agent, "console_write", map[string]any{"console": "uart0", "data": `\r`})
	if !isErr || !strings.Contains(out, `call acquire_control with consoles ["uart0"]`) {
		t.Fatalf("console_write on uart0: %v %s", isErr, out)
	}

	// Releasing what the board does not have is a mistake worth saying,
	// as over REST: a typo would otherwise leave the console held.
	for _, name := range []string{"shel", "board"} {
		out, isErr = call(t, agent, "release_control", map[string]any{"consoles": []string{name}})
		if !isErr || !strings.HasPrefix(out, "[not_found]") || !strings.Contains(out, `no console "`+name+`"`) {
			t.Errorf("release_control of %q: %v %s", name, isErr, out)
		}
	}
	if !tg.Holds(claude, "shell") {
		t.Fatalf("a refused release let go of shell: %+v", tg.Control())
	}
	out, isErr = call(t, agent, "release_control", map[string]any{"consoles": []string{"shell"}})
	if isErr || !strings.HasPrefix(out, "control state now\n") || !strings.Contains(out, `"state": "free"`) {
		t.Fatalf("release_control: %v %s", isErr, out)
	}
	if tg.Holds(claude, "shell") {
		t.Fatalf("release_control left shell held: %+v", tg.Control())
	}
}

// Holding some consoles is not holding the board: the tools that need the
// whole board say so.
func TestProbeNeedsWholeBoardText(t *testing.T) {
	b := newBench(t, withBootedShell(t), withRelay(t))
	agent := b.mcp(agentSecret)
	if out, isErr := call(t, agent, "acquire_control", map[string]any{"consoles": []string{"shell"}}); isErr {
		t.Fatalf("acquire_control: %s", out)
	}
	out, isErr := call(t, agent, "power_cycle", nil)
	if !isErr || !strings.Contains(out, "this needs the whole board: call acquire_control without consoles") {
		t.Fatalf("power_cycle with shell held: %v %s", isErr, out)
	}
	if out, isErr := call(t, agent, "acquire_control", nil); isErr {
		t.Fatalf("acquire_control for the whole board: %s", out)
	}
	if out, isErr := call(t, agent, "power_status", nil); isErr {
		t.Fatalf("power_status: %s", out)
	}
}

func TestInstructionsMentionConsoles(t *testing.T) {
	b := newBench(t)
	_, instructions := b.toolNames()
	for _, want := range []string{`consoles: ["shell"]`, "which need the whole board"} {
		if !strings.Contains(instructions, want) {
			t.Errorf("the instructions lack %q:\n%s", want, instructions)
		}
	}
	out, _ := call(t, b.mcp(agentSecret), "list_targets", nil)
	if !strings.Contains(out, "uart0") {
		t.Fatalf("list_targets: %s", out)
	}
}

// The agent works on its console while a person types on another: the
// person's keys are not a takeover of the agent's console.
func TestAgentShellPersonUart(t *testing.T) {
	b := newBench(t, withBootedShell(t))
	b.dev.Start()
	waitOutput(t, b, "uart0", "root@OpenWrt")
	waitOutput(t, b, "shell", "root@OpenWrt")
	agent := b.mcp(agentSecret)
	if out, isErr := call(t, agent, "acquire_control", map[string]any{"consoles": []string{"shell"}}); isErr {
		t.Fatalf("acquire_control: %s", out)
	}

	type result struct {
		out   string
		isErr bool
	}
	done := make(chan result, 1)
	go func() {
		out, isErr := call(t, agent, "console_exec", map[string]any{
			"console": "shell", "cmd": "sleep 2; echo finished", "timeout_ms": 15000,
		})
		done <- result{out, isErr}
	}()
	time.Sleep(300 * time.Millisecond)

	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	s := b.stream(ctx, humanSecret, "uart0")
	s.message("hello")
	s.send(map[string]any{"type": "input", "data": "echo from-person\r"})
	waitOutput(t, b, "uart0", "from-person")

	tg := board(t, b)
	alice := target.Actor{Kind: target.KindHuman, Name: "alice"}
	claude := target.Actor{Kind: target.KindAgent, Name: "claude"}
	if !tg.Holds(alice, "uart0") || tg.Holds(alice, "shell") {
		t.Fatalf("the person's typing did not take just uart0: %+v", tg.Control())
	}
	if !tg.Holds(claude, "shell") {
		t.Fatalf("the person's typing took the agent's console: %+v", tg.Control())
	}
	select {
	case r := <-done:
		if r.isErr || !strings.Contains(r.out, "finished") || strings.Contains(r.out, "revoked") {
			t.Fatalf("the agent's command: %v %s", r.isErr, r.out)
		}
	case <-time.After(15 * time.Second):
		t.Fatal("console_exec never returned")
	}
}
