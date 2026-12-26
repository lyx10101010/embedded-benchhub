package target

import (
	"sync"
	"time"
)

// Event is one entry in a target's timeline: a write, a break, a change of
// control or a port coming and going. Browsers show the timeline so a human
// can see exactly what an agent did.
type Event struct {
	Seq     int64     `json:"seq"`
	Time    time.Time `json:"time"`
	Kind    string    `json:"kind"` // control, write, break, lines, config, port, expect_send, exec, crash, watch
	Console string    `json:"console,omitempty"`
	Actor   *Actor    `json:"actor,omitempty"`
	Detail  string    `json:"detail"`
	// Resources names the resources whose holder the event reveals, such
	// as the consoles a change of control is about (ResourceBoard for the
	// board's own operations). MaySee shows the event only to those who
	// may watch them all. It stays on the server.
	Resources []string `json:"-"`
}

// KindCrash is the kind of the event of a crash seen in a console's output;
// Detail is the line that told of it.
const KindCrash = "crash"

// Crash is a board's latest crash.
type Crash struct {
	Time    time.Time `json:"time"`
	Console string    `json:"console"`
	Text    string    `json:"text"`
}

// EventLog keeps the most recent events in memory and notifies listeners.
type EventLog struct {
	mu     sync.Mutex
	max    int
	seq    int64
	events []Event
	notify chan struct{}
	sinks  []func(Event)
	// crashes holds the latest crash of each console: also after events
	// dropped it.
	crashes map[string]Crash
}

// NewEventLog keeps up to max events.
func NewEventLog(max int) *EventLog {
	if max <= 0 {
		max = 1000
	}
	return &EventLog{max: max, notify: make(chan struct{})}
}

// AddSink registers a function called for every new event, for example the
// audit log writer.
func (l *EventLog) AddSink(f func(Event)) {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.sinks = append(l.sinks, f)
}

// Add appends e, filling in its sequence number and time.
func (l *EventLog) Add(e Event) Event {
	l.mu.Lock()
	l.seq++
	e.Seq = l.seq
	if e.Time.IsZero() {
		e.Time = time.Now()
	}
	l.events = append(l.events, e)
	if len(l.events) > l.max {
		l.events = append(l.events[:0], l.events[len(l.events)-l.max:]...)
	}
	if e.Kind == KindCrash {
		if l.crashes == nil {
			l.crashes = make(map[string]Crash)
		}
		l.crashes[e.Console] = Crash{Time: e.Time, Console: e.Console, Text: e.Detail}
	}
	ch := l.notify
	l.notify = make(chan struct{})
	sinks := append([]func(Event){}, l.sinks...)
	l.mu.Unlock()
	close(ch)
	for _, s := range sinks {
		s(e)
	}
	return e
}

// LastCrash returns the latest crash on a console that may accepts, or nil.
func (l *EventLog) LastCrash(may func(console string) bool) *Crash {
	l.mu.Lock()
	defer l.mu.Unlock()
	var last *Crash
	for console, c := range l.crashes {
		if (last == nil || c.Time.After(last.Time)) && may(console) {
			last = &c
		}
	}
	return last
}

// Since returns events with a sequence number greater than seq, and a channel
// closed when the next event arrives.
func (l *EventLog) Since(seq int64) ([]Event, <-chan struct{}) {
	l.mu.Lock()
	defer l.mu.Unlock()
	var out []Event
	for _, e := range l.events {
		if e.Seq > seq {
			out = append(out, e)
		}
	}
	return out, l.notify
}
