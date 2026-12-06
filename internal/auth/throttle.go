package auth

import (
	"net/netip"
	"sync"
	"time"
)

// Limits on password logins, which an attacker on the LAN may try by the
// thousand. Each attempt costs a bcrypt comparison, so they are also
// what keeps a flood of logins from taking every CPU.
const (
	// maxComparing is how many password comparisons run at once.
	maxComparing = 4
	// firstDelay is how long the next attempt from an address waits
	// after one failure; it doubles with each further failure up to
	// maxDelay.
	firstDelay = 250 * time.Millisecond
	maxDelay   = 5 * time.Second
	// hubEvery and hubBurst are the hub-wide limit on owner's password
	// attempts, which only a guesser using many addresses reaches: the
	// attempts that failed or are in progress, from all addresses
	// together, drain at one per hubEvery, and up to hubBurst of them may
	// be outstanding before an attempt from anywhere waits for its turn.
	//
	// An address is an IPv4 address or an IPv6 /64 (addrKey). One
	// address alone never reaches the limit: its own backoff (above) lets
	// it fail at most 7 times in its first 13 s (at 0, 0.25, 0.75, 1.75,
	// 3.75, 7.75 and 12.75 s) and then once per 5 s, less than half the
	// drain of one per 2 s. Attempts it sends together take its turns one
	// after another and are refused past maxWait, so at most 10 of its
	// attempts are ever outstanding, a third of the 30. Three addresses
	// at full speed (0.6 attempts a second) outrun the drain, and a burst
	// from 5 fresh ones fills it. While it is reached, the hub as a whole
	// gets one guess per 2 s, and that includes the owner: an owner's
	// attempt from any address waits for its turn too, up to maxWait,
	// and is refused when it is further away.
	hubEvery = 2 * time.Second
	hubBurst = 30
	// maxTracked bounds the addresses remembered, so a flood from many
	// addresses cannot grow memory without end.
	maxTracked = 4096
	// maxWait is the longest an attempt waits for its turn. Attempts that
	// arrive together queue up, and an attacker sending many at once
	// would otherwise hold connections, and its turns, for as long as
	// they like; an attempt whose turn is further away is refused at
	// once, without a comparison and without taking a turn.
	maxWait = 30 * time.Second
	// forgetAfter is how long an address is remembered after it was last
	// tried.
	forgetAfter = 15 * time.Minute
)

// throttle bounds concurrent password comparisons and slows down
// guessing. Failures are counted per address, which slows down one
// guesser without slowing anyone else, and, for the owner's password,
// hub-wide with a limit only a guesser using many addresses reaches
// (hubEvery, hubBurst).
type throttle struct {
	slots chan struct{}

	mu    sync.Mutex
	first time.Duration
	max   time.Duration
	addrs backoff
	// hubEvery and hubBurst are the hub-wide limit; hubEvery 0 turns it
	// off. hubNext is when the attempts counted against it will have
	// drained (a generic cell rate algorithm): each one moves it hubEvery
	// later, and an attempt may start once it is at most
	// hubBurst-1 drains away.
	hubEvery time.Duration
	hubBurst int
	hubNext  time.Time
	// now and sleep are the clock; tests replace them.
	now   func() time.Time
	sleep func(time.Duration)
}

// backoff is the failed logins of each address since its last success.
type backoff map[string]failures

// failures is the failed logins of one address.
type failures struct {
	n int
	// pending is the attempts that have taken a turn and not finished. A
	// turn counts them as failures, which they may well be: attempts sent
	// together are spaced as if each failed, not all by the same delay.
	pending int
	// next is when the next attempt may start. Each attempt takes its
	// turn from it before it starts, so attempts that arrive together
	// run one after another instead of all at once.
	next time.Time
	// last is when the address was last tried, to forget it.
	last time.Time
}

func newThrottle() *throttle {
	return &throttle{
		slots: make(chan struct{}, maxComparing),
		first: firstDelay,
		max:   maxDelay,
		addrs: make(backoff),
		now:   time.Now,
		sleep: time.Sleep,

		hubEvery: hubEvery,
		hubBurst: hubBurst,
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
// An entry with nothing to remember is dropped.
func (b backoff) putLocked(key string, f failures, now time.Time) {
	if f.n == 0 && f.pending == 0 && !f.next.After(now) {
		delete(b, key)
		return
	}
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

// wait holds a password attempt from the address from until its turn,
// counted by the address and against the hub-wide limit. The turn is
// taken under the lock and the wait happens outside it: the next attempt
// from the same address comes a delay later, however many arrive
// together. When the turn is more than maxWait away it returns at once
// with ok false and how long until an attempt would have a turn again;
// the attempt then fails without taking one.
func (th *throttle) wait(from string) (retry time.Duration, ok bool) {
	return th.turn(from, true)
}

// waitAddr is wait for an attempt counted by its address only.
func (th *throttle) waitAddr(from string) (retry time.Duration, ok bool) {
	return th.turn(from, false)
}

// addrKey is what failures are counted by for the address from: an IPv4
// address, also one written as IPv4-mapped IPv6, as itself; an IPv6
// address by its /64, the block one host or one LAN usually has, so
// that a host cannot count as countless addresses. Anything else, such
// as a port of a pipe, is taken as it is.
func addrKey(from string) string {
	a, err := netip.ParseAddr(from)
	if err != nil {
		ap, err2 := netip.ParseAddrPort(from)
		if err2 != nil {
			return from
		}
		a = ap.Addr()
	}
	a = a.Unmap().WithZone("")
	if a.Is4() {
		return a.String()
	}
	return netip.PrefixFrom(a, 64).Masked().String()
}

// turn is wait, by the address and, with hub, against the hub-wide limit.
func (th *throttle) turn(from string, hub bool) (retry time.Duration, ok bool) {
	from = addrKey(from)
	th.mu.Lock()
	if th.first <= 0 {
		th.mu.Unlock()
		return 0, true
	}
	hub = hub && th.hubEvery > 0
	now := th.now()
	fa := th.addrs.currentLocked(from, now)
	slot := now
	if fa.next.After(slot) {
		slot = fa.next
	}
	if hub {
		if h := th.hubNext.Add(-time.Duration(th.hubBurst-1) * th.hubEvery); h.After(slot) {
			slot = h
		}
	}
	if d := slot.Sub(now); d > maxWait {
		th.mu.Unlock()
		return d - maxWait, false
	}
	// The attempts in flight, and this one, may fail: the next turn is as
	// far away as if they had.
	fa.next = slot.Add(th.delayLocked(fa.n + fa.pending + 1))
	fa.pending++
	fa.last = now
	th.addrs.putLocked(from, fa, now)
	if hub {
		th.hubNext = later(th.hubNext, slot).Add(th.hubEvery)
	}
	th.mu.Unlock()
	if d := slot.Sub(now); d > 0 {
		th.sleep(d)
	}
	return 0, true
}

// later is the later of a and b.
func later(a, b time.Time) time.Time {
	if a.After(b) {
		return a
	}
	return b
}

// record notes the outcome of an attempt from the address from, which
// took a turn with wait. A success forgets the failures of that address
// only, and gives back its share of the hub-wide limit; a failure keeps
// it. Turns other attempts in flight took stay as they are.
func (th *throttle) record(from string, ok bool) {
	th.recordAddr(from, ok)
	if !ok {
		return
	}
	th.mu.Lock()
	defer th.mu.Unlock()
	if th.hubEvery > 0 {
		th.hubNext = th.hubNext.Add(-th.hubEvery)
	}
}

// skipAddr ends an attempt that took its turn with waitAddr without
// counting it: its address's failures stay as they were, and the next
// turn is no further away than they make it.
func (th *throttle) skipAddr(from string) {
	from = addrKey(from)
	th.mu.Lock()
	defer th.mu.Unlock()
	now := th.now()
	f := th.addrs.currentLocked(from, now)
	f.pending = max(0, f.pending-1)
	// The turn counted this attempt as a failure in advance; take that
	// back, but never move the next turn later.
	if next := now.Add(th.delayLocked(f.n + f.pending)); next.Before(f.next) {
		f.next = next
	}
	th.addrs.putLocked(from, f, now)
}

// recordAddr notes the outcome of an attempt from the address from, which
// took its turn with waitAddr: a success forgets that address's failures.
func (th *throttle) recordAddr(from string, ok bool) {
	from = addrKey(from)
	th.mu.Lock()
	defer th.mu.Unlock()
	now := th.now()
	f := th.addrs.currentLocked(from, now)
	f.pending = max(0, f.pending-1)
	if ok {
		f.n = 0
		f.next = time.Time{}
		if f.pending > 0 {
			// The next turn still comes after the attempts in flight.
			f.next = now.Add(th.delayLocked(f.pending))
		}
	} else {
		f.n++
		f.last = now
		if next := now.Add(th.delayLocked(f.n)); next.After(f.next) {
			f.next = next
		}
	}
	th.addrs.putLocked(from, f, now)
}

// compare runs one password comparison when a slot is free.
func (th *throttle) compare(hash, password []byte) error {
	th.slots <- struct{}{}
	defer func() { <-th.slots }()
	return compareHash(hash, password)
}

// SetLoginBackoff changes the delay after failed password logins: first
// after one failure, doubling with each further one up to max. 0 turns
// the delay, and the hub-wide limit, off. The defaults are 250 ms and
// 5 s; tests that fail many logins on purpose use shorter ones.
func (a *Auth) SetLoginBackoff(first, max time.Duration) {
	a.throttle.mu.Lock()
	defer a.throttle.mu.Unlock()
	a.throttle.first, a.throttle.max = first, max
}
