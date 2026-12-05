//go:build linux || darwin

package main

import (
	"strings"
	"testing"
	"time"

	"github.com/creack/pty"
)

// At a terminal the name and the password are asked for, and what is
// typed for the password is not echoed.
func TestLoginAtATerminalDoesNotEchoThePassword(t *testing.T) {
	master, slave, err := pty.Open()
	if err != nil {
		t.Skipf("no pty: %v", err)
	}
	t.Cleanup(func() { _ = master.Close(); _ = slave.Close() })
	b, cred := newLoginBench(t)
	var out, errOut syncBuffer
	typeAtPrompts(t, master, &errOut, ": ", "alice", alicePassword)
	c := &cli{stdin: slave, stdout: &out, stderr: &errOut, credFile: cred, getenv: func(k string) string {
		if k == "BENCHHUB_URL" {
			return b.url
		}
		return ""
	}}
	done := make(chan int, 1)
	go func() { done <- c.run("login", nil) }()
	select {
	case code := <-done:
		if code != exitOK || !strings.Contains(out.String(), "as alice") {
			t.Fatalf("login: %d %q %q", code, out.String(), errOut.String())
		}
	case <-time.After(10 * time.Second):
		t.Fatalf("timed out; prompts so far: %q", errOut.String())
	}
	if !strings.Contains(errOut.String(), "Password: ") || strings.Contains(out.String()+errOut.String(), alicePassword) {
		t.Fatalf("prompts or echo wrong: %q %q", out.String(), errOut.String())
	}
}
