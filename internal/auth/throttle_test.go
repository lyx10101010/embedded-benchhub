package auth

import (
	"errors"
	"fmt"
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

// Failed logins from one address slow down its next attempts, doubling up
// to 5 s, whether the user is unknown or the password wrong. Other
// addresses are not slowed, and a success starts over.
func TestFailedLoginsSlowDown(t *testing.T) {
	a := New(testUsers(t))
	clock := time.Date(2026, 12, 4, 12, 0, 0, 0, time.UTC)
	var slept []time.Duration
	a.throttle.now = func() time.Time { return clock }
	a.throttle.sleep = func(d time.Duration) { slept = append(slept, d) }
	attempt := func(from, name, pw string, viaSSH bool) (time.Duration, bool) {
		slept = nil
		var ok bool
		if viaSSH {
			_, ok = a.Password(from, name, pw)
		} else {
			_, _, ok = a.Login(from, name, pw)
		}
		var total time.Duration
		for _, d := range slept {
			total += d
		}
		return total, ok
	}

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
	if d, ok := attempt("192.0.2.11", "alice", "wrong-password", false); ok || d != 0 {
		t.Fatalf("another address waited %v", d)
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
	clock = clock.Add(100 * time.Millisecond)
	if d, _ := attempt(lan, "alice", "wrong-password", false); d != 150*time.Millisecond {
		t.Fatalf("after 100 ms: waited %v, want 150ms", d)
	}
	clock = clock.Add(forgetAfter + time.Second)
	if d, _ := attempt(lan, "alice", "wrong-password", false); d != 0 {
		t.Fatalf("after %v: waited %v", forgetAfter, d)
	}
}

// A flood of failures from many addresses does not grow memory without
// end.
func TestFailedLoginsMemoryIsBounded(t *testing.T) {
	a := quick(New(nil))
	compare := compareHash
	t.Cleanup(func() { compareHash = compare })
	compareHash = func([]byte, []byte) error { return errors.New("mismatch") }
	for i := range maxTracked + 100 {
		a.Password(fmt.Sprintf("198.51.%d.%d", i/256, i%256), "nobody", "x")
	}
	a.throttle.mu.Lock()
	n := len(a.throttle.failed)
	a.throttle.mu.Unlock()
	if n > maxTracked {
		t.Fatalf("%d addresses remembered, at most %d allowed", n, maxTracked)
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
