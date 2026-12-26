//go:build !windows

package app

import (
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/lyx10101010/embedded-benchhub/internal/config"
	"github.com/lyx10101010/embedded-benchhub/internal/fakedev"
	"github.com/lyx10101010/embedded-benchhub/internal/fakessh"
)

// TestExecWaitsForTheLogin runs a command as soon as an SSH console is
// connected, while the board's shell has not printed its first prompt yet,
// also after the connection was lost, when the old session's prompt is
// still the last thing on the screen.
func TestExecWaitsForTheLogin(t *testing.T) {
	srv, err := fakessh.StartWith(fakessh.Options{User: "root", Password: "board-pw", LoginDelay: 300 * time.Millisecond})
	if err != nil {
		t.Fatal(err)
	}
	defer srv.Close()
	b := newBench(t, func(cfg *config.Config, _ *fakedev.Device) {
		cfg.Targets[0].Consoles = append(cfg.Targets[0].Consoles, config.Console{
			Name: "shell", Driver: "ssh", Address: srv.Addr, User: "root", Password: "board-pw", HostKey: srv.Fingerprint, Newline: "\r", Prompt: `# $`,
		})
	})
	shell, err := board(t, b).Console("shell")
	if err != nil {
		t.Fatal(err)
	}
	const base = "/api/v1/targets/board-01"
	if code, out := b.rest("POST", base+"/control/acquire", agentSecret, nil); code != 200 {
		t.Fatalf("acquire: %d %v", code, out)
	}
	run := func(timeoutMS int) (int, map[string]any) {
		return b.rest("POST", base+"/consoles/shell/exec", agentSecret, map[string]any{"cmd": "uname -a", "timeout_ms": timeoutMS})
	}
	for session := 1; session <= 2; session++ {
		eventually(t, "the shell is open", func() bool { return srv.Sessions() == session && shell.Status().Connected })
		if code, out := run(5000); code != 200 || !strings.HasPrefix(out["output"].(string), "Linux sshdev") {
			t.Fatalf("session %d: the command returned %d %v", session, code, out)
		}
		srv.DropAll()
	}

	// A command whose time is up before the prompt came was never sent.
	eventually(t, "the shell is open", func() bool { return srv.Sessions() == 3 && shell.Status().Connected })
	sent := shell.Status().TXBytes
	if code, out := run(50); code != http.StatusRequestTimeout || !strings.Contains(out["error"].(string), "nothing was sent") {
		t.Errorf("a command before the prompt: %d %v", code, out)
	}
	if n := shell.Status().TXBytes; n != sent {
		t.Errorf("%d bytes were sent to a shell that was not ready", n-sent)
	}
	if code, out := run(5000); code != 200 || !strings.HasPrefix(out["output"].(string), "Linux sshdev") {
		t.Errorf("the next command returned %d %v", code, out)
	}
}
