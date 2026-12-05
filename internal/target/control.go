package target

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strings"
	"sync"
	"time"
)

// Control is held per resource: each console of a board is one, and
// ResourceBoard is one more for the operations that act on the board as a
// whole (power, the probe, flashing, connecting). Holding the whole board
// means holding every resource; ResourceBoard is only ever held together
// with every console.

// ResourceBoard names the board's own operations as a resource.
const ResourceBoard = "board"

// Errors returned by control operations.
var (
	// ErrRevoked is the cancellation cause seen by an agent whose control was
	// taken back while it was waiting on the device.
	ErrRevoked = errors.New("control revoked")
	// ErrNotHolder means the caller must acquire control first. Session
	// wraps it with what to acquire.
	ErrNotHolder = errors.New("you do not hold control")
)

// HeldError reports that someone else holds a resource the caller needs.
type HeldError struct {
	// Resource is a console name, or ResourceBoard: on a board without
	// consoles, or when the caller may take every console but not the
	// board itself.
	Resource string
	Holder   Actor
	Since    time.Time
}

// Error names the resource, its holder and since when they hold it.
func (e *HeldError) Error() string {
	return fmt.Sprintf("%s is controlled by %s since %s", e.Resource, e.Holder, e.Since.Format(time.RFC3339))
}

// notHolderError is ErrNotHolder with a hint on what to acquire, worded
// for agents, who acquire control explicitly.
type notHolderError struct{ msg string }

func (e *notHolderError) Error() string { return e.msg }
func (e *notHolderError) Unwrap() error { return ErrNotHolder }

// notHolder says what an operation on console, or on the whole board when
// console is empty, needs the caller to acquire.
func notHolder(console string) error {
	if console == "" {
		return &notHolderError{"this needs the whole board: call acquire_control without consoles"}
	}
	return &notHolderError{fmt.Sprintf("%s of console %q: call acquire_control with consoles [%q] (or for the whole board)", ErrNotHolder, console, console)}
}

// Control is a snapshot of who controls a target. State, Holder and Since
// summarise the board: "human" or "agent" with the holder when one actor
// holds the whole board, "partial" when anything else is held, "free"
// when nothing is. Consoles says who holds each console.
type Control struct {
	State    string           `json:"state"` // free, human, agent, partial
	Holder   *Actor           `json:"holder,omitempty"`
	Since    time.Time        `json:"since,omitzero"`
	Consoles []ConsoleControl `json:"consoles,omitempty"`
}

// ConsoleControl is who controls one console.
type ConsoleControl struct {
	Name   string    `json:"name"`
	State  string    `json:"state"` // free, human, agent
	Holder *Actor    `json:"holder,omitempty"`
	Since  time.Time `json:"since,omitzero"`
}

// holder is who holds one resource.
type holder struct {
	// actor is who holds the resource. It never changes, so it may be read
	// without the target's mutex.
	actor Actor
	// admin is the holder's administrator flag as it is now: it starts as
	// actor.Admin and RefreshHolder keeps it up to date. Guarded by the
	// target's mutex.
	admin      bool
	since      time.Time
	lastActive time.Time
	// sessions counts the holder's operations in flight on this resource
	// (Session); the holder is not idle while one runs. Guarded by the
	// target's mutex.
	sessions int
	ctx      context.Context
	cancel   context.CancelCauseFunc
}

// now is the holder's actor with the current administrator flag.
func (h *holder) now() Actor {
	a := h.actor
	a.Admin = h.admin
	return a
}

// resources returns every resource of the board in board order: the
// consoles, then ResourceBoard.
func (t *Target) resources() []string {
	return append(slices.Clone(t.order), ResourceBoard)
}

// levelOf is a's level on a resource.
func (t *Target) levelOf(a Actor, resource string) Level {
	if resource == ResourceBoard {
		return t.Level(a, "")
	}
	return t.Level(a, resource)
}

// describe names a set of resources in board order for the timeline.
func (t *Target) describe(names []string) string {
	var consoles []string
	for _, n := range t.order {
		if slices.Contains(names, n) {
			consoles = append(consoles, n)
		}
	}
	if slices.Contains(names, ResourceBoard) && len(consoles) == len(t.order) {
		return "the whole board"
	}
	return strings.Join(consoles, ", ")
}

// Control returns who currently controls the target, unfiltered.
func (t *Target) Control() Control {
	t.mu.Lock()
	defer t.mu.Unlock()
	return t.controlLocked()
}

func (t *Target) controlLocked() Control {
	c := Control{State: "free"}
	for _, n := range t.order {
		cc := ConsoleControl{Name: n, State: "free"}
		if h := t.holders[n]; h != nil {
			a := h.now()
			cc.State, cc.Holder, cc.Since = string(a.Kind), &a, h.since
		}
		c.Consoles = append(c.Consoles, cc)
	}
	if len(t.holders) == 0 {
		return c
	}
	if b := t.holders[ResourceBoard]; b != nil && t.holdsLocked(b.actor, t.resources()) {
		a := b.now()
		c.State, c.Holder, c.Since = string(a.Kind), &a, b.since
		return c
	}
	c.State = "partial"
	return c
}

// ControlFor is Control as a may see it: the holder of a console a may
// not watch is left out, and so is the summary's holder then, since it
// holds that console too. The states stay.
func (t *Target) ControlFor(a Actor) Control {
	c := t.Control()
	for i, cc := range c.Consoles {
		if cc.Holder != nil && t.Level(a, cc.Name) < LevelView {
			c.Consoles[i].Holder = nil
			c.Holder = nil
		}
	}
	return c
}

// Holds reports whether a holds console, or the whole board when console
// is empty.
func (t *Target) Holds(a Actor, console string) bool {
	t.mu.Lock()
	defer t.mu.Unlock()
	if console == "" {
		return t.holdsLocked(a, t.resources())
	}
	return t.holdsLocked(a, []string{console})
}

func (t *Target) holdsLocked(a Actor, names []string) bool {
	for _, n := range names {
		if h := t.holders[n]; h == nil || !h.actor.Same(a) {
			return false
		}
	}
	return true
}

// heldByOther returns a HeldError for the first resource, in board order,
// that someone other than a holds.
func (t *Target) heldByOther(a Actor) error {
	t.mu.Lock()
	defer t.mu.Unlock()
	for _, n := range t.resources() {
		if h := t.holders[n]; h != nil && !h.actor.Same(a) {
			return &HeldError{Resource: n, Holder: h.actor, Since: h.since}
		}
	}
	return nil
}

// wanted checks that a may acquire consoles, or the whole board when
// consoles is empty, and returns the resources that means in board
// order. Naming every console asks for the whole board, when a may
// operate the board.
func (t *Target) wanted(a Actor, consoles []string) ([]string, error) {
	if t.maxLevel(a) < LevelOperate {
		return nil, fmt.Errorf("%w: you may only watch this device", ErrForbidden)
	}
	if len(consoles) == 0 {
		if err := t.mayOperateAll(a); err != nil {
			return nil, err
		}
		return t.resources(), nil
	}
	for _, n := range consoles {
		if _, ok := t.consoles[n]; !ok {
			return nil, fmt.Errorf("%w: target %q has no console %q (have %v)", ErrUnknown, t.Name, n, t.order)
		}
		if err := t.mayOperate(a, n); err != nil {
			return nil, err
		}
	}
	var names []string
	for _, n := range t.order {
		if slices.Contains(consoles, n) {
			names = append(names, n)
		}
	}
	if len(names) == len(t.order) && t.Level(a, "") >= LevelOperate {
		names = append(names, ResourceBoard)
	}
	return names, nil
}

// Acquire gives a control of consoles, or of the whole board when consoles
// is empty: every console plus ResourceBoard. a needs operate access to
// each console asked for, and for the whole board to the board and every
// console. It is atomic: a gets everything asked for or nothing changes.
// Free resources go to anyone allowed. A resource someone else holds is
// taken only by someone who manages that resource, and the holder's
// pending calls on it fail with ErrRevoked; whoever loses a console of a
// whole-board hold loses ResourceBoard with it and keeps the other
// consoles. Otherwise a HeldError names the first resource refused.
func (t *Target) Acquire(a Actor, consoles []string) (Control, error) {
	return t.acquire(a, consoles, true)
}

// acquire is Acquire; without takeover it never takes anything from
// anyone, as on-the-fly acquires do.
func (t *Target) acquire(a Actor, consoles []string, takeover bool) (Control, error) {
	names, err := t.wanted(a, consoles)
	if err != nil {
		return t.Control(), err
	}
	manage := map[string]bool{}
	if takeover {
		for _, n := range names {
			manage[n] = t.levelOf(a, n) == LevelManage
		}
	}
	t.mu.Lock()
	if t.closed {
		t.mu.Unlock()
		return Control{State: "free"}, ErrRemoved
	}
	for _, n := range names {
		if h := t.holders[n]; h != nil && !h.actor.Same(a) && !manage[n] {
			err := &HeldError{Resource: n, Holder: h.actor, Since: h.since}
			c := t.controlLocked()
			t.mu.Unlock()
			return c, err
		}
	}
	now := time.Now()
	var revoked []*holder
	var from []string
	added := false
	for _, n := range names {
		h := t.holders[n]
		if h != nil && h.actor.Same(a) {
			h.lastActive = now
			continue
		}
		if h != nil {
			revoked = append(revoked, h)
			if !slices.Contains(from, h.actor.String()) {
				from = append(from, h.actor.String())
			}
			// ResourceBoard goes with any console of a whole-board hold.
			if b := t.holders[ResourceBoard]; n != ResourceBoard && b != nil && b.actor.Same(h.actor) && !slices.Contains(names, ResourceBoard) {
				revoked = append(revoked, b)
				delete(t.holders, ResourceBoard)
			}
		}
		ctx, cancel := context.WithCancelCause(context.Background())
		t.holders[n] = &holder{actor: a, admin: a.Admin, since: now, lastActive: now, ctx: ctx, cancel: cancel}
		added = true
	}
	c := t.controlLocked()
	t.mu.Unlock()

	for _, h := range revoked {
		h.cancel(ErrRevoked)
	}
	switch {
	case len(from) > 0:
		t.events.Add(Event{Kind: "control", Actor: &a, Resources: names,
			Detail: fmt.Sprintf("took control of %s from %s", t.describe(names), strings.Join(from, ", "))})
	case added:
		t.events.Add(Event{Kind: "control", Actor: &a, Resources: names, Detail: "acquired control of " + t.describe(names)})
	}
	return c, nil
}

// CheckConsoles fails with ErrUnknown unless every name is one of the
// board's consoles. Release ignores what it does not know, which would
// hide a typo, so transports check what a caller names first.
func (t *Target) CheckConsoles(names []string) error {
	for _, n := range names {
		if _, ok := t.consoles[n]; !ok {
			return fmt.Errorf("%w: device %q has no console %q", ErrUnknown, t.Name, n)
		}
	}
	return nil
}

// Release gives up control of consoles, or of everything a holds on the
// board when consoles is empty. Releasing a console of a whole-board hold
// gives up ResourceBoard too. Releasing what one does not hold is a no-op.
func (t *Target) Release(a Actor, consoles []string) Control {
	names := t.resources()
	if len(consoles) > 0 {
		// ResourceBoard is not named: it goes with any console.
		names = slices.DeleteFunc(slices.Clone(consoles), func(n string) bool { return t.consoles[n] == nil })
	}
	t.mu.Lock()
	hs := map[string]*holder{}
	for _, n := range names {
		if h := t.holders[n]; h != nil && h.actor.Same(a) {
			hs[n] = h
		}
	}
	gone := t.dropLocked(a, hs)
	c := t.controlLocked()
	t.mu.Unlock()
	for _, h := range gone {
		h.cancel(errors.New("control released"))
	}
	if len(gone) > 0 {
		names := resourcesOf(gone)
		t.events.Add(Event{Kind: "control", Actor: &a, Resources: names, Detail: "released control of " + t.describe(names)})
	}
	return c
}

// dropLocked removes the holders in hs, which belong to a, where they
// still hold their resource, and ResourceBoard of a whole-board hold that
// loses a console. It returns what it removed, by resource.
func (t *Target) dropLocked(a Actor, hs map[string]*holder) map[string]*holder {
	gone := map[string]*holder{}
	console := false
	for n, h := range hs {
		if t.holders[n] == h {
			delete(t.holders, n)
			gone[n] = h
			console = console || n != ResourceBoard
		}
	}
	if b := t.holders[ResourceBoard]; console && b != nil && b.actor.Same(a) {
		delete(t.holders, ResourceBoard)
		gone[ResourceBoard] = b
	}
	return gone
}

// drop removes the holders in hs, which belong to a, as dropLocked does,
// cancels their calls with why and records it.
func (t *Target) drop(a Actor, hs map[string]*holder, why string) {
	if len(hs) == 0 {
		return
	}
	t.mu.Lock()
	gone := t.dropLocked(a, hs)
	t.mu.Unlock()
	for _, h := range gone {
		h.cancel(errors.New(why))
	}
	if len(gone) > 0 {
		t.events.Add(Event{Kind: "control", Actor: &a, Resources: resourcesOf(gone), Detail: why})
	}
}

// resourcesOf names the resources of hs, sorted so events are stable.
func resourcesOf(hs map[string]*holder) []string {
	return slices.Sorted(maps.Keys(hs))
}

// holding is what one actor holds on the board.
type holding struct {
	actor Actor
	// admin is the actor's administrator flag as it is now, which
	// RefreshHolder keeps the same on all of the actor's holders.
	admin bool
	hs    map[string]*holder
}

// holdings returns what each holder's own actor holds (sameHolder), in
// board order of their first resource.
func (t *Target) holdings() []holding {
	t.mu.Lock()
	defer t.mu.Unlock()
	return t.holdingsLocked(sameHolder)
}

// sameHolder reports whether two holders are of the same actor, origin
// and claimed kind included. Same calls a user of another hub and this
// hub's user of that name one caller, but what is true of one, such as
// its hub being unreachable or its access, is not true of the other:
// releasing for a reason looks at each holder's own actor.
func sameHolder(a, b Actor) bool {
	return a.Same(b) && a.Origin == b.Origin && a.Claimed == b.Claimed
}

// holdingsLocked groups the holders by actor, as same compares them.
func (t *Target) holdingsLocked(same func(a, b Actor) bool) []holding {
	var out []holding
	for _, n := range t.resources() {
		h := t.holders[n]
		if h == nil {
			continue
		}
		i := slices.IndexFunc(out, func(x holding) bool { return same(x.actor, h.actor) })
		if i < 0 {
			out = append(out, holding{actor: h.actor, admin: h.admin, hs: map[string]*holder{}})
			i = len(out) - 1
		}
		out[i].hs[n] = h
	}
	return out
}

// touch records activity by a on everything a holds, so an active holder
// is not released as idle.
func (t *Target) touch(a Actor) {
	now := time.Now()
	t.mu.Lock()
	for _, h := range t.holders {
		if h.actor.Same(a) {
			h.lastActive = now
		}
	}
	t.mu.Unlock()
}

// ReleaseIdle releases everything held by an actor who has been inactive
// past the limit for their kind, so others can work again. A limit of 0
// means never. Activity on any resource counts for all of the actor's
// resources, and an operation in flight on any of them, such as a long
// exec or a flash, is activity. It reports whether anything was released.
func (t *Target) ReleaseIdle(human, agent time.Duration) bool {
	type idle struct {
		actor Actor
		limit time.Duration
		gone  map[string]*holder
	}
	var released []idle
	t.mu.Lock()
	// Activity on any resource counts for every resource of the caller.
	for _, hd := range t.holdingsLocked(Actor.Same) {
		limit := human
		if hd.actor.Kind == KindAgent {
			limit = agent
		}
		if limit <= 0 {
			continue
		}
		var last time.Time
		sessions := 0
		for _, h := range hd.hs {
			sessions += h.sessions
			if h.lastActive.After(last) {
				last = h.lastActive
			}
		}
		if sessions > 0 || time.Since(last) < limit {
			continue
		}
		released = append(released, idle{actor: hd.actor, limit: limit, gone: t.dropLocked(hd.actor, hd.hs)})
	}
	t.mu.Unlock()
	for _, r := range released {
		for _, h := range r.gone {
			h.cancel(errors.New("control released after inactivity"))
		}
		t.events.Add(Event{Kind: "control", Actor: &r.actor, Resources: resourcesOf(r.gone),
			Detail: fmt.Sprintf("released control after %s without activity", r.limit.Round(time.Second))})
	}
	return len(released) > 0
}

// ReleaseWhere releases everything held by each actor match accepts,
// cancels their calls with why and records why as one event per actor.
// match is asked about each holder's own actor: a user of another hub
// and this hub's user of the same name are matched apart.
// The mesh uses it to free what users of a hub it can no longer reach
// hold; target knows nothing about hubs. It reports whether anything was
// released.
func (t *Target) ReleaseWhere(match func(Actor) bool, why string) bool {
	type matched struct {
		actor Actor
		gone  map[string]*holder
	}
	var released []matched
	t.mu.Lock()
	for _, hd := range t.holdingsLocked(sameHolder) {
		if !match(hd.actor) {
			continue
		}
		released = append(released, matched{actor: hd.actor, gone: t.dropLocked(hd.actor, hd.hs)})
	}
	t.mu.Unlock()
	for _, r := range released {
		for _, h := range r.gone {
			h.cancel(errors.New(why))
		}
		t.events.Add(Event{Kind: "control", Actor: &r.actor, Resources: resourcesOf(r.gone), Detail: why})
	}
	return len(released) > 0
}

// sessionHolders returns the holders of names and counts a session on
// each, when a holds them all. Otherwise it returns a HeldError for the
// first one someone else holds, or nothing when some are free.
func (t *Target) sessionHolders(a Actor, names []string) ([]*holder, error) {
	t.mu.Lock()
	defer t.mu.Unlock()
	hs := make([]*holder, 0, len(names))
	free := false
	for _, n := range names {
		h := t.holders[n]
		switch {
		case h == nil:
			free = true
		case !h.actor.Same(a):
			return nil, &HeldError{Resource: n, Holder: h.actor, Since: h.since}
		default:
			hs = append(hs, h)
		}
	}
	if free {
		return nil, nil
	}
	for _, h := range hs {
		h.sessions++
	}
	return hs, nil
}

// Session returns a context that lives while a holds console, or the
// whole board when console is empty, merged with parent. Device
// operations that write run under this context, so someone taking any
// resource they need cancels them at once. a needs operate access to
// console, or to the board and every console when console is empty.
//
// If autoAcquire is set and what the operation needs is free or a's own,
// it is acquired on the fly; browsers use this so a human can just start
// typing. It never takes anything from someone else: that always needs
// an explicit Acquire.
func (t *Target) Session(parent context.Context, a Actor, console string, autoAcquire bool) (context.Context, context.CancelFunc, error) {
	names := []string{console}
	var ask []string
	if console == "" {
		if err := t.mayOperateAll(a); err != nil {
			return nil, nil, err
		}
		names = t.resources()
	} else {
		if err := t.mayOperate(a, console); err != nil {
			return nil, nil, err
		}
		ask = []string{console}
	}
	hs, err := t.sessionHolders(a, names)
	if err != nil {
		return nil, nil, err
	}
	if hs == nil {
		if !autoAcquire {
			return nil, nil, notHolder(console)
		}
		if _, err := t.acquire(a, ask, false); err != nil {
			return nil, nil, err
		}
		if hs, err = t.sessionHolders(a, names); err != nil {
			return nil, nil, err
		}
		if hs == nil {
			return nil, nil, notHolder(console)
		}
	}
	ctx, cancel := context.WithCancelCause(parent)
	stops := make([]func() bool, 0, len(hs))
	for _, h := range hs {
		stops = append(stops, context.AfterFunc(h.ctx, func() { cancel(context.Cause(h.ctx)) }))
	}
	var once sync.Once
	return ctx, func() {
		once.Do(func() {
			for _, stop := range stops {
				stop()
			}
			cancel(context.Canceled)
			// The idle time counts from the end of the operation.
			now := time.Now()
			t.mu.Lock()
			for _, h := range hs {
				h.sessions--
				h.lastActive = now
			}
			t.mu.Unlock()
		})
	}, nil
}
