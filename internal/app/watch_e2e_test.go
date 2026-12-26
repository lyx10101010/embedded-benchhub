//go:build !windows

package app

import (
	"context"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/lyx10101010/embedded-benchhub/internal/config"
	"github.com/lyx10101010/embedded-benchhub/internal/fakedev"
	"github.com/lyx10101010/embedded-benchhub/internal/target"
)

const guru = "Guru Meditation Error: Core  0 panic'ed (LoadProhibited). Exception was unhandled."

// answer is what a tool call returned.
type answer struct {
	out   string
	isErr bool
}

// watchEvents are the timeline's texts about watches of board.
func (b *bench) watchEvents(board string) (texts []string) {
	tg, err := b.app.Registry.Get(board)
	if err != nil {
		return nil
	}
	events, _ := tg.Events().Since(0)
	for _, e := range events {
		if e.Kind == "watch" {
			texts = append(texts, e.Detail)
		}
	}
	return texts
}

// waitWatches waits until n watches have started on board, or ended.
func (b *bench) waitWatches(board, prefix string, n int) {
	b.t.Helper()
	deadline := time.Now().Add(10 * time.Second)
	for {
		got := 0
		for _, text := range b.watchEvents(board) {
			if strings.HasPrefix(text, prefix) {
				got++
			}
		}
		if got >= n {
			return
		}
		if time.Now().After(deadline) {
			b.t.Fatalf("%d of %d times %q on %s: %q", got, n, prefix, board, b.watchEvents(board))
		}
		time.Sleep(10 * time.Millisecond)
	}
}

// watching starts a watch and returns once it runs on on's board.
func watching(on *bench, board string, ctx context.Context, cs *mcp.ClientSession, args map[string]any) <-chan answer {
	on.t.Helper()
	n := 0
	for _, text := range on.watchEvents(board) {
		if strings.HasPrefix(text, "watching") {
			n++
		}
	}
	done := make(chan answer, 1)
	go func() {
		res, err := cs.CallTool(ctx, &mcp.CallToolParams{Name: "watch", Arguments: args})
		if err != nil {
			done <- answer{err.Error(), true}
			return
		}
		done <- answer{res.Content[0].(*mcp.TextContent).Text, res.IsError}
	}()
	select {
	case a := <-done:
		on.t.Fatalf("the watch ended at once: %v %s", a.isErr, a.out)
	case <-time.After(20 * time.Millisecond):
	}
	on.waitWatches(board, "watching", n+1)
	return done
}

func ended(t *testing.T, done <-chan answer, within time.Duration) answer {
	t.Helper()
	select {
	case a := <-done:
		return a
	case <-time.After(within):
		t.Fatalf("the watch did not end within %s", within)
	}
	return answer{}
}

func (b *bench) prints(text string) {
	b.t.Helper()
	if _, err := b.dev.Write([]byte(text)); err != nil {
		b.t.Fatal(err)
	}
}

func TestWatchReturnsAtAMatch(t *testing.T) {
	b := newBench(t)
	cs := b.mcp(agentSecret)
	b.prints("join false before\r\n")
	time.Sleep(50 * time.Millisecond)
	done := watching(b, "board-01", t.Context(), cs, map[string]any{"pattern": `join (\w+)`, "minutes": 5})
	b.prints("noise\r\njoin true\r\n")
	a := ended(t, done, 5*time.Second)
	if a.isErr || strings.Contains(a.out, "before") || strings.Contains(a.out, "noise") {
		t.Fatalf("%v %s", a.isErr, a.out)
	}
	matches(t, a.out, `^a line matched, after \d+s\nboard-01, 20\S+ \S+ to `, `\n1 matching line:\n\S+ board-01:uart0 join true\n$`)
	if got := b.watchEvents("board-01"); !slices.Equal(got, []string{`watching for a crash or a line with join (\w+), for up to 5m0s`, "stopped watching: a line matched"}) {
		t.Fatalf("the timeline says %q", got)
	}
}

// The board crashes for real here: its kernel panics on command.
func TestWatchReturnsTheOutputAroundACrash(t *testing.T) {
	b := newBench(t)
	bootShell(t, b)
	cs := b.mcp(agentSecret)
	done := watching(b, "board-01", t.Context(), cs, nil)
	if out, isErr := call(t, cs, "acquire_control", nil); isErr {
		t.Fatal(out)
	}
	if out, isErr := call(t, cs, "console_write", map[string]any{"data": fakedev.CrashCommand + `\r`}); isErr {
		t.Fatal(out)
	}
	a := ended(t, done, 10*time.Second)
	if a.isErr || strings.Contains(a.out, "matching") {
		t.Fatalf("%v %s", a.isErr, a.out)
	}
	matches(t, a.out, `^board-01:uart0 crashed, after \d+s\n`, `\n1 crash:\n  \S+ board-01:uart0 \[   42.000000\] Kernel panic - not syncing: sysrq triggered crash\n`,
		`(?s)\noutput around the crash:\n.*Trigger a crash\n.*Kernel panic.*\n.*Comm: ash`)

	// It is known afterwards too, to agents and to the page.
	out, _ := call(t, cs, "list_targets", map[string]any{"brief": true})
	matches(t, out, `; uart0 crashed \d+s ago`)
	code, st := b.rest("GET", "/api/v1/targets/board-01", humanSecret, nil)
	crash, _ := st["last_crash"].(map[string]any)
	if code != http.StatusOK || crash["console"] != "uart0" || !strings.Contains(fmt.Sprint(crash["text"]), "Kernel panic") {
		t.Fatalf("status: %d %v", code, st)
	}
	out, _ = call(t, cs, "get_log", map[string]any{"since": "5m", "pattern": "no such line"})
	matches(t, out, `\n1 crash:\n.*Kernel panic`)
}

func TestWatchKeepsGoing(t *testing.T) {
	b := newBench(t)
	cs := b.mcp(agentSecret)
	done := watching(b, "board-01", t.Context(), cs, map[string]any{"pattern": `ev=(\w+)`, "minutes": 0.05, "keep_going": true})
	b.prints(strings.Repeat("ev=tx\r\n", 6) + "ev=rx\r\n" + guru + "\r\n")
	a := ended(t, done, 10*time.Second)
	if a.isErr {
		t.Fatal(a.out)
	}
	matches(t, a.out, `^the time is up, after 3s\n`, `\n1 crash:\n.*Guru`, `\n7 matching lines:\nboard-01:uart0  tx  6 .*\nboard-01:uart0  rx  1 `, `(?s)\nthe newest:\n(\S+ board-01:uart0 ev=tx\n){4}\S+ board-01:uart0 ev=rx\n$`)
}

// Saving the settings rebuilds the device; a watch of hours outlasts that,
// and ends when the device is removed.
func TestWatchOutlastsAChangedDevice(t *testing.T) {
	b := newBench(t)
	cs := b.mcp(agentSecret)
	args := map[string]any{"pattern": "ready", "minutes": 5}
	done := watching(b, "board-01", t.Context(), cs, args)
	_, device := b.admin("GET", "/api/v1/admin/targets/board-01", nil)
	device["consoles"].([]any)[0].(map[string]any)["baud"] = 115200
	if code, body := b.admin("PUT", "/api/v1/admin/targets/board-01", device); code != http.StatusOK {
		t.Fatalf("change the baud rate: %d %v", code, body)
	}
	b.waitConnected()
	select {
	case a := <-done:
		t.Fatalf("the watch ended: %v %s", a.isErr, a.out)
	case <-time.After(1500 * time.Millisecond):
	}
	b.prints("ready\r\n")
	if a := ended(t, done, 5*time.Second); a.isErr || !strings.HasPrefix(a.out, "a line matched") {
		t.Fatalf("%v %s", a.isErr, a.out)
	}

	done = watching(b, "board-01", t.Context(), cs, args)
	if code, body := b.admin("DELETE", "/api/v1/admin/targets/board-01", nil); code != http.StatusNoContent {
		t.Fatalf("remove the device: %d %v", code, body)
	}
	if a := ended(t, done, 5*time.Second); a.isErr || !strings.HasPrefix(a.out, "board-01 is gone: ") {
		t.Fatalf("%v %s", a.isErr, a.out)
	}
}

func TestWatchEndsWithTheRightToIt(t *testing.T) {
	b := newBench(t)
	args := map[string]any{"minutes": 5}
	done := watching(b, "board-01", t.Context(), b.mcp(agentSecret), args)
	if code, body := b.admin("DELETE", "/api/v1/admin/agents/"+claudeID, nil); code != http.StatusNoContent {
		t.Fatalf("remove claude: %d %v", code, body)
	}
	if a := ended(t, done, 5*time.Second); !a.isErr || strings.Contains(a.out, "board-01") {
		t.Fatalf("after claude was removed: %v %s", a.isErr, a.out)
	}

	done = watching(b, "board-01", t.Context(), b.mcp(viewerSecret), args)
	_, device := b.admin("GET", "/api/v1/admin/targets/board-01", nil)
	device["agents"] = "none"
	if code, body := b.admin("PUT", "/api/v1/admin/targets/board-01", device); code != http.StatusOK {
		t.Fatalf("hide the board: %d %v", code, body)
	}
	b.prints("secret\r\n" + guru + "\r\n")
	if a := ended(t, done, 5*time.Second); a.isErr || !strings.HasPrefix(a.out, "board-01 is gone: ") || strings.Contains(a.out, "Guru") {
		t.Fatalf("after the board was hidden: %v %s", a.isErr, a.out)
	}
}

// A client that goes away takes its watch along: otherwise its watches
// would count against it for hours.
func TestWatchesAreLimited(t *testing.T) {
	b := newBench(t)
	cs := b.mcp(agentSecret)
	args := map[string]any{"minutes": 5}
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	for range 8 {
		watching(b, "board-01", ctx, cs, args)
	}
	if out, isErr := call(t, cs, "watch", args); !isErr || !strings.Contains(out, "8 of your watches are running already") {
		t.Fatalf("the ninth: %v %s", isErr, out)
	}
	watching(b, "board-01", ctx, b.mcp(viewerSecret), args) // others have their own eight
	cancel()
	b.waitWatches("board-01", "stopped watching", 9)
	ctx, cancel = context.WithCancel(t.Context())
	defer cancel()
	watching(b, "board-01", ctx, cs, args)
}

func TestWatchArguments(t *testing.T) {
	b := newDisconnectedBench(t, func(cfg *config.Config, _ *fakedev.Device) {
		cfg.Targets = append(cfg.Targets, config.Target{Name: "board-ssh", Agents: "operate", Consoles: []config.Console{
			{Name: "shell", Driver: "ssh", Address: "127.0.0.1:1", User: "root", Newline: `\r`},
		}})
	})
	cs := b.mcp(agentSecret)
	for _, c := range []struct {
		args map[string]any
		want string
	}{
		{map[string]any{"minutes": 721}, "[bad_request] minutes must be"},
		{map[string]any{"minutes": -1}, "[bad_request] minutes must be"},
		{map[string]any{"pattern": "("}, "[bad_request] pattern: "},
		{map[string]any{"console": "uart9"}, "[not_found] "},
		{map[string]any{"with": []string{"board-09"}}, "[not_found] with: "},
		{map[string]any{}, "[disconnected] board-01: the device is disconnected"},
	} {
		c.args["target"] = "board-01"
		if out, isErr := call(t, cs, "watch", c.args); !isErr || !strings.HasPrefix(out, c.want) {
			t.Errorf("%v: %v %s", c.args, isErr, out)
		}
	}

	// Crashes are not looked for in an SSH session, so waiting for one
	// there would be in vain.
	if err := b.app.connect("board-ssh", target.Actor{}, false); err != nil {
		t.Fatal(err)
	}
	if out, isErr := call(t, cs, "watch", map[string]any{"target": "board-ssh"}); !isErr || !strings.HasPrefix(out, "[bad_request] crashes are recognised on serial") {
		t.Errorf("crashes over SSH: %v %s", isErr, out)
	}
}

// A watch over two boards of another hub, which ends when the caller is
// removed on their own hub.
func TestWatchOnAnotherHub(t *testing.T) {
	second, err := fakedev.New(time.Second)
	if err != nil {
		t.Skipf("no pty: %v", err)
	}
	t.Cleanup(func() { _ = second.Close() })
	mb := newMeshBenches(t, line3, map[string]func(*config.Config, *fakedev.Device){"lab-c": func(cfg *config.Config, _ *fakedev.Device) {
		withBoard2("operate")(cfg, second)
		cfg.Targets[1].Share = &config.Share{Others: "manage"}
	}})
	a, c := mb.hub("lab-a"), mb.hub("lab-c")
	if err := c.app.connect("board-02", target.Actor{}, false); err != nil {
		t.Fatal(err)
	}
	cs := a.mcp(agentSecret)
	args := map[string]any{"target": "lab-c/board-01", "with": []string{"lab-c/board-02"}, "minutes": 5}
	done := watching(c, "board-02", t.Context(), cs, args)
	if _, err := second.Write([]byte(guru + "\r\n")); err != nil {
		t.Fatal(err)
	}
	got := ended(t, done, 10*time.Second)
	if got.isErr {
		t.Fatal(got.out)
	}
	matches(t, got.out, `^lab-c/board-02:uart0 crashed, after `, `\nlab-c/board-01, lab-c/board-02, `, `\noutput around the crash:\n.*Guru`)
	out, _ := call(t, cs, "list_targets", map[string]any{"brief": true, "hub": "lab-c"})
	matches(t, out, `lab-c/board-02: .*; uart0 crashed \d+s ago`)

	done = watching(c, "board-01", t.Context(), cs, args)
	if code, body := a.admin("DELETE", "/api/v1/admin/agents/"+claudeID, nil); code != http.StatusNoContent {
		t.Fatalf("remove claude: %d %v", code, body)
	}
	if got := ended(t, done, 10*time.Second); !got.isErr {
		t.Fatalf("after claude was removed: %s", got.out)
	}
	c.waitWatches("board-01", "stopped watching", 2)

	// A client that goes away ends its watch on the other hub too.
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	watching(c, "board-01", ctx, a.mcp(viewerSecret), args)
	cancel()
	c.waitWatches("board-01", "stopped watching", 3)
}
