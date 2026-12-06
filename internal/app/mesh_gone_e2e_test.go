//go:build !windows

package app

import (
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/lyx10101010/embedded-benchhub/internal/config"
	"github.com/lyx10101010/embedded-benchhub/internal/fakedev"
	"github.com/lyx10101010/embedded-benchhub/internal/target"
)

// claudeOfA is claude of lab-a as lab-c knows it.
var claudeOfA = target.Actor{Kind: target.KindAgent, Name: "claude", Origin: "lab-a"}

// acquireAsClaude has claude of lab-a take uart0 of lab-c/board-01, and
// waits until lab-c sees it.
func acquireAsClaude(t *testing.T, mb *meshBench, secret string) {
	t.Helper()
	cs := mb.hub("lab-a").mcp(secret)
	if out, isErr := call(t, cs, "acquire_control", map[string]any{"target": "lab-c/board-01", "consoles": []string{"uart0"}}); isErr {
		t.Fatalf("acquire: %s", out)
	}
	if !holdsLike(board(t, mb.hub("lab-c")), claudeOfA, "uart0") {
		t.Fatalf("uart0 of lab-c: %+v", holderOfConsole(board(t, mb.hub("lab-c")), "uart0"))
	}
}

// An agent removed on its hub, or given a new token there, loses at once
// what it holds on another hub's board: its hub tells every hub it
// reaches, through the tunnel for those behind a neighbour.
func TestMeshRemovedAgentReleasedAtOnce(t *testing.T) {
	for name, end := range map[string]func(t *testing.T, a *bench) string{
		"removed": func(t *testing.T, a *bench) string {
			if code, body := a.admin("DELETE", "/api/v1/admin/agents/"+claudeID, nil); code != http.StatusNoContent && code != http.StatusOK {
				t.Fatalf("remove claude: %d %v", code, body)
			}
			return ""
		},
		"new token": func(t *testing.T, a *bench) string {
			code, body := a.admin("POST", "/api/v1/admin/agents/"+claudeID+"/token", nil)
			tok, _ := body["token"].(string)
			if code != http.StatusOK || tok == "" {
				t.Fatalf("new token: %d %v", code, body)
			}
			return tok
		},
	} {
		t.Run(name, func(t *testing.T) {
			mb := newMeshBenches(t, line3, nil)
			a, c := mb.hub("lab-a"), mb.hub("lab-c")
			acquireAsClaude(t, mb, agentSecret)
			tok := end(t, a)
			tg := board(t, c)
			deadline := time.Now().Add(5 * time.Second)
			for holdsLike(tg, claudeOfA, "uart0") {
				if time.Now().After(deadline) {
					t.Fatal("lab-c still has claude of lab-a holding uart0")
				}
				time.Sleep(20 * time.Millisecond)
			}
			found := false
			evs, _ := tg.Events().Since(0)
			for _, e := range evs {
				found = found || strings.Contains(e.Detail, "removed or got a new token on lab-a")
			}
			if !found {
				t.Fatalf("lab-c's timeline: %+v", evs)
			}
			if tok == "" {
				return
			}
			// With its new token the agent works again, and the note is
			// not held against it.
			acquireAsClaude(t, mb, tok)
			time.Sleep(6 * time.Second) // past a retry of the notes
			if !holdsLike(tg, claudeOfA, "uart0") {
				t.Fatal("claude's new control on lab-c was released")
			}
		})
	}
}

// A hub that is not reached when the agent goes is told when it is
// reached again, and releases then, before its holder grace runs out.
func TestMeshRemovedAgentReleasedWhenReachedAgain(t *testing.T) {
	mb := newMeshBenches(t, line3, nil)
	a, b, c := mb.hub("lab-a"), mb.hub("lab-b"), mb.hub("lab-c")
	acquireAsClaude(t, mb, agentSecret)
	if code, body := b.admin("PUT", "/api/v1/admin/mesh/links/lab-c", map[string]any{"off": true}); code != http.StatusOK {
		t.Fatalf("link lab-b to lab-c off: %d %v", code, body)
	}
	eventually(t, "lab-a loses lab-c", func() bool { return !a.app.node.Reachable("lab-c") })
	if code, body := a.admin("DELETE", "/api/v1/admin/agents/"+claudeID, nil); code != http.StatusNoContent && code != http.StatusOK {
		t.Fatalf("remove claude: %d %v", code, body)
	}
	time.Sleep(time.Second)
	tg := board(t, c)
	if !holdsLike(tg, claudeOfA, "uart0") {
		t.Fatal("lab-c released claude without being told: the holder grace keeps it")
	}
	if code, body := b.admin("PUT", "/api/v1/admin/mesh/links/lab-c", map[string]any{"off": false}); code != http.StatusOK {
		t.Fatalf("link lab-b to lab-c on: %d %v", code, body)
	}
	eventually(t, "lab-c releases claude of lab-a", func() bool { return !holdsLike(tg, claudeOfA, "uart0") })
}

// A note that arrives after the agent took control with a request its
// hub sent after that note (the agent's new token) leaves that control
// alone; control taken before the note is released.
func TestLateGoneNoteKeepsNewControl(t *testing.T) {
	b := newBench(t, func(cfg *config.Config, _ *fakedev.Device) {
		cfg.Targets[0].Share = &config.Share{Others: "operate"}
	})
	tg := board(t, b)
	const hubA = "a1a1a1a1a1a1a1a1a1a1a1a1a1a1a1a1"
	renewed := target.Actor{Kind: target.KindAgent, ID: claudeID, Name: "claude", OriginID: hubA, Origin: "lab-a", GoneSeq: 2000}
	if _, err := tg.Acquire(renewed, []string{"uart0"}); err != nil {
		t.Fatal(err)
	}
	b.app.remoteAgentGone(hubA, "lab-a", claudeID, 2000)
	if !holdsLike(tg, renewed, "uart0") {
		t.Fatal("a late note released control taken after it")
	}
	b.app.remoteAgentGone(hubA, "lab-a", claudeID, 2001)
	if holdsLike(tg, renewed, "uart0") {
		t.Fatal("a later note left control taken before it")
	}
}
