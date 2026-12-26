//go:build linux || darwin

package main

import (
	"io"
	"strings"
	"testing"
	"time"

	"github.com/creack/pty"

	"github.com/lyx10101010/embedded-benchhub/internal/config"
	"github.com/lyx10101010/embedded-benchhub/internal/fakessh"
)

// An SSH console is as large as the terminal it is attached to, and
// follows it.
func TestAttachTellsTheTerminalsSize(t *testing.T) {
	master, slave, err := pty.Open()
	if err != nil {
		t.Skipf("no pty: %v", err)
	}
	t.Cleanup(func() { _ = master.Close(); _ = slave.Close() })
	srv, err := fakessh.Start("root", "board-pw")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(srv.Close)
	b := newCLIBench(t, func(cfg *config.Config) {
		cfg.Targets[0].Consoles = append(cfg.Targets[0].Consoles, config.Console{
			Name: "shell", Driver: "ssh", Address: srv.Addr, User: "root", Password: "board-pw", HostKey: srv.Fingerprint, Newline: "\r",
		})
	})
	b.run(humanToken, "connect", "board-01")
	resize := func(cols, rows uint16) {
		if err := pty.Setsize(slave, &pty.Winsize{Cols: cols, Rows: rows}); err != nil {
			t.Fatal(err)
		}
	}
	resize(97, 31)
	var out, errOut syncBuffer
	go func() { _, _ = io.Copy(&out, master) }()
	keys, keyboard := io.Pipe()
	c := &cli{stdin: keys, stdout: slave, stderr: &errOut, getenv: func(k string) string {
		return map[string]string{"BENCHHUB_URL": b.url, "BENCHHUB_TOKEN": humanToken}[k]
	}}
	done := make(chan int, 1)
	go func() {
		done <- c.run("attach", []string{"-console", "shell", "board-01"})
		_ = keys.Close() // a test that types would wait for ever
	}()
	size := func(want string) {
		t.Helper()
		for end := time.Now().Add(5 * time.Second); !strings.Contains(out.String(), want); time.Sleep(50 * time.Millisecond) {
			if time.Now().After(end) {
				t.Fatalf("never saw %q in %q (notices: %q)", want, out.String(), errOut.String())
			}
			_, _ = keyboard.Write([]byte("stty size\r"))
		}
	}
	size("31 97")
	resize(132, 43)
	size("43 132")
	_, _ = keyboard.Write([]byte{escapeKey, 'q'})
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("attach did not quit")
	}
}
