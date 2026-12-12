//go:build !windows

package app

import (
	"testing"
	"time"

	"github.com/lyx10101010/embedded-benchhub/internal/audit"
	"github.com/lyx10101010/embedded-benchhub/internal/target"
)

// Saving a device's settings rebuilds it on the same timeline and session
// log; each event must still be written to the log once, however often
// the settings were saved.
func TestSessionLogWritesEachEventOnceAfterSettingsChange(t *testing.T) {
	b := newBench(t)
	for i, desc := range []string{"first edit", "second edit"} {
		b.app.mu.Lock()
		tc := b.app.cfg.Targets[0]
		b.app.mu.Unlock()
		tc.Description = desc
		if _, err := b.app.UpdateTarget("board-01", tc); err != nil {
			t.Fatalf("edit %d: %v", i+1, err)
		}
	}
	tg, _ := b.app.Registry.Get("board-01")
	tg.Events().Add(target.Event{Kind: "note", Detail: "written once"})
	time.Sleep(100 * time.Millisecond)

	b.app.mu.Lock()
	lg := b.app.logs["board-01"]
	b.app.mu.Unlock()
	entries, err := lg.Read(audit.Query{Limit: 1000})
	if err != nil {
		t.Fatal(err)
	}
	n := 0
	for _, e := range entries {
		if e.Kind == "note" && e.Data == "written once" {
			n++
		}
	}
	if n != 1 {
		t.Fatalf("the event is in the session log %d times, want 1", n)
	}
}
