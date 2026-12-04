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

func TestUserAddAsksTwiceAtATerminal(t *testing.T) {
	master, slave, err := pty.Open()
	if err != nil {
		t.Skipf("no pty: %v", err)
	}
	t.Cleanup(func() { _ = master.Close(); _ = slave.Close() })
	path := userConfig(t, "")
	var out bytes.Buffer
	var errOut syncBuffer
	typeAtPrompts(t, master, &errOut, "assword", goodPass, goodPass)
	done := make(chan int, 1)
	go func() { done <- runUser([]string{"add", "erin", "-config", path}, slave, &out, &errOut) }()
	select {
	case code := <-done:
		if code != exitOK {
			t.Fatalf("exit %d: %s", code, errOut.String())
		}
	case <-time.After(10 * time.Second):
		t.Fatalf("timed out; prompts so far: %q", errOut.String())
	}
	u, ok := load(t, path).User("erin")
	if !ok || bcrypt.CompareHashAndPassword([]byte(u.PasswordHash), []byte(goodPass)) != nil {
		t.Fatalf("erin = %+v, %v", u, ok)
	}
	if strings.Contains(out.String()+errOut.String(), goodPass) {
		t.Fatal("the typed password was echoed")
	}
}

func TestUserAddRefusesPasswordsThatDoNotMatch(t *testing.T) {
	master, slave, err := pty.Open()
	if err != nil {
		t.Skipf("no pty: %v", err)
	}
	t.Cleanup(func() { _ = master.Close(); _ = slave.Close() })
	path := userConfig(t, "")
	before, _ := os.ReadFile(path)
	var out bytes.Buffer
	var errOut syncBuffer
	typeAtPrompts(t, master, &errOut, "assword", goodPass, "another one")
	done := make(chan int, 1)
	go func() { done <- runUser([]string{"add", "erin", "-config", path}, slave, &out, &errOut) }()
	select {
	case code := <-done:
		if code != exitError || !strings.Contains(errOut.String(), "do not match") {
			t.Fatalf("exit %d: %s", code, errOut.String())
		}
	case <-time.After(10 * time.Second):
		t.Fatalf("timed out; prompts so far: %q", errOut.String())
	}
	after, _ := os.ReadFile(path)
	if !bytes.Equal(before, after) || strings.Contains(out.String(), "token: ") {
		t.Fatal("a failed add changed the file or printed a token")
	}
}
