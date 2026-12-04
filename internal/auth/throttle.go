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
	// firstDelay is how long the next attempt from an address waits after
	// one failure; it doubles with each further failure up to maxDelay.
	firstDelay = 250 * time.Millisecond
	maxDelay   = 5 * time.Second
	// maxTracked bounds the addresses remembered, so a flood from many
	// addresses cannot grow memory without end.
	maxTracked = 4096
	// forgetAfter is how long an address is remembered after its last
	// failure.
	forgetAfter = 15 * time.Minute
)

// throttle bounds concurrent password comparisons and slows down an
// address after failed logins. An unknown user and a wrong password count
// alike, so the delays do not tell them apart either.
type throttle struct {
	slots chan struct{}

	mu     sync.Mutex
	first  time.Duration
	max    time.Duration
	failed map[string]failures
	// now and sleep are the clock; tests replace them.
	now   func() time.Time
	sleep func(time.Duration)
}

// failures is the failed logins of one address since its last success.
type failures struct {
	n    int
	last time.Time
}

func newThrottle() *throttle {
	return &throttle{
		slots:  make(chan struct{}, maxComparing),
		first:  firstDelay,
		max:    maxDelay,
		failed: make(map[string]failures),
		now:    time.Now,
		sleep:  time.Sleep,
	}
}

// delayLocked is how long an attempt after f must wait from f.last.
func (th *throttle) delayLocked(f failures) time.Duration {
	if f.n == 0 || th.first <= 0 {
		return 0
	}
	d := th.first
	for i := 1; i < f.n && d < th.max; i++ {
		d *= 2
	}
	return min(d, th.max)
}

// wait holds an attempt from the address from until the delay its last
// failures earned has passed.
func (th *throttle) wait(from string) {
	th.mu.Lock()
	f := th.failed[from]
	since := th.now().Sub(f.last)
	d := th.delayLocked(f) - since
	if f.n > 0 && since > forgetAfter {
		delete(th.failed, from)
		d = 0
	}
	th.mu.Unlock()
	if d > 0 {
		th.sleep(d)
	}
}

// record notes the outcome of an attempt from the address from. A success
// forgets the address's failures.
func (th *throttle) record(from string, ok bool) {
	th.mu.Lock()
	defer th.mu.Unlock()
	if ok {
		delete(th.failed, from)
		return
	}
	now := th.now()
	f, known := th.failed[from]
	if !known && len(th.failed) >= maxTracked {
		th.makeRoomLocked(now)
	}
	th.failed[from] = failures{n: f.n + 1, last: now}
}

// makeRoomLocked forgets addresses whose failures are old, or else the
// address that failed longest ago.
func (th *throttle) makeRoomLocked(now time.Time) {
	var oldest string
	var at time.Time
	for k, f := range th.failed {
		if now.Sub(f.last) > forgetAfter {
			delete(th.failed, k)
			continue
		}
		if oldest == "" || f.last.Before(at) {
			oldest, at = k, f.last
		}
	}
	if len(th.failed) >= maxTracked {
		delete(th.failed, oldest)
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
