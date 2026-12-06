package mesh

import (
	"bufio"
	"context"
	"fmt"
	"io"
	"net/http"
	"strings"
	"sync"
	"testing"
	"time"
)

// goneNote is one call of Options.OnAgentGone.
type goneNote struct{ origin, name, agent string }

// goneRecorder records the notes a hub takes.
type goneRecorder struct {
	mu    sync.Mutex
	notes []goneNote
}

func (g *goneRecorder) note(origin, name, agent string, _ time.Time) {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.notes = append(g.notes, goneNote{origin, name, agent})
}

func (g *goneRecorder) has(n goneNote) bool {
	g.mu.Lock()
	defer g.mu.Unlock()
	for _, got := range g.notes {
		if got == n {
			return true
		}
	}
	return false
}

func (g *goneRecorder) count() int {
	g.mu.Lock()
	defer g.mu.Unlock()
	return len(g.notes)
}

// recordGone makes h's node record the notes it takes, and keep its own
// for keep.
func recordGone(h *testHub, keep time.Duration) *goneRecorder {
	g := &goneRecorder{}
	h.tweak = func(o *Options) {
		o.OnAgentGone = g.note
		o.GoneKeep = func() time.Duration { return keep }
	}
	return g
}

// A hub tells every hub it reaches that its agent is gone: its neighbour
// over the link, and a hub behind it through the tunnel. Each takes the
// note as from that hub, whose key it saw.
func TestAgentGoneReachesEveryHub(t *testing.T) {
	a, b, c := newHub(t, "lab-a", 1), newHub(t, "lab-b", 2), newHub(t, "lab-c", 3)
	recordGone(a, time.Hour)
	gb, gc := recordGone(b, time.Hour), recordGone(c, time.Hour)
	c.start(t, c.to(b, false))
	b.start(t, b.to(a, false), b.to(c, true))
	an := a.start(t, a.to(b, true))
	eventually(t, "lab-a reaches lab-c", func() bool { return an.Reachable("lab-c") })
	an.AgentGone(agentID)
	want := goneNote{a.id, "lab-a", agentID}
	eventually(t, "lab-b and lab-c are told", func() bool { return gb.has(want) && gc.has(want) })
	// Told once: the retries leave a hub that took the note alone.
	time.Sleep(goneRetry + time.Second)
	if gb.count() != 1 || gc.count() != 1 {
		t.Fatalf("notes: lab-b %d, lab-c %d", gb.count(), gc.count())
	}
}

// A hub that is not reached when the agent goes is told when it is
// reached, within the keep time; after it, it is not.
func TestAgentGoneReachesAHubThatComesLater(t *testing.T) {
	a, b, c, d := newHub(t, "lab-a", 1), newHub(t, "lab-b", 2), newHub(t, "lab-c", 3), newHub(t, "lab-d", 4)
	recordGone(a, 3*time.Second)
	gc, gd := recordGone(c, time.Hour), recordGone(d, time.Hour)
	bn := b.start(t, b.to(a, false))
	an := a.start(t, a.to(b, true))
	eventually(t, "lab-a reaches lab-b", func() bool { return an.Reachable("lab-b") })
	an.AgentGone(agentID)

	// lab-c comes up behind lab-b afterwards.
	c.start(t, c.to(b, false))
	if err := bn.SetConfig(b.config(b.to(a, false), b.to(c, true))); err != nil {
		t.Fatal(err)
	}
	eventually(t, "lab-c is told", func() bool { return gc.has(goneNote{a.id, "lab-a", agentID}) })

	// lab-d comes up past the keep time, and is not.
	time.Sleep(3 * time.Second)
	d.start(t, d.to(b, false))
	if err := bn.SetConfig(b.config(b.to(a, false), b.to(c, true), b.to(d, true))); err != nil {
		t.Fatal(err)
	}
	eventually(t, "lab-a reaches lab-d", func() bool { return an.Reachable("lab-d") })
	time.Sleep(goneRetry + time.Second)
	if gd.count() != 0 {
		t.Fatalf("lab-d was told a note past its keep time")
	}
}

// A note is always about the agents of the hub that sends it: a middle
// hub cannot tell another that an agent of the hub behind it is gone.
// Malformed notes are refused, and agent IDs that are none ignored.
func TestAgentGoneIsTheSendersOwn(t *testing.T) {
	a, b, c := newHub(t, "lab-a", 1), newHub(t, "lab-b", 2), newHub(t, "lab-c", 3)
	gc := recordGone(c, time.Hour)
	c.start(t, c.to(b, false))
	bn := b.start(t, b.to(a, false), b.to(c, true))
	an := a.start(t, a.to(b, true))
	eventually(t, "lab-a reaches lab-c", func() bool { return an.Reachable("lab-c") && bn.Reachable("lab-c") })
	post := func(body string) int {
		t.Helper()
		conn, err := bn.openStream(context.Background(), "lab-c")
		if err != nil {
			t.Fatal(err)
		}
		defer conn.Close()
		conn.SetDeadline(time.Now().Add(5 * time.Second))
		fmt.Fprintf(conn, "POST %s HTTP/1.1\r\nHost: lab-c.mesh\r\nContent-Length: %d\r\nBenchhub-Mesh-Origin: %s\r\n\r\n%s", GonePath, len(body), a.id, body)
		resp, err := http.ReadResponse(bufio.NewReader(conn), nil)
		if err != nil {
			t.Fatal(err)
		}
		io.Copy(io.Discard, resp.Body)
		return resp.StatusCode
	}
	if code := post(`{"agents":[{"id":"` + agentID + `","at":1}]}`); code != http.StatusNoContent {
		t.Fatalf("lab-b's note: %d", code)
	}
	if !gc.has(goneNote{b.id, "lab-b", agentID}) || gc.has(goneNote{a.id, "lab-a", agentID}) {
		t.Fatalf("lab-c's notes: %+v", gc.notes)
	}
	if code := post(`{"agents":[{"id":"nope","at":1}]}`); code != http.StatusNoContent || gc.count() != 1 {
		t.Fatalf("a note of no agent ID: %d, %d notes", code, gc.count())
	}
	many := strings.Repeat(`{"id":"`+agentID+`","at":1},`, maxGone+1)
	if code := post(`{"agents":[` + strings.TrimSuffix(many, ",") + `]}`); code != http.StatusForbidden {
		t.Fatalf("a note of too many agents: %d", code)
	}
	if code := post(`not json`); code != http.StatusForbidden {
		t.Fatalf("a malformed note: %d", code)
	}
}
