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
	Since  time.Time `json:"since,omitzero"`
}

type holder struct {
	actor      Actor
	since      time.Time
	lastActive time.Time
	ctx        context.Context
	cancel     context.CancelCauseFunc
}

// ConsoleSpec is a console plus the settings needed to drive it.
type ConsoleSpec struct {
	Console *stream.Console
	// Newline is sent after each command by Exec (default "\r").
	Newline string
	// Prompt is the default prompt pattern for Exec. It may be nil.
	Prompt *regexp.Regexp
	// Driver, Port and Baud describe the connection for status listings.
	// For SSH consoles Port is user@host:port.
	Driver string
	Port   string
	Baud   int
	// Login answers the console's login prompts, if set.
	Login *Login
	// Flasher programs the chip through this console's port, if set.
	Flasher Flasher

	// exec is what Exec remembers between calls (the last prompt, a command
	// that has not returned), guarded by the target's mutex.
	exec stream.ExecState
	// transfer is the file transfer that owns the console's input, if one
	// runs; guarded by the target's mutex.
	transfer *TransferStatus
}

// ConsoleInfo is a console's live status plus how it is connected.
type ConsoleInfo struct {
	stream.ConsoleStatus
	Driver string `json:"driver,omitempty"`
	Port   string `json:"port,omitempty"`
	Baud   int    `json:"baud,omitempty"`
	// Transfer is the file transfer running on the console, if any.
	Transfer *TransferStatus `json:"transfer,omitempty"`
	// Flasher names the tool that programs the chip through this
	// console's port, if one is configured.
	Flasher string `json:"flasher,omitempty"`
	// AutoLogin says benchhub answers this console's login prompts
	// itself, for example after a reboot.
	AutoLogin bool `json:"auto_login,omitempty"`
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
	done   chan struct{}
	closed bool
	probe  Probe
	// debugPort is where a person's GDB can attach; debugger names who
	// has one attached.
	debugPort int
	debugger  string
	power     Power
	// powerCycle is the off time of a power cycle.
	powerCycle time.Duration
	ble        *bleLink

	connector Connector
}

// ErrRemoved is the cancellation cause seen by calls that were waiting on a
// target when it was removed or reconfigured.
var ErrRemoved = errors.New("device was removed or reconfigured")

// Done is closed when the target is removed or replaced. Long-lived clients
// such as browser connections watch it.
func (t *Target) Done() <-chan struct{} { return t.done }

// Close ends the target: whoever holds control loses it (pending calls fail
// with ErrRemoved) and Done is closed. Consoles are stopped by their owner.
func (t *Target) Close() {
	t.mu.Lock()
	if t.closed {
		t.mu.Unlock()
		return
	}
	t.closed = true
	h := t.holder
	t.holder = nil
	t.mu.Unlock()
	if h != nil {
		h.cancel(ErrRemoved)
	}
	close(t.done)
	t.bleClose()
}

// touch records activity by a, so an active human is not released as idle.
func (t *Target) touch(a Actor) {
	t.mu.Lock()
	if t.holder != nil && t.holder.actor == a {
		t.holder.lastActive = time.Now()
	}
	t.mu.Unlock()
}

// ReleaseIdle releases control held by a human who has been inactive for at
// least idle, so agents can work again. Agents are never released. It
// reports whether control was released.
func (t *Target) ReleaseIdle(idle time.Duration) bool {
	if idle <= 0 {
		return false
	}
	t.mu.Lock()
	h := t.holder
	if h == nil || h.actor.Role != RoleHuman || time.Since(h.lastActive) < idle {
		t.mu.Unlock()
		return false
	}
	t.holder = nil
	t.mu.Unlock()
	h.cancel(errors.New("control released after inactivity"))
	t.events.Add(Event{Kind: "control", Actor: &h.actor,
		Detail: fmt.Sprintf("released control after %s without activity", idle.Round(time.Second))})
	return true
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
		t.mu.Lock()
		busy := spec.transfer != nil
		t.mu.Unlock()
		if busy {
			// Keys typed into a running transfer would corrupt it.
			return ErrTransfer
		}
		if err := spec.Console.Write(p); err != nil {
			return err
		}
		t.touch(a)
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
		done:        make(chan struct{}),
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

// liveSpec is spec for operations that need the device connected.
func (t *Target) liveSpec(name string) (*ConsoleSpec, error) {
	spec, err := t.spec(name)
	if err != nil {
		return nil, err
	}
	if err := t.live(); err != nil {
		return nil, err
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
	if t.closed {
		t.mu.Unlock()
		return Control{State: "free"}, ErrRemoved
	}
	h := t.holder
	switch {
	case h != nil && h.actor == a:
		h.lastActive = time.Now()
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
	now := time.Now()
	t.holder = &holder{actor: a, since: now, lastActive: now, ctx: ctx, cancel: cancel}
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
	Name        string `json:"name"`
	Description string `json:"description,omitempty"`
	// Connected tells whether the device's ports are open (or being
	// opened). Each console's own connected flag says whether its port is
	// actually open.
	Connected bool          `json:"connected"`
	Control   Control       `json:"control"`
	Consoles  []ConsoleInfo `json:"consoles"`
	Probe     *ProbeStatus  `json:"probe,omitempty"`
	Power     *PowerStatus  `json:"power,omitempty"`
	BLE       *BLEStatus    `json:"ble,omitempty"`
}

// Status returns a snapshot of the target.
func (t *Target) Status() Status {
	st := Status{Name: t.Name, Description: t.Description, Connected: t.Connected(), Control: t.Control(), Consoles: []ConsoleInfo{}}
	if p, err := t.Probe(); err == nil {
		ps := p.Status()
		t.mu.Lock()
		ps.GDBPort, ps.Debugger = t.debugPort, t.debugger
		t.mu.Unlock()
		st.Probe = &ps
	}
	if ps, err := t.PowerStatus(); err == nil {
		st.Power = &ps
	}
	if bs, err := t.BLEStatus(); err == nil {
		st.BLE = &bs
	}
	for _, n := range t.order {
		spec := t.consoles[n]
		t.mu.Lock()
		port := spec.Port
		var tr *TransferStatus
		if spec.transfer != nil {
			c := *spec.transfer
			tr = &c
		}
		auto := spec.Login != nil
		t.mu.Unlock()
		flasher := ""
		if spec.Flasher != nil {
			flasher = spec.Flasher.Tool()
		}
		st.Consoles = append(st.Consoles, ConsoleInfo{ConsoleStatus: spec.Console.Status(), Driver: spec.Driver, Port: port, Baud: spec.Baud, Transfer: tr, AutoLogin: auto, Flasher: flasher})
	}
	return st
}

// SetConsolePort changes the port a console's status shows: a USB adapter
// found by its serial number can turn up under another port name.
func (t *Target) SetConsolePort(console, port string) {
	if spec, ok := t.consoles[console]; ok {
		t.mu.Lock()
		spec.Port = port
		t.mu.Unlock()
	}
}

// Registry holds all targets served by one process. Targets can be added,
// replaced and removed while it is in use.
type Registry struct {
	mu      sync.RWMutex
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
	r.mu.RLock()
	defer r.mu.RUnlock()
	if name == "" {
		if len(r.order) == 1 {
			return r.targets[r.order[0]], nil
		}
		return nil, fmt.Errorf("%w: target name required; known targets: %v", ErrUnknown, r.namesLocked())
	}
	t, ok := r.targets[name]
	if !ok {
		return nil, fmt.Errorf("%w: unknown target %q; known targets: %v", ErrUnknown, name, r.namesLocked())
	}
	return t, nil
}

// All returns the targets in configuration order.
func (r *Registry) All() []*Target {
	r.mu.RLock()
	defer r.mu.RUnlock()
	out := make([]*Target, 0, len(r.order))
	for _, n := range r.order {
		out = append(out, r.targets[n])
	}
	return out
}

// Names returns the sorted target names.
func (r *Registry) Names() []string {
	r.mu.RLock()
	defer r.mu.RUnlock()
	return r.namesLocked()
}

func (r *Registry) namesLocked() []string {
	n := append([]string(nil), r.order...)
	sort.Strings(n)
	return n
}

// Add appends t. It fails if a target with the same name exists.
func (r *Registry) Add(t *Target) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	if _, ok := r.targets[t.Name]; ok {
		return fmt.Errorf("a device named %q already exists", t.Name)
	}
	r.targets[t.Name] = t
	r.order = append(r.order, t.Name)
	return nil
}

// Replace swaps the target called old for t, keeping its position, and
// returns the old one. t may have a different name.
func (r *Registry) Replace(old string, t *Target) (*Target, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	prev, ok := r.targets[old]
	if !ok {
		return nil, fmt.Errorf("%w: unknown target %q", ErrUnknown, old)
	}
	if t.Name != old {
		if _, clash := r.targets[t.Name]; clash {
			return nil, fmt.Errorf("a device named %q already exists", t.Name)
		}
	}
	delete(r.targets, old)
	r.targets[t.Name] = t
	for i, n := range r.order {
		if n == old {
			r.order[i] = t.Name
		}
	}
	return prev, nil
}

// Remove deletes the target called name and returns it.
func (r *Registry) Remove(name string) (*Target, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	t, ok := r.targets[name]
	if !ok {
		return nil, fmt.Errorf("%w: unknown target %q", ErrUnknown, name)
	}
	delete(r.targets, name)
	for i, n := range r.order {
		if n == name {
			r.order = append(r.order[:i], r.order[i+1:]...)
			break
		}
	}
	return t, nil
}
