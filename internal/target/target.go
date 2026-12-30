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

// Kind says whether an actor is a person or an AI agent.
type Kind string

const (
	// KindHuman is a person. People take free control by typing.
	KindHuman Kind = "human"
	// KindAgent is an AI agent. It must acquire control explicitly and
	// never manages a board.
	KindAgent Kind = "agent"
)

// Actor identifies who is doing something: a hub's owner (a person) or
// one of its agents, of this hub or of another one.
type Actor struct {
	Kind Kind `json:"kind"`
	// ID is an agent's ID on its hub; empty for an owner.
	ID string `json:"id,omitempty"`
	// Name is shown: the owner's or the agent's name. It may change.
	Name string `json:"name"`
	// OriginID is the ID of the hub the actor belongs to, for one who
	// arrived over the mesh; empty for this hub's own.
	OriginID string `json:"origin_id,omitempty"`
	// Origin is that hub's name, shown only.
	Origin string `json:"origin,omitempty"`
	// GoneSeq is, for an agent of another hub, the number of its hub's
	// last note that the agent was gone (removed, or given a new token)
	// when its hub sent the request; 0 for none. A later note ends what
	// the agent got here; this one or an earlier note, arriving late or
	// again, does not end what it got with its new token.
	GoneSeq int64 `json:"-"`
}

// Same reports whether a and b are the same caller: the same kind, agent
// ID and hub ID. Names are only shown, so a rename of the agent or its hub
// changes nothing, and two agents of one name on two hubs are two
// callers.
func (a Actor) Same(b Actor) bool {
	return a.Kind == b.Kind && a.ID == b.ID && a.OriginID == b.OriginID
}

// IsOwner reports whether a is this hub's owner: a person who did not
// arrive from another hub.
func (a Actor) IsOwner() bool { return a.Kind == KindHuman && a.OriginID == "" }

// String returns kind:name, as timelines and errors show the actor, with
// @origin for one of another hub.
func (a Actor) String() string {
	s := string(a.Kind) + ":" + a.Name
	switch {
	case a.Origin != "":
		s += "@" + a.Origin
	case len(a.OriginID) >= 8:
		s += "@" + a.OriginID[:8]
	}
	return s
}

// ErrUnknown wraps lookups of targets or consoles that do not exist.
var ErrUnknown = errors.New("not found")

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
	// YourLevel is the caller's level on this console; StatusFor fills
	// it in. A page opens a console the caller may watch ("view" or
	// more), not one whose stream would be refused.
	YourLevel string `json:"your_level,omitempty"`
}

// Target is one board and its resources.
type Target struct {
	Name        string
	Description string

	consoles map[string]*ConsoleSpec
	order    []string
	events   *EventLog

	mu     sync.Mutex
	access Access
	// notes is what the owner wrote about the board (SetNotes).
	notes string
	// holders says who holds each resource (control.go), by name.
	holders map[string]*holder
	txHook  func(console string, a Actor, p []byte)
	done    chan struct{}
	closed  bool
	probe   Probe
	// debugPorts is where a person's GDB can attach to each core, and
	// debuggers names who has one attached; both by core, "" being the
	// main one.
	debugPorts map[string]int
	debuggers  map[string]string
	power      Power
	// flash is the flash running on the chip, if any (flash.go).
	flash flashRun
	// closing counts the changes about to reconfigure or remove the
	// target (BeginClose), and disconnecting the disconnects and yields
	// under way: either keeps new flashes off (beginFlash).
	closing, disconnecting int
	// flashGate, when set, may refuse a new flash (SetFlashGate).
	flashGate func() error
	// lifetime ends when benchhub stops; it stops a serial flash's tool,
	// which nothing else does (SetLifetime).
	lifetime context.Context
	// powerCycle is the off time of a power cycle.
	powerCycle time.Duration

	connector Connector
}

// ErrRemoved is the cancellation cause seen by calls that were waiting on a
// target when it was removed or reconfigured.
var ErrRemoved = errors.New("device was removed or reconfigured")

// Done is closed when the target is removed or replaced. Long-lived clients
// such as browser connections watch it.
func (t *Target) Done() <-chan struct{} { return t.done }

// Close ends the target: whoever holds control of anything loses it (pending calls fail
// with ErrRemoved) and Done is closed. Consoles are stopped by their owner.
func (t *Target) Close() {
	t.mu.Lock()
	if t.closed {
		t.mu.Unlock()
		return
	}
	t.closed = true
	hs := t.holders
	t.holders = map[string]*holder{}
	t.mu.Unlock()
	for _, h := range hs {
		h.cancel(ErrRemoved)
	}
	close(t.done)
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
		access:      Access{Agents: LevelOperate},
		holders:     map[string]*holder{},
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

// Status is a snapshot of a target for listings.
type Status struct {
	Name        string `json:"name"`
	Description string `json:"description,omitempty"`
	// HasNotes tells that the board has notes from its owner
	// (Target.Notes). They are not part of the status, which pages poll
	// and agents list for every board.
	HasNotes bool `json:"has_notes,omitempty"`
	// Connected tells whether the device's ports are open (or being
	// opened). Each console's own connected flag says whether its port is
	// actually open.
	Connected bool          `json:"connected"`
	Control   Control       `json:"control"`
	Consoles  []ConsoleInfo `json:"consoles"`
	Probe     *ProbeStatus  `json:"probe,omitempty"`
	Power     *PowerStatus  `json:"power,omitempty"`
	// LastCrash is the board's latest crash since benchhub started, on a
	// console the caller may watch; StatusFor fills it in.
	LastCrash *Crash `json:"last_crash,omitempty"`
	// YourLevel is the caller's highest level on the board or one of its
	// consoles; StatusFor fills it in.
	YourLevel string `json:"your_level,omitempty"`
	// OperateBoard tells whether the caller may operate the whole board,
	// as connecting, power and flashing need; StatusFor fills it in. It is
	// always sent, so a page can tell false from a hub that predates it.
	OperateBoard bool `json:"operate_board"`
}

// StatusFor is Status as seen by a: it adds a's access level on the board
// and on each console. The probe and power switch belong to the board as
// a whole; someone who may only watch some of its consoles does not see
// them. Of a console a may not watch, only the name and state are shown,
// and its holder is left out of the control (ControlFor).
func (t *Target) StatusFor(a Actor) Status {
	st := t.Status()
	st.Control = t.ControlFor(a)
	st.YourLevel = t.maxLevel(a).String()
	st.OperateBoard = t.mayOperateAll(a) == nil
	st.LastCrash = t.events.LastCrash(func(console string) bool { return t.MayRead(a, console) == nil })
	if t.MayRead(a, "") != nil {
		st.Probe, st.Power = nil, nil
	}
	for i, c := range st.Consoles {
		l := t.Level(a, c.Name)
		if l < LevelView {
			c = ConsoleInfo{ConsoleStatus: stream.ConsoleStatus{Name: c.Name, State: c.State, Connected: c.Connected}}
		}
		c.YourLevel = l.String()
		st.Consoles[i] = c
	}
	return st
}

// Status returns a snapshot of the target.
func (t *Target) Status() Status {
	st := Status{Name: t.Name, Description: t.Description, HasNotes: t.Notes() != "", Connected: t.Connected(), Control: t.Control(), Consoles: []ConsoleInfo{}}
	if p, err := t.Probe(); err == nil {
		ps := p.Status()
		t.mu.Lock()
		ps.GDBPort, ps.Debugger = t.debugPorts[""], t.debuggers[""]
		for i := range ps.Cores {
			key := ps.Cores[i].Name
			if key == MainCore {
				key = ""
			}
			ps.Cores[i].GDBPort, ps.Cores[i].Debugger = t.debugPorts[key], t.debuggers[key]
		}
		t.mu.Unlock()
		st.Probe = &ps
	}
	if ps, err := t.PowerStatus(); err == nil {
		st.Power = &ps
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

// SetNotes replaces the board's notes, also while it is in use.
func (t *Target) SetNotes(notes string) {
	t.mu.Lock()
	defer t.mu.Unlock()
	t.notes = notes
}

// Notes returns what the board's owner wrote for whoever works on it, or
// "". Whoever may see the board may read them.
func (t *Target) Notes() string {
	t.mu.Lock()
	defer t.mu.Unlock()
	return t.notes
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

// ConsolePort returns the port a console's status shows, or "".
func (t *Target) ConsolePort(console string) string {
	spec, ok := t.consoles[console]
	if !ok {
		return ""
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	return spec.Port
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

// GetFor is Get restricted to the targets a may see. A hidden target reads
// exactly like a missing one, so names a may not see do not leak.
func (r *Registry) GetFor(a Actor, name string) (*Target, error) {
	vis := r.Visible(a)
	names := make([]string, 0, len(vis))
	for _, t := range vis {
		names = append(names, t.Name)
	}
	sort.Strings(names)
	if name == "" {
		if len(vis) == 1 {
			return vis[0], nil
		}
		return nil, fmt.Errorf("%w: target name required; known targets: %v", ErrUnknown, names)
	}
	for _, t := range vis {
		if t.Name == name {
			return t, nil
		}
	}
	return nil, fmt.Errorf("%w: unknown target %q; known targets: %v", ErrUnknown, name, names)
}

// Visible returns the targets a may see, in configuration order.
func (r *Registry) Visible(a Actor) []*Target {
	var out []*Target
	for _, t := range r.All() {
		if t.Visible(a) {
			out = append(out, t)
		}
	}
	return out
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
