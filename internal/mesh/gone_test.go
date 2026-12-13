package mesh

import (
	"bufio"
	"context"
	"fmt"
	"io"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/lyx10101010/embedded-benchhub/internal/auth"
)

// goneNote is one call of Options.OnAgentGone.
type goneNote struct{ origin, name, agent string }

// goneRecorder records the notes a hub takes, and their numbers.
type goneRecorder struct {
	mu    sync.Mutex
	notes []goneNote
	seqs  []int64
}

func (g *goneRecorder) note(origin, name, agent string, seq int64) {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.notes = append(g.notes, goneNote{origin, name, agent})
	g.seqs = append(g.seqs, seq)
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
	cn := c.start(t, c.to(b, false))
	b.start(t, b.to(a, false), b.to(c, true))
	an := a.start(t, a.to(b, true))
	// Both ways: lab-c refuses a tunnel from a hub it has no route to
	// yet, and the note would then wait for the next retry.
	eventually(t, "lab-a and lab-c reach each other", func() bool { return an.Reachable("lab-c") && cn.Reachable("lab-a") })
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
		fmt.Fprintf(conn, "POST %s HTTP/1.1\r\nHost: lab-c.mesh\r\nContent-Length: %d\r\n\r\n%s", GonePath, len(body), body)
		resp, err := http.ReadResponse(bufio.NewReader(conn), nil)
		if err != nil {
			t.Fatal(err)
		}
		io.Copy(io.Discard, resp.Body)
		return resp.StatusCode
	}
	if code := post(`{"agents":[{"id":"` + agentID + `","seq":1}]}`); code != http.StatusNoContent {
		t.Fatalf("lab-b's note: %d", code)
	}
	if !gc.has(goneNote{b.id, "lab-b", agentID}) || gc.has(goneNote{a.id, "lab-a", agentID}) {
		t.Fatalf("lab-c's notes: %+v", gc.notes)
	}
	if code := post(`{"agents":[{"id":"nope","seq":1}]}`); code != http.StatusNoContent || gc.count() != 1 {
		t.Fatalf("a note of no agent ID: %d, %d notes", code, gc.count())
	}
	many := strings.Repeat(`{"id":"`+agentID+`","seq":1},`, maxGone+1)
	if code := post(`{"agents":[` + strings.TrimSuffix(many, ",") + `]}`); code != http.StatusForbidden {
		t.Fatalf("a note of too many agents: %d", code)
	}
	if code := post(`not json`); code != http.StatusForbidden {
		t.Fatalf("a malformed note: %d", code)
	}
}

// Notes are numbered in increasing order by the hub that sends them, and
// that hub's requests for the agent carry the number of its last note,
// so the hubs they reach know them for requests sent after it.
func TestAgentGoneNumbersNotes(t *testing.T) {
	a, b := newHub(t, "lab-a", 1), newHub(t, "lab-b", 2)
	recordGone(a, time.Hour)
	gb := recordGone(b, time.Hour)
	bn := b.start(t, b.to(a, false))
	rec := &recorder{}
	// The principal's number, which the recorder's JSON leaves out.
	bn.SetInbound(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if p, ok := auth.From(r.Context()); ok {
			w.Header().Set("X-Gone-Seq", strconv.FormatInt(p.GoneSeq, 10))
		}
		rec.ServeHTTP(w, r)
	}))
	an := a.start(t, a.to(b, true))
	eventually(t, "lab-a reaches lab-b", func() bool { return an.Reachable("lab-b") })
	rt, err := an.Transport(principalOf("agent", "claude"), "lab-b")
	if err != nil {
		t.Fatal(err)
	}
	resp, body := get(t, rt, "/before", nil)
	if h := decodeRecorded(t, body).Header.Get(HeaderGone); h != "" || resp.Header.Get("X-Gone-Seq") != "0" {
		t.Fatalf("before any note: %s %q, principal's %q", HeaderGone, h, resp.Header.Get("X-Gone-Seq"))
	}

	an.goneMu.Lock()
	an.goneLast = time.Now().Add(time.Hour).UnixNano() // as if the clock stepped back
	an.goneMu.Unlock()
	an.AgentGone(agentID)
	eventually(t, "lab-b is told", func() bool { return gb.count() == 1 })
	an.AgentGone(agentID)
	eventually(t, "lab-b is told again", func() bool { return gb.count() == 2 })
	gb.mu.Lock()
	first, second := gb.seqs[0], gb.seqs[1]
	gb.mu.Unlock()
	if second <= first {
		t.Fatalf("notes numbered %d, then %d", first, second)
	}
	resp, body = get(t, rt, "/after", nil)
	want := strconv.FormatInt(second, 10)
	if h := decodeRecorded(t, body).Header.Get(HeaderGone); h != want || resp.Header.Get("X-Gone-Seq") != want {
		t.Fatalf("after the notes: %s %q, principal's %q, want %s", HeaderGone, h, resp.Header.Get("X-Gone-Seq"), want)
	}
	// Only an agent carries a number, and only a positive one.
	for _, h := range []http.Header{{HeaderGone: {"x"}}, {HeaderGone: {"-1"}}} {
		if seq, err := goneSeqHeader(h, "agent"); err == nil {
			t.Errorf("%v: %d", h, seq)
		}
	}
	if _, err := goneSeqHeader(http.Header{HeaderGone: {"5"}}, "human"); err == nil {
		t.Error("an owner with a number")
	}
}
