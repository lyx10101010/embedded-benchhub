package auth

import (
	"bytes"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"
	"unicode/utf8"
)

// login is Login with the outcome as a bool, for tests that only care
// whether a login worked.
// name is ignored: the owner signs in with the password alone.
func login(a *Auth, from, name, pw string) (string, Principal, bool) {
	_ = name
	id, p, err := a.Login(from, pw)
	return id, p, err == nil
}

// password is Password with the outcome as a bool.
func password(a *Auth, from, name, pw string) (Principal, bool) {
	_ = name
	p, err := a.Password(from, pw)
	return p, err == nil
}

// quick turns off the delay after failed logins, for tests that fail
// logins on purpose but are not about the delay.
func quick(a *Auth) *Auth {
	a.SetLoginBackoff(0, 0)
	return a
}

// fakeClock makes a's throttle wait on a clock that only moves when it
// sleeps, and returns a function that runs one attempt and reports how
// long it waited.
func fakeClock(a *Auth) (clock *time.Time, attempt func(from, name, pw string, viaSSH bool) (time.Duration, bool)) {
	now := time.Date(2026, 12, 4, 12, 0, 0, 0, time.UTC)
	clock = &now
	var slept time.Duration
	a.throttle.now = func() time.Time { return *clock }
	a.throttle.sleep = func(d time.Duration) { slept += d; *clock = clock.Add(d) }
	return clock, func(from, name, pw string, viaSSH bool) (time.Duration, bool) {
		slept = 0
		var ok bool
		if viaSSH {
			_, ok = password(a, from, name, pw)
		} else {
			_, _, ok = login(a, from, name, pw)
		}
		return slept, ok
	}
}

// Failed logins from one address slow down its next attempts, doubling up
// to 5 s, over the web and SSH alike, and a success starts over.
func TestFailedLoginsSlowDown(t *testing.T) {
	a := testAuth(t)
	clock, attempt := fakeClock(a)

	const lan = "192.0.2.10"
	want := []time.Duration{0, 250 * time.Millisecond, 500 * time.Millisecond, time.Second, 2 * time.Second, 4 * time.Second, 5 * time.Second, 5 * time.Second}
	for i, w := range want {
		if d, ok := attempt(lan, "", "wrong-password", i%3 == 0); ok || d != w {
			t.Fatalf("attempt %d: waited %v, ok %v; want %v", i+1, d, ok, w)
		}
	}
	// The right password still waits its turn, then starts over.
	if d, ok := attempt(lan, "", "alice-password", false); !ok || d != 5*time.Second {
		t.Fatalf("right password: waited %v, ok %v", d, ok)
	}
	if d, ok := attempt(lan, "", "wrong-password", true); ok || d != 0 {
		t.Fatalf("first failure after a success waited %v", d)
	}
	// Time that has passed counts toward the delay, and old failures are
	// forgotten.
	*clock = clock.Add(100 * time.Millisecond)
	if d, _ := attempt(lan, "", "wrong-password", false); d != 150*time.Millisecond {
		t.Fatalf("after 100 ms: waited %v, want 150ms", d)
	}
	*clock = clock.Add(forgetAfter + time.Second)
	if d, _ := attempt(lan, "", "wrong-password", false); d != 0 {
		t.Fatalf("after %v: waited %v", forgetAfter, d)
	}
}

// Guessing from one address never slows the owner's sign-in from
// another: not after hundreds of failures one after another, nor while it
// has many attempts in flight at once.
func TestFailuresFromOneAddressDoNotSlowAnother(t *testing.T) {
	a := testAuth(t)
	_, attempt := fakeClock(a)
	const attacker, owner = "198.51.100.7", "192.0.2.7"
	for i := range 300 {
		if _, ok := attempt(attacker, "", "wrong-password", i%2 == 0); ok {
			t.Fatal("a wrong password was accepted")
		}
		if i%25 != 0 {
			continue
		}
		if d, ok := attempt(owner, "", "alice-password", i%50 == 0); !ok || d != 0 {
			t.Fatalf("after %d failures from another address the owner waited %v, ok %v", i+1, d, ok)
		}
	}
	// A wrong password from the owner's address is that address's own
	// failure: it waits nothing either.
	if d, ok := attempt(owner, "", "wrong-password", false); ok || d != 0 {
		t.Fatalf("the owner's typo waited %v, ok %v", d, ok)
	}

	// Many attempts at once from one fresh address: they take its turns
	// one after another, and those past maxWait are refused, so they
	// stay well under the hub-wide limit.
	th := a.throttle
	th.sleep = func(time.Duration) {}
	const burst = "203.0.113.7"
	took := 0
	for range 100 {
		if _, ok := th.wait(burst); ok {
			took++
		}
	}
	if took == 0 || took > 10 {
		t.Fatalf("%d of 100 attempts at once took a turn", took)
	}
	th.sleep = func(d time.Duration) { t.Fatalf("another address waited %v", d) }
	if _, ok := th.wait("192.0.2.8"); !ok {
		t.Fatal("another address was refused")
	}
	th.record("192.0.2.8", true)
}

// Guessing from many addresses together reaches the hub-wide limit: past
// hubBurst outstanding failures, an attempt from anywhere, even with the
// right password from a fresh address, waits its turn, one per hubEvery,
// and is refused when the turn is more than maxWait away.
func TestBroadAttackHitsTheHubWideLimit(t *testing.T) {
	a := testAuth(t)
	clock, attempt := fakeClock(a)
	start := *clock
	// Each address fails once: its own backoff never delays it.
	for i := range hubBurst {
		if d, ok := attempt(fmt.Sprintf("198.51.100.%d", i), "", "wrong-password", i%2 == 0); ok || d != 0 {
			t.Fatalf("failure %d from a fresh address: waited %v, ok %v", i+1, d, ok)
		}
	}
	if !clock.Equal(start) {
		t.Fatalf("the clock moved by %v", clock.Sub(start))
	}
	if d, ok := attempt("192.0.2.70", "", "alice-password", false); !ok || d != hubEvery {
		t.Fatalf("the right password at the limit: waited %v, ok %v; want %v", d, ok, hubEvery)
	}
	// The success gave its share back: the next attempt waits only for
	// the drain since.
	if d, _ := attempt("192.0.2.71", "", "wrong-password", true); d != 0 {
		t.Fatalf("after the success: waited %v", d)
	}
	if d, _ := attempt("192.0.2.72", "", "wrong-password", false); d != hubEvery {
		t.Fatalf("the next failure: waited %v, want %v", d, hubEvery)
	}

	// Attempts that arrive together queue for hub-wide turns, and those
	// past maxWait are refused at once, whatever their address.
	a.throttle.sleep = func(time.Duration) {}
	refused := false
	for i := range 100 {
		if _, ok := a.throttle.wait(fmt.Sprintf("203.0.113.%d", i)); !ok {
			refused = true
			break
		}
	}
	if !refused {
		t.Fatal("no attempt was refused at the hub-wide limit")
	}
	_, _, err := a.Login("192.0.2.73", "alice-password")
	if !errors.Is(err, ErrTooManyAttempts) {
		t.Fatalf("the right password past the hub-wide limit: %v", err)
	}
	// Mesh handshakes and setup codes count by address only.
	if _, ok := a.throttle.waitAddr("192.0.2.74"); !ok {
		t.Fatal("a handshake was refused by the hub-wide limit")
	}
}

// Attempts from one address that arrive together take turns: each starts
// a delay after the one before, instead of all after the same delay.
func TestParallelLoginsTakeTurns(t *testing.T) {
	a := testAuth(t)
	clock := time.Date(2026, 12, 4, 12, 0, 0, 0, time.UTC)
	a.throttle.now = func() time.Time { return clock }
	const n = 4
	var mu sync.Mutex
	var waits []time.Duration
	all := make(chan struct{})
	a.throttle.sleep = func(d time.Duration) {
		mu.Lock()
		waits = append(waits, d)
		if len(waits) == n {
			close(all)
		}
		mu.Unlock()
		// Every attempt has taken its turn before any goes on.
		select {
		case <-all:
		case <-time.After(5 * time.Second):
		}
	}
	const from = "192.0.2.30"
	if _, _, ok := login(a, from, "nobody", "x"); ok {
		t.Fatal("an unknown user logged in")
	}
	var wg sync.WaitGroup
	for i := range n {
		wg.Add(1)
		go func() {
			defer wg.Done()
			password(a, from, fmt.Sprintf("guess%d", i), "wrong-password")
		}()
	}
	wg.Wait()
	slices.Sort(waits)
	if len(waits) != n {
		t.Fatalf("waits %v, want %d", waits, n)
	}
	// Each attempt in flight counts as a failure for the next turn: after
	// one failure, the turns are 250 ms away, then 500 ms, 1 s and 2 s
	// after each other.
	want := []time.Duration{250 * time.Millisecond, 750 * time.Millisecond, 1750 * time.Millisecond, 3750 * time.Millisecond}
	if !slices.Equal(waits, want) {
		t.Fatalf("parallel attempts waited %v, want %v", waits, want)
	}
}

// A login refused because its turn is too far away fails with
// ErrTooManyAttempts and says when to try again, and the refusal is
// logged with the address.
func TestTooManyAttemptsIsReportedAndLogged(t *testing.T) {
	a := testAuth(t)
	var log bytes.Buffer
	a.SetLogger(slog.New(slog.NewTextHandler(&log, nil)))
	a.SetLoginBackoff(time.Minute, time.Minute)
	clock := time.Date(2026, 12, 4, 12, 0, 0, 0, time.UTC)
	a.throttle.now = func() time.Time { return clock }
	a.throttle.sleep = func(time.Duration) { t.Fatal("an attempt waited") }
	if _, _, err := a.Login("192.0.2.60", "wrong-password"); !errors.Is(err, ErrBadLogin) {
		t.Fatalf("first failure: %v", err)
	}
	// From the same address, whose turn is now too far away.
	const other = "192.0.2.60"
	_, err := a.Password(other, "alice-password")
	var many *TooManyAttemptsError
	if !errors.As(err, &many) || !errors.Is(err, ErrTooManyAttempts) || errors.Is(err, ErrBadLogin) ||
		many.RetryAfter != 30*time.Second || many.RetrySeconds() != 30 {
		t.Fatalf("refused attempt: %v", err)
	}
	line := log.String()
	if !strings.Contains(line, "level=WARN") || !strings.Contains(line, "from="+other) || !strings.Contains(line, "via=ssh") {
		t.Fatalf("log %q", line)
	}
	long := strings.Repeat("y", 500)
	if got := logName(long); len(got) > 70 || !strings.HasSuffix(got, "…") {
		t.Fatalf("a long name is logged as %q", got)
	}
	if got := logName(strings.Repeat("é", 40)); !utf8.ValidString(got) {
		t.Fatalf("a long name is cut inside a character: %q", got)
	}
}

// An attempt whose turn is more than maxWait away is refused at once,
// without a comparison: attempts sent together cannot queue up without
// end.
func TestLoginTurnsDoNotQueueWithoutEnd(t *testing.T) {
	a := testAuth(t)
	clock := time.Date(2026, 12, 4, 12, 0, 0, 0, time.UTC)
	a.throttle.now = func() time.Time { return clock }
	var slept time.Duration
	a.throttle.sleep = func(d time.Duration) { slept = max(slept, d) }
	compare := compareHash
	t.Cleanup(func() { compareHash = compare })
	compared := 0
	compareHash = func(hash, pw []byte) error { compared++; return compare(hash, pw) }
	for range 20 {
		password(a, "192.0.2.40", "bob", "wrong-password")
	}
	if slept > maxWait {
		t.Fatalf("an attempt waited %v, more than %v", slept, maxWait)
	}
	// The clock does not move, so the turns run out after a few attempts.
	if compared == 0 || compared >= 20 {
		t.Fatalf("%d of 20 attempts compared a password", compared)
	}
	before := compared
	if _, ok := password(a, "192.0.2.40", "bob", "alice-password"); ok || compared != before {
		t.Fatalf("an attempt past maxWait: ok %v, compared %d", ok, compared-before)
	}
}

// A flood of failures from many addresses does not grow memory without
// end.
func TestFailedLoginsMemoryIsBounded(t *testing.T) {
	a := quick(New(Owner{}, nil))
	compare := compareHash
	t.Cleanup(func() { compareHash = compare })
	compareHash = func([]byte, []byte) error { return errors.New("mismatch") }
	// The delay is off in quick; the bound must hold with it on too. The
	// hub-wide limit would make the flood wait for real.
	a.SetLoginBackoff(time.Nanosecond, time.Nanosecond)
	a.throttle.hubEvery = 0
	for i := range maxTracked + 100 {
		password(a, fmt.Sprintf("198.51.%d.%d", i/256, i%256), fmt.Sprintf("nobody%d", i), "x")
	}
	a.throttle.mu.Lock()
	addrs := len(a.throttle.addrs)
	a.throttle.mu.Unlock()
	if addrs > maxTracked {
		t.Fatalf("%d addresses remembered, at most %d allowed", addrs, maxTracked)
	}
}

// At most four password comparisons run at once, however many logins
// arrive together.
func TestPasswordComparisonsAreBounded(t *testing.T) {
	a := quick(testAuth(t))
	compare := compareHash
	t.Cleanup(func() { compareHash = compare })
	var mu sync.Mutex
	running, most := 0, 0
	compareHash = func(hash, pw []byte) error {
		mu.Lock()
		running++
		most = max(most, running)
		mu.Unlock()
		time.Sleep(20 * time.Millisecond)
		mu.Lock()
		running--
		mu.Unlock()
		return compare(hash, pw)
	}
	var wg sync.WaitGroup
	for i := range 16 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			from := fmt.Sprintf("203.0.113.%d", i)
			if i%2 == 0 {
				login(a, from, "alice", "wrong-password")
			} else {
				password(a, from, "nobody", "wrong-password")
			}
		}()
	}
	wg.Wait()
	if most != maxComparing {
		t.Fatalf("%d comparisons ran at once, want %d", most, maxComparing)
	}
}

// An IPv6 host has a whole /64 to send from: its addresses are counted
// as one, so it cannot skip the per-address backoff by changing its
// address. An IPv4 address counts as itself however it is written.
func TestThrottleCountsIPv6By64(t *testing.T) {
	a := testAuth(t)
	_, attempt := fakeClock(a)
	for i := range 3 {
		attempt(fmt.Sprintf("2001:db8:1:2::%x", i+1), "", "wrong-password", false)
	}
	if d, _ := attempt("2001:db8:1:2:ffff::1", "", "wrong-password", false); d == 0 {
		t.Fatal("a new address in the same /64 did not wait")
	}
	if d, _ := attempt("2001:db8:1:3::1", "", "wrong-password", false); d != 0 {
		t.Fatalf("another /64 waited %v", d)
	}
	attempt("192.0.2.20", "", "wrong-password", false)
	if d, _ := attempt("::ffff:192.0.2.20", "", "wrong-password", false); d == 0 {
		t.Fatal("an IPv4-mapped address counted apart from its IPv4 form")
	}
	for from, want := range map[string]string{
		"2001:db8:1:2:3:4:5:6":  "2001:db8:1:2::/64",
		"[2001:db8::1%eth0]:22": "2001:db8::/64",
		"::ffff:192.0.2.1":      "192.0.2.1",
		"192.0.2.1:7300":        "192.0.2.1",
		"pipe":                  "pipe",
	} {
		if got := addrKey(from); got != want {
			t.Errorf("addrKey(%q) = %q, want %q", from, got, want)
		}
	}
}
