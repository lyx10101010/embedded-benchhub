package auth

import (
	"errors"
	"fmt"
	"slices"
	"sync"
	"testing"
	"time"
)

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
			_, ok = a.Password(from, name, pw)
		} else {
			_, _, ok = a.Login(from, name, pw)
		}
		return slept, ok
	}
}

// Failed logins from one address slow down its next attempts, doubling up
// to 5 s, whether the user is unknown or the password wrong. Other
// addresses are not slowed, and a success starts over.
func TestFailedLoginsSlowDown(t *testing.T) {
	a := New(testUsers(t))
	clock, attempt := fakeClock(a)

	const lan = "192.0.2.10"
	want := []time.Duration{0, 250 * time.Millisecond, 500 * time.Millisecond, time.Second, 2 * time.Second, 4 * time.Second, 5 * time.Second, 5 * time.Second}
	for i, w := range want {
		// Unknown users and wrong passwords alternate, over the web and SSH.
		name := "nobody"
		if i%2 == 1 {
			name = "alice"
		}
		if d, ok := attempt(lan, name, "wrong-password", i%3 == 0); ok || d != w {
			t.Fatalf("attempt %d (%s): waited %v, ok %v; want %v", i+1, name, d, ok, w)
		}
	}
	if d, ok := attempt("192.0.2.11", "bob", "wrong-password", false); ok || d != 0 {
		t.Fatalf("another address and name waited %v", d)
	}
	// The right password still waits its turn, then starts over.
	if d, ok := attempt(lan, "alice", "alice-password", false); !ok || d != 5*time.Second {
		t.Fatalf("right password: waited %v, ok %v", d, ok)
	}
	if d, ok := attempt(lan, "alice", "wrong-password", true); ok || d != 0 {
		t.Fatalf("first failure after a success waited %v", d)
	}
	// Time that has passed counts toward the delay, and old failures are
	// forgotten.
	*clock = clock.Add(100 * time.Millisecond)
	if d, _ := attempt(lan, "alice", "wrong-password", false); d != 150*time.Millisecond {
		t.Fatalf("after 100 ms: waited %v, want 150ms", d)
	}
	*clock = clock.Add(forgetAfter + time.Second)
	if d, _ := attempt(lan, "alice", "wrong-password", false); d != 0 {
		t.Fatalf("after %v: waited %v", forgetAfter, d)
	}
}

// Failures also slow down the next attempts for the same user name, from
// any address, whether the user exists or not. Signing in to one's own
// account resets one's address but not the other account's delay.
func TestFailedLoginsSlowDownPerName(t *testing.T) {
	a := New(testUsers(t))
	_, attempt := fakeClock(a)
	guesses := func(name, net string) {
		t.Helper()
		want := []time.Duration{0, 250 * time.Millisecond, 500 * time.Millisecond, time.Second}
		for i, w := range want {
			if d, ok := attempt(fmt.Sprintf("%s.%d", net, i), name, "wrong-password", i%2 == 0); ok || d != w {
				t.Fatalf("%s, attempt %d from a new address: waited %v, ok %v; want %v", name, i+1, d, ok, w)
			}
		}
	}
	guesses("bob", "198.51.100")

	// From one address: a guess at bob, then the guesser's own login.
	const from = "192.0.2.20"
	if d, _ := attempt(from, "bob", "wrong-password", false); d != 2*time.Second {
		t.Fatalf("fifth guess at bob waited %v, want 2s", d)
	}
	if d, ok := attempt(from, "alice", "alice-password", false); !ok || d != 250*time.Millisecond {
		t.Fatalf("own login waited %v, ok %v", d, ok)
	}
	if d, _ := attempt(from, "bob", "wrong-password", true); d != 4*time.Second-250*time.Millisecond {
		t.Fatalf("guess at bob after an own login waited %v, want bob's 4s from his last failure", d)
	}
	// bob's own right password waits for his turn too, then starts over.
	if d, ok := attempt("192.0.2.21", "bob", "bob-password", false); !ok || d != 5*time.Second {
		t.Fatalf("bob's right password: waited %v, ok %v", d, ok)
	}
	if d, _ := attempt("192.0.2.22", "bob", "wrong-password", false); d != 0 {
		t.Fatalf("bob after his success waited %v", d)
	}
	// A name nobody has is counted like a user's.
	guesses("nobody", "203.0.113")
}

// Attempts from one address that arrive together take turns: each starts
// a delay after the one before, instead of all after the same delay.
func TestParallelLoginsTakeTurns(t *testing.T) {
	a := New(testUsers(t))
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
	if _, _, ok := a.Login(from, "nobody", "x"); ok {
		t.Fatal("an unknown user logged in")
	}
	var wg sync.WaitGroup
	for i := range n {
		wg.Add(1)
		go func() {
			defer wg.Done()
			a.Password(from, fmt.Sprintf("guess%d", i), "wrong-password")
		}()
	}
	wg.Wait()
	slices.Sort(waits)
	if len(waits) != n {
		t.Fatalf("waits %v, want %d", waits, n)
	}
	for i, d := range waits {
		if want := time.Duration(i+1) * firstDelay; d != want {
			t.Fatalf("parallel attempts waited %v, want 250ms, 500ms, 750ms and 1s", waits)
		}
	}
}

// An attempt whose turn is more than maxWait away is refused at once,
// without a comparison: attempts sent together cannot queue up without
// end.
func TestLoginTurnsDoNotQueueWithoutEnd(t *testing.T) {
	a := New(testUsers(t))
	clock := time.Date(2026, 12, 4, 12, 0, 0, 0, time.UTC)
	a.throttle.now = func() time.Time { return clock }
	var slept time.Duration
	a.throttle.sleep = func(d time.Duration) { slept = max(slept, d) }
	compare := compareHash
	t.Cleanup(func() { compareHash = compare })
	compared := 0
	compareHash = func(hash, pw []byte) error { compared++; return compare(hash, pw) }
	for range 20 {
		a.Password("192.0.2.40", "bob", "wrong-password")
	}
	if slept > maxWait {
		t.Fatalf("an attempt waited %v, more than %v", slept, maxWait)
	}
	// The clock does not move, so the turns run out after a few attempts.
	if compared == 0 || compared >= 20 {
		t.Fatalf("%d of 20 attempts compared a password", compared)
	}
	before := compared
	if _, ok := a.Password("192.0.2.41", "bob", "bob-password"); ok || compared != before {
		t.Fatalf("an attempt past maxWait: ok %v, compared %d", ok, compared-before)
	}
}

// A flood of failures from many addresses does not grow memory without
// end.
func TestFailedLoginsMemoryIsBounded(t *testing.T) {
	a := quick(New(nil))
	compare := compareHash
	t.Cleanup(func() { compareHash = compare })
	compareHash = func([]byte, []byte) error { return errors.New("mismatch") }
	// The delay is off in quick; the bound must hold with it on too.
	a.SetLoginBackoff(time.Nanosecond, time.Nanosecond)
	for i := range maxTracked + 100 {
		a.Password(fmt.Sprintf("198.51.%d.%d", i/256, i%256), fmt.Sprintf("nobody%d", i), "x")
	}
	a.throttle.mu.Lock()
	addrs, names := len(a.throttle.addrs), len(a.throttle.names)
	a.throttle.mu.Unlock()
	if addrs > maxTracked || names > maxTracked {
		t.Fatalf("%d addresses and %d names remembered, at most %d each allowed", addrs, names, maxTracked)
	}
}

// At most four password comparisons run at once, however many logins
// arrive together.
func TestPasswordComparisonsAreBounded(t *testing.T) {
	a := quick(New(testUsers(t)))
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
				a.Login(from, "alice", "wrong-password")
			} else {
				a.Password(from, "nobody", "wrong-password")
			}
		}()
	}
	wg.Wait()
	if most != maxComparing {
		t.Fatalf("%d comparisons ran at once, want %d", most, maxComparing)
	}
}
