//go:build linux || darwin

package main

import (
	"bytes"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/creack/pty"
	"golang.org/x/crypto/bcrypt"
)

// typeAtPrompts plays a person at a terminal: it types lines[i] once the
// i+1th prompt has been written to errOut. ReadPassword discards what was
// typed before it began, so typing ahead would be lost.
func typeAtPrompts(t *testing.T, master *os.File, errOut *syncBuffer, prompt string, lines ...string) {
	t.Helper()
	go func() {
		for i, line := range lines {
			deadline := time.Now().Add(5 * time.Second)
			for strings.Count(errOut.String(), prompt) <= i {
				if time.Now().After(deadline) {
					return
				}
				time.Sleep(10 * time.Millisecond)
			}
			time.Sleep(50 * time.Millisecond)
			_, _ = master.WriteString(line + "\r")
		}
	}()
}

// runPasswordAtATerminal runs benchhub password with a terminal for
// standard input, typing typed at its prompts.
func runPasswordAtATerminal(t *testing.T, path string, typed ...string) (code int, out string, errOut *syncBuffer) {
	t.Helper()
	master, slave, err := pty.Open()
	if err != nil {
		t.Skipf("no pty: %v", err)
	}
	t.Cleanup(func() { _ = master.Close(); _ = slave.Close() })
	var stdout bytes.Buffer
	errOut = &syncBuffer{}
	typeAtPrompts(t, master, errOut, "assword", typed...)
	done := make(chan int, 1)
	go func() { done <- runPassword([]string{"-config", path}, slave, &stdout, errOut) }()
	select {
	case code = <-done:
	case <-time.After(10 * time.Second):
		t.Fatalf("timed out; prompts so far: %q", errOut.String())
	}
	return code, stdout.String(), errOut
}

func TestPasswordAsksTwiceAtATerminal(t *testing.T) {
	path := userConfig(t, "")
	code, out, errOut := runPasswordAtATerminal(t, path, goodPass, goodPass)
	if code != exitOK {
		t.Fatalf("exit %d: %s", code, errOut.String())
	}
	o := load(t, path).Owner
	if bcrypt.CompareHashAndPassword([]byte(o.PasswordHash), []byte(goodPass)) != nil {
		t.Fatalf("owner = %+v", o)
	}
	if strings.Contains(out+errOut.String(), goodPass) {
		t.Fatal("the typed password was echoed")
	}
}

func TestPasswordRefusesPasswordsThatDoNotMatch(t *testing.T) {
	path := userConfig(t, "")
	before, _ := os.ReadFile(path)
	code, _, errOut := runPasswordAtATerminal(t, path, goodPass, "another one")
	if code != exitError || !strings.Contains(errOut.String(), "do not match") {
		t.Fatalf("exit %d: %s", code, errOut.String())
	}
	if after, _ := os.ReadFile(path); !bytes.Equal(before, after) {
		t.Fatal("a failed password changed the file")
	}
}
