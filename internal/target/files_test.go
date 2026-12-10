package target

import (
	"bytes"
	"context"
	"crypto/md5"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/lyx10101010/embedded-benchhub/internal/stream"
)

// shPort is a console whose commands run with this machine's sh in dir,
// standing in for an SSH connection to a Linux board.
type shPort struct {
	loopPort
	dir string
	// started is closed when a command starts, if set.
	started chan struct{}
}

func (p *shPort) Command(ctx context.Context, cmd string, stdin io.Reader, stdout io.Writer) error {
	c := exec.CommandContext(ctx, "sh", "-c", cmd)
	c.Dir = p.dir
	c.Stdin, c.Stdout = stdin, stdout
	var stderr bytes.Buffer
	c.Stderr = &stderr
	c.WaitDelay = time.Second
	if p.started != nil {
		select {
		case <-p.started:
		default:
			close(p.started)
		}
	}
	err := c.Run()
	if ctx.Err() != nil {
		return context.Cause(ctx)
	}
	var exit *exec.ExitError
	if errors.As(err, &exit) {
		return fmt.Errorf("%s (exit status %d)", strings.TrimSpace(stderr.String()), exit.ExitCode())
	}
	return err
}

// filesTarget is a board with a serial console "uart" and an SSH console
// "shell" whose commands run in a new directory, which it returns.
func filesTarget(t *testing.T) (*Target, string, *shPort) {
	t.Helper()
	if runtime.GOOS == "windows" {
		t.Skip("the fake board runs commands with sh")
	}
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)
	dir := t.TempDir()
	upr, _ := io.Pipe()
	uart := &loopPort{r: upr}
	spr, _ := io.Pipe()
	shell := &shPort{loopPort: loopPort{r: spr}, dir: dir}
	specs := []ConsoleSpec{
		{Console: stream.NewConsole(stream.ConsoleOptions{Name: "uart", Open: func() (stream.Port, error) { return uart, nil }}), Driver: "serial"},
		{Console: stream.NewConsole(stream.ConsoleOptions{Name: "shell", Open: func() (stream.Port, error) { return shell, nil }}), Driver: "ssh"},
	}
	for _, s := range specs {
		go s.Console.Run(ctx)
	}
	deadline := time.Now().Add(time.Second)
	for _, s := range specs {
		for !s.Console.Status().Connected && time.Now().Before(deadline) {
			time.Sleep(2 * time.Millisecond)
		}
	}
	tg := New("board", "", specs, NewEventLog(0))
	tg.SetAccess(ctlAccess)
	return tg, dir, shell
}

func md5hex(b []byte) string {
	s := md5.Sum(b)
	return hex.EncodeToString(s[:])
}

func lastTransfer(t *testing.T, tg *Target) string {
	t.Helper()
	evs, _ := tg.Events().Since(0)
	for i := len(evs) - 1; i >= 0; i-- {
		if evs[i].Kind == "transfer" {
			return evs[i].Detail
		}
	}
	t.Fatal("no transfer event")
	return ""
}

func TestPutAndGetAFile(t *testing.T) {
	tg, dir, _ := filesTarget(t)
	mustAcquire(t, tg, ctlX, "shell")
	ctx := context.Background()
	path := filepath.Join(dir, "it's here", "app.new")
	if err := os.Mkdir(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	data := append([]byte("#!/bin/sh\necho hi\n"), 0, 0xff, '\'')

	// The console is left out: the board's first SSH console is used.
	res, err := tg.PutFile(ctx, ctlX, "", PutFileOptions{Path: path, Data: data, Mode: "755"})
	if err != nil {
		t.Fatal(err)
	}
	if res.Bytes != int64(len(data)) || res.MD5 != md5hex(data) || res.Path != path {
		t.Fatalf("result %+v", res)
	}
	// Where the board has md5sum (not macOS), it checked its copy.
	if _, err := exec.LookPath("md5sum"); err == nil && res.Checked != "md5" {
		t.Fatalf("checked by %q", res.Checked)
	}
	got, err := os.ReadFile(path)
	if err != nil || !bytes.Equal(got, data) {
		t.Fatalf("on the board: %q %v", got, err)
	}
	if fi, _ := os.Stat(path); fi.Mode().Perm() != 0o755 {
		t.Fatalf("mode %v", fi.Mode())
	}
	if ev := lastTransfer(t, tg); !strings.Contains(ev, "put "+path) || !strings.Contains(ev, res.MD5) {
		t.Fatalf("timeline: %q", ev)
	}
	// Nothing was typed into the shell.
	if shell, _ := tg.spec("shell"); shell.Console.Status().TXBytes != 0 {
		t.Fatalf("typed into the shell: %+v", shell.Console.Status())
	}

	back, gres, err := tg.GetFile(ctx, ctlX, "shell", path, 0)
	if err != nil || !bytes.Equal(back, data) || gres.MD5 != md5hex(data) || gres.Bytes != int64(len(data)) {
		t.Fatalf("get: %q %+v %v", back, gres, err)
	}
	if ev := lastTransfer(t, tg); !strings.Contains(ev, "got "+path) {
		t.Fatalf("timeline: %q", ev)
	}
}

func TestPutReplacesAFileAndKeepsItsMode(t *testing.T) {
	tg, dir, _ := filesTarget(t)
	mustAcquire(t, tg, ctlX, "shell")
	path := filepath.Join(dir, "app")
	if err := os.WriteFile(path, []byte("old program"), 0o750); err != nil {
		t.Fatal(err)
	}
	// A running program is replaced, not written into: keep it open.
	running, err := os.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer running.Close()
	if _, err := tg.PutFile(context.Background(), ctlX, "shell", PutFileOptions{Path: path, Data: []byte("new")}); err != nil {
		t.Fatal(err)
	}
	if got, _ := os.ReadFile(path); string(got) != "new" {
		t.Fatalf("file %q", got)
	}
	if fi, _ := os.Stat(path); fi.Mode().Perm() != 0o750 {
		t.Fatalf("mode %v", fi.Mode())
	}
	old, _ := io.ReadAll(running)
	if string(old) != "old program" {
		t.Fatalf("the running program's file was written into: %q", old)
	}
	// No temporary file is left behind.
	entries, _ := os.ReadDir(dir)
	if len(entries) != 1 {
		t.Fatalf("left in the directory: %v", entries)
	}
}

func TestFileCopiesAreRefused(t *testing.T) {
	tg, dir, _ := filesTarget(t)
	ctx := context.Background()
	path := filepath.Join(dir, "f")
	put := func(a Actor, console string, opt PutFileOptions) error {
		_, err := tg.PutFile(ctx, a, console, opt)
		return err
	}

	// Without control of the console, as console_exec.
	if err := put(ctlX, "shell", PutFileOptions{Path: path, Data: []byte("x")}); !errors.Is(err, ErrNotHolder) {
		t.Fatalf("without control: %v", err)
	}
	if _, _, err := tg.GetFile(ctx, ctlX, "shell", path, 0); !errors.Is(err, ErrNotHolder) {
		t.Fatalf("get without control: %v", err)
	}
	// Someone who may only watch.
	if err := put(ctlDave, "shell", PutFileOptions{Path: path, Data: []byte("x")}); !errors.Is(err, ErrForbidden) {
		t.Fatalf("viewer: %v", err)
	}
	if _, _, err := tg.GetFile(ctx, ctlDave, "shell", path, 0); !errors.Is(err, ErrForbidden) {
		t.Fatalf("viewer get: %v", err)
	}
	mustAcquire(t, tg, ctlX)
	// A serial console cannot run a command beside the shell.
	if err := put(ctlX, "uart", PutFileOptions{Path: path, Data: []byte("x")}); !errors.Is(err, stream.ErrUnsupported) {
		t.Fatalf("serial console: %v", err)
	}
	for _, bad := range []PutFileOptions{
		{Path: "relative/f", Data: []byte("x")},
		{Path: dir + "/", Data: []byte("x")},
		{Path: path + "\nrm -rf /", Data: []byte("x")},
		{Path: path, Data: []byte("x"), Mode: "rwx"},
		{Path: path, Data: []byte("x"), Mode: "7777777"},
	} {
		if err := put(ctlX, "shell", bad); err == nil {
			t.Fatalf("%+v was taken", bad)
		}
	}
	// What the board refuses comes back with its reason.
	var fe *FileError
	if err := put(ctlX, "shell", PutFileOptions{Path: dir, Data: []byte("x")}); !errors.As(err, &fe) || !strings.Contains(err.Error(), "directory") {
		t.Fatalf("a directory: %v", err)
	}
	if err := put(ctlX, "shell", PutFileOptions{Path: filepath.Join(dir, "no", "f"), Data: []byte("x")}); !errors.As(err, &fe) || !strings.Contains(err.Error(), "no such directory") {
		t.Fatalf("a missing directory: %v", err)
	}
	if _, _, err := tg.GetFile(ctx, ctlX, "shell", filepath.Join(dir, "none"), 0); !errors.As(err, &fe) || !strings.Contains(err.Error(), "no such file") {
		t.Fatalf("get a missing file: %v", err)
	}
	if _, _, err := tg.GetFile(ctx, ctlX, "shell", dir, 0); !errors.As(err, &fe) || !strings.Contains(err.Error(), "not a regular file") {
		t.Fatalf("get a directory: %v", err)
	}
	if err := os.WriteFile(path, make([]byte, 100), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, _, err := tg.GetFile(ctx, ctlX, "shell", path, 99); !errors.Is(err, ErrFileTooLarge) || !strings.Contains(err.Error(), "100 bytes") {
		t.Fatalf("too large: %v", err)
	}
	if evs, _ := tg.Events().Since(0); !strings.Contains(fmt.Sprint(evs), "failed") {
		t.Fatalf("failures are not in the timeline: %v", evs)
	}
}

func TestTakingTheConsoleStopsAPut(t *testing.T) {
	tg, dir, shell := filesTarget(t)
	mustAcquire(t, tg, ctlX, "shell")
	path := filepath.Join(dir, "app")
	if err := os.WriteFile(path, []byte("old"), 0o644); err != nil {
		t.Fatal(err)
	}
	shell.started = make(chan struct{})
	// A slow link: the copy is still going when the console is taken.
	errc := make(chan error, 1)
	go func() {
		_, err := tg.putFrom(context.Background(), ctlX, "shell", path, "", "", 1<<20, slowReader{})
		errc <- err
	}()
	<-shell.started
	time.Sleep(50 * time.Millisecond)
	mustAcquire(t, tg, ctlBoss, "shell")
	select {
	case err := <-errc:
		if !errors.Is(err, ErrRevoked) {
			t.Fatalf("err = %v", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("the copy went on after the console was taken")
	}
	if got, _ := os.ReadFile(path); string(got) != "old" {
		t.Fatalf("the file was changed: %q", got)
	}
}

// slowReader gives one byte every 10 ms.
type slowReader struct{}

func (slowReader) Read(p []byte) (int, error) {
	time.Sleep(10 * time.Millisecond)
	p[0] = 'x'
	return 1, nil
}

func TestShellQuote(t *testing.T) {
	for in, want := range map[string]string{
		"/tmp/a":       `'/tmp/a'`,
		"/tmp/a b":     `'/tmp/a b'`,
		"/tmp/it's":    `'/tmp/it'\''s'`,
		"/tmp/$(boom)": `'/tmp/$(boom)'`,
	} {
		if got := shellQuote(in); got != want {
			t.Errorf("shellQuote(%q) = %s, want %s", in, got, want)
		}
	}
}
