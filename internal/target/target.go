// Package target models a board on the bench: its resources (consoles today,
// debug probes and power switches later) and who currently controls it.
package target

import (
	"context"
	"errors"
	"fmt"
	"regexp"
	"sort"
	"sync"
	"time"

	"github.com/lyx10101010/embedded-benchhub/internal/stream"
)

// Role says how a client may act on a target.
type Role string

const (
	// RoleHuman may take control at any time, even from an agent.
	RoleHuman Role = "human"
	// RoleAgent must acquire control and loses it whenever a human takes it.
	RoleAgent Role = "agent"
	// RoleViewer can only watch.
	RoleViewer Role = "viewer"
)

// Actor identifies who is doing something.
type Actor struct {
	Role Role   `json:"role"`
	Name string `json:"name"`
}

func (a Actor) String() string { return string(a.Role) + ":" + a.Name }

// Errors returned by control operations.
var (
	// ErrRevoked is the cancellation cause seen by an agent whose control was
	// taken back while it was waiting on the device.
	ErrRevoked = errors.New("control revoked")
	// ErrNotHolder means the caller must acquire control first.
	ErrNotHolder = errors.New("you do not hold control of this target; call acquire_control first")
	// ErrReadOnly means the caller's role cannot write at all.
	ErrReadOnly = errors.New("this token is read-only")
	// ErrUnknown wraps lookups of targets or consoles that do not exist.
	ErrUnknown = errors.New("not found")
)

// HeldError reports that someone else holds control.
type HeldError struct {
	Holder Actor
	Since  time.Time
}

func (e *HeldError) Error() string {
	return fmt.Sprintf("target is controlled by %s since %s", e.Holder, e.Since.Format(time.RFC3339))
}

// Control is a snapshot of who controls a target.
type Control struct {
	State  string    `json:"state"` // "free", "human" or "agent"
	Holder *Actor    `json:"holder,omitempty"`
	Since  time.Time `json:"since,omitempty"`
}

type holder struct {
	actor  Actor
	since  time.Time
	ctx    context.Context
	cancel context.CancelCauseFunc
}

// ConsoleSpec is a console plus the settings needed to drive it.
type ConsoleSpec struct {
	Console *stream.Console
	// Newline is sent after each command by Exec (default "\r").
	Newline string
	// Prompt is the default prompt pattern for Exec. It may be nil.
	Prompt *regexp.Regexp
}

// Target is one board and its resources.
type Target struct {
	Name        string
	Description string

	consoles map[string]*ConsoleSpec
	order    []string
	events   *EventLog

	mu     sync.Mutex
	holder *holder
	txHook func(console string, a Actor, p []byte)
}

// SetTXHook registers f, which is called with every byte sequence written to
// a console and who wrote it. The audit log uses it.
func (t *Target) SetTXHook(f func(console string, a Actor, p []byte)) {
	t.mu.Lock()
	defer t.mu.Unlock()
	t.txHook = f
}

// writer returns a function that writes to spec's console on behalf of a and
// reports the bytes to the TX hook.
func (t *Target) writer(spec *ConsoleSpec, a Actor) func(p []byte) error {
	return func(p []byte) error {
		if err := spec.Console.Write(p); err != nil {
			return err
		}
		t.mu.Lock()
		hook := t.txHook
		t.mu.Unlock()
		if hook != nil {
			hook(spec.Console.Name(), a, p)
		}
		return nil
	}
}

// New creates a target with the given consoles.
func New(name, description string, consoles []ConsoleSpec, events *EventLog) *Target {
	if events == nil {
		events = NewEventLog(0)
	}
	t := &Target{
		Name:        name,
		Description: description,
		consoles:    make(map[string]*ConsoleSpec),
		events:      events,
	}
	for i := range consoles {
		spec := consoles[i]
		if spec.Newline == "" {
			spec.Newline = "\r"
		}
		t.consoles[spec.Console.Name()] = &spec
		t.order = append(t.order, spec.Console.Name())
	}
	return t
}

// Events returns the target's event log.
func (t *Target) Events() *EventLog { return t.events }

// Console returns a console by name. An empty name selects the first one.
func (t *Target) Console(name string) (*stream.Console, error) {
	spec, err := t.spec(name)
	if err != nil {
		return nil, err
	}
	return spec.Console, nil
}

func (t *Target) spec(name string) (*ConsoleSpec, error) {
	if name == "" && len(t.order) > 0 {
		name = t.order[0]
	}
	spec, ok := t.consoles[name]
	if !ok {
		return nil, fmt.Errorf("%w: target %q has no console %q (have %v)", ErrUnknown, t.Name, name, t.order)
	}
	return spec, nil
}

// Consoles returns the consoles in configuration order.
func (t *Target) Consoles() []*stream.Console {
	out := make([]*stream.Console, 0, len(t.order))
	for _, n := range t.order {
		out = append(out, t.consoles[n].Console)
	}
	return out
}

// Control returns who currently controls the target.
func (t *Target) Control() Control {
	t.mu.Lock()
	defer t.mu.Unlock()
	return t.controlLocked()
}

func (t *Target) controlLocked() Control {
	if t.holder == nil {
		return Control{State: "free"}
	}
	a := t.holder.actor
	return Control{State: string(a.Role), Holder: &a, Since: t.holder.since}
}

// Acquire gives control to a. Humans always win: a human takes control from
// an agent immediately, and the agent's pending calls fail with ErrRevoked.
// An agent only gets control when the target is free (or it already holds it).
func (t *Target) Acquire(a Actor) (Control, error) {
	if a.Role == RoleViewer {
		return t.Control(), ErrReadOnly
	}
	t.mu.Lock()
	h := t.holder
	switch {
	case h != nil && h.actor == a:
		c := t.controlLocked()
		t.mu.Unlock()
		return c, nil
	case h != nil && a.Role == RoleAgent:
		err := &HeldError{Holder: h.actor, Since: h.since}
		c := t.controlLocked()
		t.mu.Unlock()
		return c, err
	}
	var revoked *holder
	if h != nil {
		revoked = h
	}
	ctx, cancel := context.WithCancelCause(context.Background())
	t.holder = &holder{actor: a, since: time.Now(), ctx: ctx, cancel: cancel}
	c := t.controlLocked()
	t.mu.Unlock()

	if revoked != nil {
		revoked.cancel(ErrRevoked)
		t.events.Add(Event{Kind: "control", Actor: &a, Detail: "took control from " + revoked.actor.String()})
	} else {
		t.events.Add(Event{Kind: "control", Actor: &a, Detail: "acquired control"})
	}
	return c, nil
}

// Release gives up control. Releasing control one does not hold is a no-op.
func (t *Target) Release(a Actor) Control {
	t.mu.Lock()
	h := t.holder
	if h == nil || h.actor != a {
		c := t.controlLocked()
		t.mu.Unlock()
		return c
	}
	t.holder = nil
	c := t.controlLocked()
	t.mu.Unlock()
	h.cancel(errors.New("control released"))
	t.events.Add(Event{Kind: "control", Actor: &a, Detail: "released control"})
	return c
}

// Session returns a context that lives while a holds control, merged with
// parent. Device operations that write run under this context, so a human
// taking control back cancels them at once.
//
// If autoAcquire is set and the target is free, control is acquired on the
// fly; browsers use this so a human can just start typing. It never takes
// control away from someone else: that always needs an explicit Acquire.
func (t *Target) Session(parent context.Context, a Actor, autoAcquire bool) (context.Context, context.CancelFunc, error) {
	if a.Role == RoleViewer {
		return nil, nil, ErrReadOnly
	}
	t.mu.Lock()
	h := t.holder
	t.mu.Unlock()
	if h == nil || h.actor != a {
		if h != nil {
			return nil, nil, &HeldError{Holder: h.actor, Since: h.since}
		}
		if !autoAcquire {
			return nil, nil, ErrNotHolder
		}
		if _, err := t.Acquire(a); err != nil {
			return nil, nil, err
		}
		t.mu.Lock()
		h = t.holder
		t.mu.Unlock()
		if h == nil || h.actor != a {
			return nil, nil, ErrNotHolder
		}
	}
	ctx, cancel := context.WithCancelCause(parent)
	stop := context.AfterFunc(h.ctx, func() { cancel(context.Cause(h.ctx)) })
	return ctx, func() { stop(); cancel(context.Canceled) }, nil
}

// Status is a snapshot of a target for listings.
type Status struct {
	Name        string                 `json:"name"`
	Description string                 `json:"description,omitempty"`
	Control     Control                `json:"control"`
	Consoles    []stream.ConsoleStatus `json:"consoles"`
}

// Status returns a snapshot of the target.
func (t *Target) Status() Status {
	st := Status{Name: t.Name, Description: t.Description, Control: t.Control()}
	for _, c := range t.Consoles() {
		st.Consoles = append(st.Consoles, c.Status())
	}
	return st
}

// Registry holds all targets served by one process.
type Registry struct {
	targets map[string]*Target
	order   []string
}

// NewRegistry creates a registry from targets, keeping their order.
func NewRegistry(targets ...*Target) *Registry {
	r := &Registry{targets: make(map[string]*Target)}
	for _, t := range targets {
		r.targets[t.Name] = t
		r.order = append(r.order, t.Name)
	}
	return r
}

// Get returns a target by name. An empty name selects the only target when
// there is exactly one.
func (r *Registry) Get(name string) (*Target, error) {
	if name == "" {
		if len(r.order) == 1 {
			return r.targets[r.order[0]], nil
		}
		return nil, fmt.Errorf("%w: target name required; known targets: %v", ErrUnknown, r.Names())
	}
	t, ok := r.targets[name]
	if !ok {
		return nil, fmt.Errorf("%w: unknown target %q; known targets: %v", ErrUnknown, name, r.Names())
	}
	return t, nil
}

// All returns the targets in configuration order.
func (r *Registry) All() []*Target {
	out := make([]*Target, 0, len(r.order))
	for _, n := range r.order {
		out = append(out, r.targets[n])
	}
	return out
}

// Names returns the sorted target names.
func (r *Registry) Names() []string {
	n := append([]string(nil), r.order...)
	sort.Strings(n)
	return n
}
