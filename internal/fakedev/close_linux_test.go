//go:build linux

package fakedev

import (
	"os"
	"testing"
	"time"
)

// A board that is closed while its reader waits for input must give the
// pseudo terminal back. Every e2e bench builds one, and a process that keeps
// them all open runs out of descriptors, which the serial library cannot
// survive: it uses select, which fails past descriptor 1023.
func TestCloseReleasesThePseudoTerminal(t *testing.T) {
	base := openFDCount(t)
	dev, err := New(time.Second)
	if err != nil {
		t.Skipf("no pty: %v", err)
	}
	// Let the reader block in its first read, as it does once a bench has
	// spent any time starting.
	time.Sleep(100 * time.Millisecond)
	if err := dev.Close(); err != nil {
		t.Fatal(err)
	}
	deadline := time.Now().Add(3 * time.Second)
	for openFDCount(t) > base && time.Now().Before(deadline) {
		time.Sleep(10 * time.Millisecond)
	}
	if got := openFDCount(t); got > base {
		t.Fatalf("Close left %d descriptors open (the pseudo terminal's master and slave)", got-base)
	}
}

func openFDCount(t *testing.T) int {
	t.Helper()
	ents, err := os.ReadDir("/proc/self/fd")
	if err != nil {
		t.Skipf("no /proc/self/fd: %v", err)
	}
	return len(ents)
}
