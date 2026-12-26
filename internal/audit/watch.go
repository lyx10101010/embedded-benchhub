package audit

import (
	"sync"
	"time"

	"github.com/lyx10101010/embedded-benchhub/internal/target"
)

// Watch makes a report of what happens on some boards from its start on,
// as Search.Run makes one of what the files hold. Its methods are for one
// goroutine.
type Watch struct {
	c       *collector
	cancels []func()
	more    chan struct{}

	mu    sync.Mutex
	queue []arrival
}

// arrival is an entry of the source with index source.
type arrival struct {
	source int
	entry  Entry
}

// Watch starts watching sources. Without a pattern no line counts, only
// crashes do. Early matches a line before it ends, such as a prompt; what
// the pattern's first group matched may then be cut short.
func (q Search) Watch(early bool, sources ...Source) *Watch {
	w := &Watch{more: make(chan struct{}, 1)}
	q.Since, q.Until = time.Time{}, time.Time{}
	w.c = newCollector(q, sources)
	w.c.all, w.c.early = false, early
	w.c.report.From = time.Now()
	for i, s := range sources {
		// Only queued here: Subscribe calls with the log locked, and Allow
		// may ask a target that is just writing to it.
		w.cancels = append(w.cancels, s.Log.Subscribe(func(e Entry) {
			w.mu.Lock()
			w.queue = append(w.queue, arrival{i, e})
			w.mu.Unlock()
			select {
			case w.more <- struct{}{}:
			default:
			}
		}))
	}
	return w
}

// More tells that Take has something to take.
func (w *Watch) More() <-chan struct{} { return w.more }

// Take adds what has arrived to the report. It returns whether a line
// matched, and the first crash among it.
func (w *Watch) Take() (matched bool, crash *Line) {
	w.mu.Lock()
	queue := w.queue
	w.queue = nil
	w.mu.Unlock()
	for _, a := range queue {
		before := w.c.report.CrashTotal
		if w.c.add(a.source, a.entry) {
			matched = true
		}
		if crash == nil && a.entry.Kind == target.KindCrash && w.c.report.CrashTotal > before {
			l := w.c.report.Crashes[len(w.c.report.Crashes)-1]
			crash = &l
		}
	}
	return matched, crash
}

// Close ends the watch and returns its report.
func (w *Watch) Close() Report {
	for _, cancel := range w.cancels {
		cancel()
	}
	w.cancels = nil
	w.Take()
	return w.c.finish(time.Now())
}
