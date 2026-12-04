package auth

import (
	"sync"
	"time"
)

// Limits on password logins, which an attacker on the LAN may try by the
// thousand. Each attempt costs a bcrypt comparison, so they are also
// what keeps a flood of logins from taking every CPU.
const (
	// maxComparing is how many password comparisons run at once.
	maxComparing = 4
	// firstDelay is how long the next attempt from an address, or for a
	// user name, waits after one failure; it doubles with each further
	// failure up to maxDelay.
	firstDelay = 250 * time.Millisecond
	maxDelay   = 5 * time.Second
	// maxTracked bounds the addresses, and separately the user names,
	// remembered, so a flood from many addresses or with many names
	// cannot grow memory without end.
	maxTracked = 4096
	// maxWait is the longest an attempt waits for its turn. Attempts that
	// arrive together queue up, and an attacker sending many at once for
	// one name would otherwise hold connections, and that name's turns,
	// for as long as they like; an attempt whose turn is further away is
	// refused at once, without a comparison and without taking a turn.
	maxWait = 30 * time.Second
	// forgetAfter is how long an address or name is remembered after it
	// was last tried.
	forgetAfter = 15 * time.Minute
)

// throttle bounds concurrent password comparisons and slows down
// guessing. Failures are counted per address and per user name: the
// address slows down one guesser, and the name slows down guessing one
// account from many addresses. An unknown name gets a counter like a
// known one, so the delays do not tell them apart.
type throttle struct {
	slots chan struct{}

	mu    sync.Mutex
	first time.Duration
	max   time.Duration
	addrs backoff
	names backoff
	// now and sleep are the clock; tests replace them.
	now   func() time.Time
	sleep func(time.Duration)
}

// backoff is the failed logins of each address, or each user name, since
// its last success.
type backoff map[string]failures

// failures is the failed logins of one address or name.
type failures struct {
	n int
	// next is when the next attempt may start. Each attempt takes its
	// turn from it before it starts, so attempts that arrive together
	// run one after another instead of all at once.
	next time.Time
	// last is when the address or name was last tried, to forget it.
	last time.Time
}

func newThrottle() *throttle {
	return &throttle{
		slots: make(chan struct{}, maxComparing),
		first: firstDelay,
		max:   maxDelay,
		addrs: make(backoff),
		names: make(backoff),
		now:   time.Now,
		sleep: time.Sleep,
	}
}

// delayLocked is the delay that n failures earn.
func (th *throttle) delayLocked(n int) time.Duration {
	if n == 0 || th.first <= 0 {
		return 0
	}
	d := th.first
	for i := 1; i < n && d < th.max; i++ {
		d *= 2
	}
	return min(d, th.max)
}

// currentLocked is the failures of key, or none when they are old.
func (b backoff) currentLocked(key string, now time.Time) failures {
	f := b[key]
	if now.Sub(f.last) > forgetAfter {
		delete(b, key)
		return failures{}
	}
	return f
}

// putLocked stores the failures of key, making room first if key is new.
func (b backoff) putLocked(key string, f failures, now time.Time) {
	if _, known := b[key]; !known && len(b) >= maxTracked {
		b.makeRoomLocked(now)
	}
	b[key] = f
}

// makeRoomLocked forgets entries that are old, or else the one tried
// longest ago.
func (b backoff) makeRoomLocked(now time.Time) {
	var oldest string
	var at time.Time
	for k, f := range b {
		if now.Sub(f.last) > forgetAfter {
			delete(b, k)
			continue
		}
		if oldest == "" || f.last.Before(at) {
			oldest, at = k, f.last
		}
	}
	if len(b) >= maxTracked {
		delete(b, oldest)
	}
}

// wait holds an attempt for name from the address from until its turn.
// The turn is taken under the lock and the wait happens outside it: the
// next attempt from the same address, or for the same name, comes a delay
// later, however many arrive together. It returns false, at once, when
// the turn is more than maxWait away; the attempt then fails.
func (th *throttle) wait(from, name string) bool {
	th.mu.Lock()
	if th.first <= 0 {
		th.mu.Unlock()
		return true
	}
	now := th.now()
	fa := th.addrs.currentLocked(from, now)
	fn := th.names.currentLocked(name, now)
	slot := now
	if fa.next.After(slot) {
		slot = fa.next
	}
	if fn.next.After(slot) {
		slot = fn.next
	}
	if slot.Sub(now) > maxWait {
		th.mu.Unlock()
		return false
	}
	// An attempt in flight may fail; the next one keeps at least the
	// first delay from it.
	fa.next = slot.Add(th.delayLocked(max(fa.n, 1)))
	fn.next = slot.Add(th.delayLocked(max(fn.n, 1)))
	fa.last, fn.last = now, now
	th.addrs.putLocked(from, fa, now)
	th.names.putLocked(name, fn, now)
	th.mu.Unlock()
	if d := slot.Sub(now); d > 0 {
		th.sleep(d)
	}
	return true
}

// record notes the outcome of an attempt for name from the address from.
// A success forgets the failures of that address and that name only:
// signing in to one's own account does not reset another's.
func (th *throttle) record(from, name string, ok bool) {
	th.mu.Lock()
	defer th.mu.Unlock()
	if ok {
		delete(th.addrs, from)
		delete(th.names, name)
		return
	}
	now := th.now()
	for _, e := range []struct {
		b   backoff
		key string
	}{{th.addrs, from}, {th.names, name}} {
		f := e.b.currentLocked(e.key, now)
		f.n++
		f.last = now
		if next := now.Add(th.delayLocked(f.n)); next.After(f.next) {
			f.next = next
		}
		e.b.putLocked(e.key, f, now)
	}
}

// compare runs one password comparison when a slot is free.
func (th *throttle) compare(hash, password []byte) error {
	th.slots <- struct{}{}
	defer func() { <-th.slots }()
	return compareHash(hash, password)
}

// SetLoginBackoff changes the delay after failed password logins: first
// after one failure, doubling with each further one up to max. 0 turns
// the delay off. The defaults are 250 ms and 5 s; tests that fail many
// logins on purpose use shorter ones.
func (a *Auth) SetLoginBackoff(first, max time.Duration) {
	a.throttle.mu.Lock()
	defer a.throttle.mu.Unlock()
	a.throttle.first, a.throttle.max = first, max
}
