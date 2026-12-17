package target

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"
)

// The fake flasher also runs its tools with the caller's arguments.

func (f *fakeFlasher) Programs() []string { return []string{"faketool", "fakefuse"} }

func (f *fakeFlasher) CheckTool(program string, args []string, files []ToolFile) error {
	for _, a := range args {
		if a == "--port" {
			return errors.New("leave --port out")
		}
	}
	return nil
}

func (f *fakeFlasher) ToolReady(program string) error {
	f.readies.Add(1)
	return f.missing
}

func (f *fakeFlasher) RunTool(ctx context.Context, program string, args []string, files []ToolFile) (string, []ToolOutput, error) {
	var names []string
	for _, fl := range files {
		names = append(names, fl.Name)
	}
	f.mu.Lock()
	f.hadPort = f.hadPort || f.console.Status().Connected
	f.calls = append(f.calls, fmt.Sprintf("%s %s [%s]", program, strings.Join(args, " "), strings.Join(names, ",")))
	f.mu.Unlock()
	select {
	case <-time.After(f.wait):
	case <-ctx.Done():
		return "stopped", nil, context.Cause(ctx)
	}
	out := []ToolOutput{{Name: "dump.bin", Size: 4, Data: []byte("DUMP")}}
	if f.fail != nil {
		return "A fatal error occurred", out, f.fail
	}
	return program + " done", out, nil
}

// onlyFlasher is a flashing tool that takes no arguments of the caller's.
type onlyFlasher struct{ Flasher }

var summary = ToolRequest{Program: "fakefuse", Args: []string{"summary", "--format", "json"}, Files: []ToolFile{{Name: "key.bin", File: "/tmp/up-key"}}}

// Running a tool needs the whole board, like a flash, and nobody who may
// not learns anything of the tool or makes the bench look for it.
func TestSerialToolNeedsControl(t *testing.T) {
	tg, f, lines := flashTarget(t, false)
	ctx := context.Background()
	if _, err := tg.SerialTool(ctx, viewer, "uart0", summary); !errors.Is(err, ErrForbidden) {
		t.Fatalf("viewer: %v", err)
	}
	if _, err := tg.SerialTool(ctx, claude, "uart0", summary); !errors.Is(err, ErrNotHolder) {
		t.Fatalf("agent without control: %v", err)
	}
	if _, err := tg.Acquire(claude, []string{"uart0"}); err != nil {
		t.Fatal(err)
	}
	if _, err := tg.SerialTool(ctx, claude, "uart0", summary); !errors.Is(err, ErrNotHolder) {
		t.Fatalf("agent holding only the console: %v", err)
	}
	tg.Release(claude, nil)
	if _, err := tg.Acquire(alice, nil); err != nil {
		t.Fatal(err)
	}
	var held *HeldError
	if _, err := tg.SerialTool(ctx, claude, "uart0", summary); !errors.As(err, &held) {
		t.Fatalf("agent while a person holds the board: %v", err)
	}
	if _, err := tg.SerialTool(ctx, bob, "uart0", summary); !errors.As(err, &held) {
		t.Fatalf("another person: %v", err)
	}
	if f.readies.Load() != 0 {
		t.Fatalf("the tool was looked for %d times for callers who may not run it", f.readies.Load())
	}
	if _, err := tg.SerialTool(ctx, alice, "shell", summary); !errors.Is(err, ErrNoFlasher) {
		t.Fatalf("a console without a tool: %v", err)
	}
	if _, err := tg.SerialTool(ctx, alice, "nope", summary); !errors.Is(err, ErrUnknown) {
		t.Fatalf("an unknown console: %v", err)
	}
	if _, err := tg.SerialTool(ctx, alice, "uart0", ToolRequest{Program: "espsecure"}); err == nil || !strings.Contains(err.Error(), "faketool or fakefuse") {
		t.Fatalf("an unknown program: %v", err)
	}
	if _, err := tg.SerialTool(ctx, alice, "uart0", ToolRequest{Args: []string{"--port", "COM1"}}); err == nil || !strings.Contains(err.Error(), "--port") {
		t.Fatalf("refused arguments: %v", err)
	}
	if got := f.did(); got != "" || lines() != "" || f.readies.Load() != 0 {
		t.Fatalf("refused calls reached the tool: %q, lines %q, looked %d", got, lines(), f.readies.Load())
	}
	if st := tg.Status().Consoles[0]; !st.Connected || st.Transfer != nil {
		t.Fatalf("console after refusals: %+v", st)
	}
}

// A flasher that runs nothing of the caller's has no tool to run.
func TestSerialToolNeedsARunner(t *testing.T) {
	tg, f, _ := flashTarget(t, false)
	tg.consoles["uart0"].Flasher = onlyFlasher{f}
	if _, err := tg.Acquire(alice, nil); err != nil {
		t.Fatal(err)
	}
	if _, err := tg.SerialTool(context.Background(), alice, "uart0", summary); !errors.Is(err, ErrNoFlasher) {
		t.Fatalf("got %v", err)
	}
}

func TestSerialToolLendsThePort(t *testing.T) {
	tg, f, lines := flashTarget(t, false)
	f.wait = 100 * time.Millisecond
	if _, err := tg.Acquire(claude, nil); err != nil {
		t.Fatal(err)
	}
	done := make(chan struct{})
	var (
		res ToolResult
		err error
	)
	go func() {
		res, err = tg.SerialTool(context.Background(), claude, "uart0", summary)
		close(done)
	}()
	deadline := time.Now().Add(time.Second)
	for f.did() == "" && time.Now().Before(deadline) {
		time.Sleep(2 * time.Millisecond)
	}
	st := tg.Status().Consoles[0]
	if st.Connected || st.Transfer == nil || st.Transfer.Protocol != "fakefuse" {
		t.Fatalf("console while the tool runs: %+v", st)
	}
	if what, serial := tg.Flashing(); !serial || !strings.Contains(what, "fakefuse on uart0: summary --format json") {
		t.Fatalf("flashing: %q %v", what, serial)
	}
	<-done
	if err != nil {
		t.Fatal(err)
	}
	if f.hadPort {
		t.Fatal("the tool ran while the console still had the port")
	}
	if got := f.did(); got != "fakefuse summary --format json [key.bin]" {
		t.Fatalf("tool saw %q", got)
	}
	if res.Program != "fakefuse" || res.Log != "fakefuse done" || len(res.Outputs) != 1 || res.Outputs[0].Name != "dump.bin" || res.Reset || res.ResetNote != "" {
		t.Fatalf("result %+v", res)
	}
	if lines() != "" {
		t.Fatalf("the chip was reset unasked: %s", lines())
	}
	if st := tg.Status().Consoles[0]; !st.Connected || st.Transfer != nil {
		t.Fatalf("console afterwards: %+v", st)
	}
	var seen []string
	evs, _ := tg.Events().Since(0)
	for _, e := range evs {
		if e.Kind == "flash" {
			seen = append(seen, e.Detail)
		}
	}
	if len(seen) != 2 || seen[0] != "fakefuse: summary --format json" || !strings.HasPrefix(seen[1], "fakefuse done") {
		t.Fatalf("timeline: %q", seen)
	}

	// Asked to, it resets the chip once the port is open again; the
	// default program is the first.
	res, err = tg.SerialTool(context.Background(), claude, "uart0", ToolRequest{Args: []string{"chip_id"}, Reset: true})
	if err != nil || !res.Reset || res.Program != "faketool" || lines() != "dtr,RTS,dtr,rts" {
		t.Fatalf("with reset: %+v, %v, lines %s", res, err, lines())
	}
}

// A program that cannot run is found out before the port is given up.
func TestSerialToolMissingLeavesThePort(t *testing.T) {
	tg, f, lines := flashTarget(t, false)
	f.missing = errors.New("fakefuse not found")
	if _, err := tg.Acquire(claude, nil); err != nil {
		t.Fatal(err)
	}
	_, err := tg.SerialTool(context.Background(), claude, "uart0", summary)
	var missing *ToolMissingError
	if !errors.As(err, &missing) {
		t.Fatalf("err = %v", err)
	}
	if f.did() != "" || lines() != "" {
		t.Fatalf("tool ran %q, lines %q", f.did(), lines())
	}
	if what, _ := tg.Flashing(); what != "" {
		t.Fatalf("board still marked: %s", what)
	}
}

// A tool that fails says so, with its output and files, gives the port
// back, and leaves the chip alone even when a reset was asked for.
func TestSerialToolFailure(t *testing.T) {
	tg, f, lines := flashTarget(t, false)
	f.fail = errors.New("exit status 2")
	if _, err := tg.Acquire(claude, nil); err != nil {
		t.Fatal(err)
	}
	req := summary
	req.Reset = true
	res, err := tg.SerialTool(context.Background(), claude, "uart0", req)
	var failed *ToolFailedError
	if !errors.As(err, &failed) || res.Log != "A fatal error occurred" || len(res.Outputs) != 1 || res.Reset {
		t.Fatalf("failed run: %+v, %v", res, err)
	}
	if st := tg.Status().Consoles[0]; !st.Connected || st.Transfer != nil {
		t.Fatalf("console after a failed run: %+v", st)
	}
	if lines() != "" {
		t.Fatalf("reset after a failed run: %s", lines())
	}
}

// One chip, one tool at a time: a run during a flash is refused, and the
// other way round.
func TestSerialToolWaitsForAFlash(t *testing.T) {
	tg, f, _ := flashTarget(t, false)
	f.wait = 300 * time.Millisecond
	if _, err := tg.Acquire(claude, nil); err != nil {
		t.Fatal(err)
	}
	done := make(chan error, 1)
	go func() {
		_, err := tg.SerialFlash(context.Background(), claude, "uart0", app, false)
		done <- err
	}()
	deadline := time.Now().Add(time.Second)
	for f.did() == "" && time.Now().Before(deadline) {
		time.Sleep(2 * time.Millisecond)
	}
	if _, err := tg.SerialTool(context.Background(), claude, "uart0", summary); !errors.Is(err, ErrFlashing) {
		t.Fatalf("run during a flash: %v", err)
	}
	if err := <-done; err != nil {
		t.Fatal(err)
	}
	go func() {
		_, err := tg.SerialTool(context.Background(), claude, "uart0", summary)
		done <- err
	}()
	deadline = time.Now().Add(time.Second)
	for !strings.Contains(f.did(), "fakefuse") && time.Now().Before(deadline) {
		time.Sleep(2 * time.Millisecond)
	}
	if _, err := tg.SerialFlash(context.Background(), claude, "uart0", app, false); !errors.Is(err, ErrFlashing) {
		t.Fatalf("flash during a run: %v", err)
	}
	if err := <-done; err != nil {
		t.Fatal(err)
	}
}

// Like a flash, a run goes on when a person takes control halfway: a
// burn or a write stopped halfway could leave the chip broken.
func TestSerialToolFinishesWhenControlIsTaken(t *testing.T) {
	tg, f, lines := flashTarget(t, false)
	if _, err := tg.Acquire(claude, nil); err != nil {
		t.Fatal(err)
	}
	f.wait = 300 * time.Millisecond
	done := make(chan error, 1)
	req := summary
	req.Reset = true
	go func() {
		_, err := tg.SerialTool(context.Background(), claude, "uart0", req)
		done <- err
	}()
	deadline := time.Now().Add(time.Second)
	for f.did() == "" && time.Now().Before(deadline) {
		time.Sleep(2 * time.Millisecond)
	}
	if _, err := tg.Acquire(alice, nil); err != nil {
		t.Fatal(err)
	}
	select {
	case err := <-done:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("the run did not finish")
	}
	if lines() == "" {
		t.Fatal("the chip was not reset")
	}
}
