// Package audit writes session logs: everything a target's consoles received
// and sent, who sent it, and every timeline event, as JSON lines with one
// file per target per day.
package audit

import (
	"bufio"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/lyx10101010/embedded-benchhub/internal/folder"
	"github.com/lyx10101010/embedded-benchhub/internal/target"
)

// Entry is one line of a session log.
type Entry struct {
	Time    time.Time `json:"t"`
	Kind    string    `json:"kind"` // rx, tx or an event kind
	Console string    `json:"console,omitempty"`
	Actor   string    `json:"actor,omitempty"`
	Data    string    `json:"data"`
	// Resources is the event's target.Event.Resources, kept so that
	// readers see the entry only when they may see the event.
	Resources []string `json:"resources,omitempty"`
}

// flushDelay is how long a partial received line may wait before it is
// written anyway.
const flushDelay = 300 * time.Millisecond

// Log writes the session log of one target.
type Log struct {
	dir    string
	target string

	mu      sync.Mutex
	day     string
	f       *os.File
	w       *bufio.Writer
	pending map[string][]byte
	timers  map[string]*time.Timer
	closed  bool
	// err is why the last entry could not be written, nil once one was.
	err error
	// torn says a failed write may have left part of a line in the file.
	torn bool
	subs []*subscriber
	// following are the event logs already written to this log: a device
	// rebuilt after a settings change keeps both, and must not add a
	// second writer.
	following map[*target.EventLog]bool
}

// Open prepares the session log for a target under dir/<target>/. The
// folder is made with the first entry; that it cannot be, Err tells then.
func Open(dir, targetName string) *Log {
	return &Log{
		dir:       filepath.Join(dir, safeName(targetName)),
		target:    targetName,
		pending:   make(map[string][]byte),
		timers:    make(map[string]*time.Timer),
		following: make(map[*target.EventLog]bool),
	}
}

// Attach wires the log to a target: received bytes come from the consoles'
// OnRX hooks (see RX), sent bytes from the TX hook, plus all timeline events.
func (l *Log) Attach(t *target.Target) {
	t.SetTXHook(func(console string, a target.Actor, p []byte) {
		l.write(Entry{Time: time.Now(), Kind: "tx", Console: console, Actor: a.String(), Data: string(p)})
	})
	l.Follow(t.Events())
}

// Follow writes every event of events to the log. Following the same
// event log again changes nothing.
func (l *Log) Follow(events *target.EventLog) {
	l.mu.Lock()
	again := l.following[events]
	l.following[events] = true
	l.mu.Unlock()
	if again {
		return
	}
	events.AddSink(func(e target.Event) {
		actor := ""
		if e.Actor != nil {
			actor = e.Actor.String()
		}
		l.write(Entry{Time: e.Time, Kind: e.Kind, Console: e.Console, Actor: actor, Data: e.Detail, Resources: e.Resources})
	})
}

// RX returns a function suitable for stream.ConsoleOptions.OnRX. Received
// bytes are grouped into lines so the log stays readable.
func (l *Log) RX(console string) func(p []byte) {
	return func(p []byte) {
		l.mu.Lock()
		buf := append(l.pending[console], p...)
		var ready []byte
		if i := strings.LastIndexByte(string(buf), '\n'); i >= 0 {
			ready = append([]byte(nil), buf[:i+1]...)
			buf = buf[i+1:]
		}
		l.pending[console] = buf
		if len(buf) > 0 && l.timers[console] == nil && !l.closed {
			l.timers[console] = time.AfterFunc(flushDelay, func() { l.flushPending(console) })
		}
		l.mu.Unlock()
		if len(ready) > 0 {
			l.write(Entry{Time: time.Now(), Kind: "rx", Console: console, Data: string(ready)})
		}
	}
}

func (l *Log) flushPending(console string) {
	l.mu.Lock()
	buf := l.pending[console]
	l.pending[console] = nil
	delete(l.timers, console)
	l.mu.Unlock()
	if len(buf) > 0 {
		l.write(Entry{Time: time.Now(), Kind: "rx", Console: console, Data: string(buf)})
	}
}

func (l *Log) write(e Entry) {
	line, err := json.Marshal(e)
	if err != nil {
		return
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.closed {
		return
	}
	for _, s := range l.subs {
		s.f(e)
	}
	day := e.Time.Format("2006-01-02")
	if day != l.day || l.f == nil {
		l.rotateLocked(day)
	}
	if l.w == nil {
		return
	}
	_, err = l.w.Write(append(line, '\n'))
	if err == nil {
		err = l.w.Flush()
	}
	if err != nil {
		// A bufio.Writer refuses everything after its first error, so the
		// next entry opens the file again.
		_ = l.f.Close()
		l.f, l.w, l.torn = nil, nil, true
	}
	l.err = folder.Wrap(l.dir, err)
}

// subscriber is a function that Subscribe was given; a pointer to it tells
// two apart.
type subscriber struct{ f func(Entry) }

// Subscribe calls f with every entry from now on, in the order of the log
// and also while the log cannot be written. f is called with the log
// locked: it must be quick, and use neither the log nor a target. The
// function returned ends it.
func (l *Log) Subscribe(f func(Entry)) (cancel func()) {
	s := &subscriber{f}
	l.mu.Lock()
	defer l.mu.Unlock()
	l.subs = append(l.subs, s)
	return func() {
		l.mu.Lock()
		defer l.mu.Unlock()
		l.subs = slices.DeleteFunc(l.subs, func(x *subscriber) bool { return x == s })
	}
}

// Err says why the log cannot be written: the last entry, and maybe some
// before it, are missing from it. It is nil once an entry was written
// again. Whoever reads the log should be told, or missing entries pass for
// a silent board.
func (l *Log) Err() error {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.err
}

func (l *Log) rotateLocked(day string) {
	if l.f != nil {
		_ = l.w.Flush()
		_ = l.f.Close()
		l.f, l.w = nil, nil
	}
	err := os.MkdirAll(l.dir, 0o755)
	var f *os.File
	if err == nil {
		f, err = os.OpenFile(filepath.Join(l.dir, day+".jsonl"), os.O_WRONLY|os.O_CREATE|os.O_APPEND, 0o600)
	}
	if err != nil {
		l.err = folder.Wrap(l.dir, err)
		return
	}
	l.day, l.f, l.w = day, f, bufio.NewWriter(f)
	if l.torn {
		// End the line that a failed write left unfinished, so that it
		// does not swallow the next entry. Read skips it.
		_ = l.w.WriteByte('\n')
		l.torn = false
	}
}

// Close flushes pending data and closes the file.
func (l *Log) Close() error {
	l.mu.Lock()
	consoles := make([]string, 0, len(l.pending))
	for c, t := range l.timers {
		t.Stop()
		consoles = append(consoles, c)
	}
	l.mu.Unlock()
	for _, c := range consoles {
		l.flushPending(c)
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	l.closed = true
	if l.f == nil {
		return nil
	}
	_ = l.w.Flush()
	return l.f.Close()
}

// Query selects log entries.
type Query struct {
	// Day is YYYY-MM-DD; empty means today.
	Day string
	// Console filters by console name when set.
	Console string
	// Since and Until bound the entry time when non-zero.
	Since, Until time.Time
	// Limit keeps only the last Limit matching entries (default 200).
	Limit int
	// Allow, when set, keeps only the entries it accepts, before Limit
	// counts them: those the reader may see.
	Allow func(Entry) bool
}

// Read returns entries matching q, oldest first.
func (l *Log) Read(q Query) ([]Entry, error) {
	if q.Day == "" {
		q.Day = time.Now().Format("2006-01-02")
	}
	if _, err := time.Parse("2006-01-02", q.Day); err != nil {
		return nil, fmt.Errorf("day must be YYYY-MM-DD: %w", err)
	}
	if q.Limit <= 0 {
		q.Limit = 200
	}
	l.mu.Lock()
	if l.w != nil {
		_ = l.w.Flush()
	}
	l.mu.Unlock()
	f, err := os.Open(filepath.Join(l.dir, q.Day+".jsonl"))
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	defer f.Close()
	var out []Entry
	sc := bufio.NewScanner(f)
	sc.Buffer(make([]byte, 64<<10), 8<<20)
	for sc.Scan() {
		var e Entry
		if json.Unmarshal(sc.Bytes(), &e) != nil {
			continue
		}
		if q.Console != "" && e.Console != "" && e.Console != q.Console {
			continue
		}
		if !q.Since.IsZero() && e.Time.Before(q.Since) {
			continue
		}
		if !q.Until.IsZero() && e.Time.After(q.Until) {
			continue
		}
		if q.Allow != nil && !q.Allow(e) {
			continue
		}
		out = append(out, e)
		if len(out) > q.Limit*2 {
			out = append(out[:0], out[len(out)-q.Limit:]...)
		}
	}
	if len(out) > q.Limit {
		out = out[len(out)-q.Limit:]
	}
	return out, sc.Err()
}

// safeName keeps target names usable as directory names.
func safeName(s string) string {
	return strings.Map(func(r rune) rune {
		switch {
		case r >= 'a' && r <= 'z', r >= 'A' && r <= 'Z', r >= '0' && r <= '9', r == '-', r == '_', r == '.':
			return r
		}
		return '_'
	}, s)
}
