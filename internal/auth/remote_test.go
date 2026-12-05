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

// meshUsers are this hub's users in the mesh tests: an agent and an
// administrator who may use Bluetooth.
func meshUsers() []User {
	return []User{
		{Name: "claude", Kind: target.KindAgent, Token: "claude-token-0123456789"},
		{Name: "boss", Kind: target.KindHuman, Admin: true, BLE: true, Token: "boss-token-0123456789"},
	}
}

func TestRemotePrincipal(t *testing.T) {
	a := New(meshUsers())
	refused := []struct{ name, kind, origin string }{
		{LocalName, "human", "lab-a"},
		{SystemName, "human", "lab-a"},
		{"Bad Name", "human", "lab-a"},
		{"", "human", "lab-a"},
		{"local@lab-x", "human", "lab-a"},
		{"local@", "human", "lab-a"},
		{"alice@lab-a", "human", "lab-a"},
		{"alice", "human", "LAB"},
		{"alice", "human", ""},
		{"alice", "robot", "lab-a"},
		{"alice", "", "lab-a"},
		{"claude", "Agent", "lab-a"},
	}
	for _, c := range refused {
		if p, err := a.Remote(c.name, c.kind, c.origin); !errors.Is(err, ErrBadClaim) {
			t.Errorf("Remote(%q, %q, %q) = %+v, %v; want ErrBadClaim", c.name, c.kind, c.origin, p, err)
		}
	}

	p, err := a.Remote("claude", "human", "lab-a")
	if err != nil || p.Kind != target.KindAgent || p.Name != "claude" || p.Origin != "lab-a" {
		t.Errorf("claude claimed human: %+v, %v; want this hub's agent", p, err)
	}
	p, err = a.Remote("boss", "human", "lab-a")
	if err != nil || p.Admin || p.BLE || p.Origin != "lab-a" || p.Kind != target.KindHuman {
		t.Errorf("boss: %+v, %v; want a plain human from lab-a", p, err)
	}
	p, err = a.Remote("dora", "agent", "lab-a")
	if err != nil || p.Kind != target.KindAgent || p.Name != "dora" || p.Origin != "lab-a" {
		t.Errorf("dora: %+v, %v", p, err)
	}
	p, err = a.Remote("erin", "human", "lab-a")
	if err != nil || p.Kind != target.KindHuman || p.Admin || p.BLE {
		t.Errorf("erin: %+v, %v", p, err)
	}
}

// The person at another hub's bench machine is no longer anyone special:
// local@<hub> is refused like any other name that is no user name, also
// from the hub it names.
func TestRemoteRefusesLocalAtHub(t *testing.T) {
	a := New(meshUsers())
	for _, origin := range []string{"lab-a", "lab-b"} {
		if p, err := a.Remote("local@lab-a", "human", origin); !errors.Is(err, ErrBadClaim) {
			t.Errorf("Remote(local@lab-a) from %s = %+v, %v; want ErrBadClaim", origin, p, err)
		}
	}
}

func TestCurrentKeepsRemotePrincipals(t *testing.T) {
	a := New(meshUsers())
	boss, err := a.Remote("boss", "human", "lab-a")
	if err != nil {
		t.Fatal(err)
	}
	// A principal that claims more than Remote gives is cut back too.
	boss.Admin, boss.BLE = true, true
	if now, ok := a.Current(boss); !ok || now.Admin || now.BLE || now.Origin != "lab-a" || now.Name != "boss" {
		t.Fatalf("Current of remote boss = %+v, %v", now, ok)
	}

	claude, err := a.Remote("claude", "agent", "lab-a")
	if err != nil {
		t.Fatal(err)
	}
	users := meshUsers()
	users[0].Kind = target.KindHuman
	a.SetUsers(users)
	if now, ok := a.Current(claude); !ok || now.Kind != target.KindHuman || now.Origin != "lab-a" {
		t.Fatalf("Current of remote claude after it became a human = %+v, %v", now, ok)
	}

	dora, err := a.Remote("dora", "agent", "lab-a")
	if err != nil {
		t.Fatal(err)
	}
	if now, ok := a.Current(dora); !ok || now.Name != "dora" || now.Kind != target.KindAgent || now.Origin != "lab-a" {
		t.Fatalf("Current of remote dora = %+v, %v", now, ok)
	}

	forged := Principal{Actor: target.Actor{Kind: target.KindHuman, Name: LocalName, Admin: true, Origin: "lab-a"}, BLE: true}
	if now, ok := a.Current(forged); ok {
		t.Fatalf("Current of a remote %q = %+v, still there", LocalName, now)
	}
}

func TestLinkTurnThrottles(t *testing.T) {
	a := New(nil)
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
	a := New(nil)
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
	a := New(nil)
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
	a := New(nil)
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
func TestCurrentFallsBackToTheClaimedKind(t *testing.T) {
	users := []User{{Name: "carl", Kind: target.KindHuman, Token: "carl-token-0123456789"}}
	a := New(users)
	p, err := a.Remote("carl", "agent", "lab-a")
	if err != nil {
		t.Fatal(err)
	}
	if p.Kind != target.KindHuman {
		t.Fatalf("carl claimed agent while a human carl is here: %+v", p)
	}
	now, ok := a.Current(p)
	if !ok || now.Kind != target.KindHuman {
		t.Fatalf("Current while human carl is here = %+v, %v", now, ok)
	}
	a.SetUsers(nil)
	now, ok = a.Current(now)
	if !ok || now.Kind != target.KindAgent || now.Name != "carl" || now.Origin != "lab-a" {
		t.Fatalf("Current after human carl was removed = %+v, %v; want the claimed agent", now, ok)
	}
	// And back: a local human of that name decides again.
	a.SetUsers(users)
	if now, ok = a.Current(now); !ok || now.Kind != target.KindHuman {
		t.Fatalf("Current after human carl came back = %+v, %v", now, ok)
	}
}
