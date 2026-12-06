package auth

import (
	"bytes"
	"errors"
	"log/slog"
	"strings"
	"testing"
	"time"

	"github.com/lyx10101010/embedded-benchhub/internal/target"
)

// Hub IDs of the mesh tests.
const (
	hubA = "a1a1a1a1a1a1a1a1a1a1a1a1a1a1a1a1"
	hubB = "b2b2b2b2b2b2b2b2b2b2b2b2b2b2b2b2"
)

func TestRemotePrincipal(t *testing.T) {
	a := testAuth(t)
	refused := []struct{ kind, id, name, originID, origin string }{
		{"human", "", LocalName, hubA, "lab-a"},
		{"human", "", SystemName, hubA, "lab-a"},
		{"human", "", "", hubA, "lab-a"},
		{"human", "", " alice", hubA, "lab-a"},
		{"human", botID, "alice", hubA, "lab-a"},
		{"agent", "", "claude", hubA, "lab-a"},
		{"agent", "not-an-id", "claude", hubA, "lab-a"},
		{"agent", botID, "Claude", hubA, "lab-a"},
		{"agent", botID, LocalName, hubA, "lab-a"},
		{"human", "", "alice", "", "lab-a"},
		{"human", "", "alice", "lab-a", "lab-a"},
		{"human", "", "alice", strings.ToUpper(hubA), "lab-a"},
		{"human", "", "alice", hubA, "LAB"},
		{"human", "", "alice", hubA, ""},
		{"robot", "", "alice", hubA, "lab-a"},
		{"", "", "alice", hubA, "lab-a"},
		{"Agent", botID, "claude", hubA, "lab-a"},
	}
	for _, c := range refused {
		if p, err := a.Remote(c.kind, c.id, c.name, c.originID, c.origin); !errors.Is(err, ErrBadClaim) {
			t.Errorf("Remote(%+v) = %+v, %v; want ErrBadClaim", c, p, err)
		}
	}
	p, err := a.Remote("human", "", "Bea B.", hubA, "lab-a")
	if err != nil || p.IsOwner() || p.MayUseBLE() || p.OriginID != hubA || p.Origin != "lab-a" || p.Kind != target.KindHuman {
		t.Fatalf("lab-a's owner: %+v, %v", p, err)
	}
	// An agent of another hub with the ID of one of ours is still theirs.
	q, err := a.Remote("agent", botID, "bot", hubA, "lab-a")
	if err != nil || q.ID != botID || q.Kind != target.KindAgent || q.MayUseBLE() {
		t.Fatalf("lab-a's agent: %+v, %v", q, err)
	}
	ours, _ := a.Lookup("bot-token-0123456789")
	if q.Same(ours.Actor) {
		t.Fatal("lab-a's agent is the same caller as ours")
	}
	r, _ := a.Remote("agent", botID, "bot", hubB, "lab-b")
	if q.Same(r.Actor) {
		t.Fatal("agents of one ID on two hubs are one caller")
	}
}

// The owner and agents of other hubs are as their hub says: Current keeps
// them, and never makes one of them this hub's owner.
func TestCurrentKeepsRemotePrincipals(t *testing.T) {
	a := testAuth(t)
	bea, err := a.Remote("human", "", "bea", hubA, "lab-a")
	if err != nil {
		t.Fatal(err)
	}
	a.SetPeople(testOwner(t), nil)
	if now, ok := a.Current(bea); !ok || now.IsOwner() || now.OriginID != hubA || now.Name != "bea" {
		t.Fatalf("Current of lab-a's owner = %+v, %v", now, ok)
	}
	bot, _ := a.Remote("agent", botID, "bot", hubA, "lab-a")
	if now, ok := a.Current(bot); !ok || now.OriginID != hubA {
		t.Fatalf("Current of lab-a's agent after ours were removed = %+v, %v", now, ok)
	}
	if a.TokenReplaced(bot) {
		t.Fatal("TokenReplaced of a remote agent")
	}
}

func TestLinkTurnThrottles(t *testing.T) {
	a := New(Owner{}, nil)
	a.SetLoginBackoff(50*time.Millisecond, 50*time.Millisecond)
	done, err := a.LinkTurn("192.0.2.7", "lab-b")
	if err != nil {
		t.Fatal(err)
	}
	done(LinkFailed)
	start := time.Now()
	done, err = a.LinkTurn("192.0.2.7", "lab-b")
	if err != nil {
		t.Fatal(err)
	}
	if waited := time.Since(start); waited < 40*time.Millisecond {
		t.Fatalf("the turn after a failure came after %v", waited)
	}
	done(LinkSucceeded)
}

// A handshake that ends uncounted, such as a hub asking again to link
// while its request is recorded, neither slows down the address nor
// makes it forget its earlier failures.
func TestLinkTurnUncounted(t *testing.T) {
	a := New(Owner{}, nil)
	a.SetLoginBackoff(time.Second, 8*time.Second)
	now := time.Date(2026, 12, 5, 12, 0, 0, 0, time.UTC)
	var slept time.Duration
	a.throttle.now = func() time.Time { return now }
	a.throttle.sleep = func(d time.Duration) { slept += d; now = now.Add(d) }
	turn := func(r LinkResult) time.Duration {
		t.Helper()
		slept = 0
		done, err := a.LinkTurn("192.0.2.7", "lab-b")
		if err != nil {
			t.Fatal(err)
		}
		done(r)
		return slept
	}
	for i := range 5 {
		if w := turn(LinkUncounted); w != 0 {
			t.Fatalf("uncounted handshake %d waited %v", i+1, w)
		}
	}
	// After a failure the next handshake waits 1 s, and uncounted ones
	// keep waiting 1 s instead of 2 s, 4 s...
	turn(LinkFailed)
	for i := range 3 {
		if w := turn(LinkUncounted); w != time.Second {
			t.Fatalf("uncounted handshake %d after a failure waited %v, want 1s", i+1, w)
		}
	}
	// ...but the failure is not forgotten: a second one doubles the wait.
	if w := turn(LinkFailed); w != time.Second {
		t.Fatalf("the second failure waited %v", w)
	}
	if w := turn(LinkUncounted); w != 2*time.Second {
		t.Fatalf("after two failures an uncounted handshake waited %v, want 2s", w)
	}
	// A success forgets them.
	turn(LinkSucceeded)
	if w := turn(LinkFailed); w != 0 {
		t.Fatalf("after a success the next handshake waited %v", w)
	}
}

func TestLinkTurnCountsByAddressOnly(t *testing.T) {
	a := New(Owner{}, nil)
	a.SetLoginBackoff(time.Minute, time.Minute)
	// Failures from one address claiming lab-b...
	for range 2 {
		done, err := a.LinkTurn("192.0.2.7", "lab-b")
		if err != nil {
			break
		}
		done(LinkFailed)
	}
	// ...do not delay another address claiming lab-b.
	start := time.Now()
	done, err := a.LinkTurn("192.0.2.9", "lab-b")
	if err != nil {
		t.Fatalf("another address: %v", err)
	}
	if waited := time.Since(start); waited > 100*time.Millisecond {
		t.Fatalf("another address waited %v", waited)
	}
	done(LinkSucceeded)
	// The failing address itself is still held back.
	if _, err := a.LinkTurn("192.0.2.7", "lab-c"); !errors.Is(err, ErrTooManyAttempts) {
		t.Fatalf("the failing address claiming another hub: %v, want ErrTooManyAttempts", err)
	}
}

func TestLinkTurnRefusalIsLogged(t *testing.T) {
	a := New(Owner{}, nil)
	var buf bytes.Buffer
	a.SetLogger(slog.New(slog.NewTextHandler(&buf, nil)))
	a.SetLoginBackoff(time.Minute, time.Minute)
	done, err := a.LinkTurn("192.0.2.8", "lab-b")
	if err != nil {
		t.Fatal(err)
	}
	done(LinkFailed)
	// The next turn is a minute away, past the longest wait.
	if _, err := a.LinkTurn("192.0.2.8", "lab-b"); !errors.Is(err, ErrTooManyAttempts) {
		t.Fatalf("second turn: %v, want ErrTooManyAttempts", err)
	}
	if log := buf.String(); !strings.Contains(log, "via=mesh") || !strings.Contains(log, "lab-b") {
		t.Fatalf("log %q", log)
	}
}

// A neighbour's claim is kept with the principal: when the local user of
// that name, who decided the kind, goes away, the kind falls back to what
// was claimed, not to what the local user was.
