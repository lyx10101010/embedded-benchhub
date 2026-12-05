//go:build linux

package app

import (
	"os"
	"testing"
	"time"
)

func openFDCount(t *testing.T) int {
	t.Helper()
	ents, err := os.ReadDir("/proc/self/fd")
	if err != nil {
		t.Skipf("no /proc/self/fd: %v", err)
	}
	return len(ents)
}

// Every e2e bench must give back all its descriptors. A package run that
// leaks two per bench reaches descriptor 1024, where the serial library's
// select panics with an index out of range.
func TestBenchLeavesNoDescriptorsOpen(t *testing.T) {
	for name, build := range map[string]func(*testing.T){
		"disconnected": func(t *testing.T) { newDisconnectedBench(t) },
		"connected":    func(t *testing.T) { newBench(t) },
		"mesh pair":    func(t *testing.T) { requestingPair(t) },
	} {
		t.Run(name, func(t *testing.T) {
			base := openFDCount(t)
			t.Run("bench", build)
			deadline := time.Now().Add(3 * time.Second)
			for openFDCount(t) > base && time.Now().Before(deadline) {
				time.Sleep(10 * time.Millisecond)
			}
			if got := openFDCount(t); got > base {
				t.Fatalf("%d descriptors still open after the bench's cleanup", got-base)
			}
		})
	}
}
