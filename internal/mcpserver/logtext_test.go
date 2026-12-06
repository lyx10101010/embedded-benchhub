package mcpserver

import (
	"strings"
	"testing"
	"time"

	"github.com/lyx10101010/embedded-benchhub/internal/audit"
)

// One received entry can hold minutes of output, so a limit on entries
// does not bound the reply; its size is bounded and the newest is kept.
func TestLogTextKeepsTheNewestWithinMaxBytes(t *testing.T) {
	at := time.Date(2026, 12, 7, 6, 0, 0, 0, time.UTC)
	big := strings.Repeat("I (1) SystemInfo: free sram: 146351\n", 200)
	entries := []audit.Entry{
		{Time: at, Kind: "rx", Data: big},
		{Time: at.Add(time.Minute), Kind: "rx", Data: big},
		{Time: at.Add(2 * time.Minute), Kind: "port", Data: "port opened"},
	}
	got := logText(entries, 2000)
	if len(got) > 2200 {
		t.Fatalf("reply is %d bytes", len(got))
	}
	if !strings.HasSuffix(strings.TrimSpace(got), "port opened") {
		t.Fatalf("newest entry missing:\n%s", got)
	}
	if !strings.Contains(got, "earlier") {
		t.Fatalf("no note of what was left out:\n%s", got)
	}
	small := logText(entries[2:], 2000)
	if strings.Contains(small, "earlier") || !strings.Contains(small, "port opened") {
		t.Fatalf("small log changed:\n%s", small)
	}
}

func TestLogTextKeepsTheEndOfOneHugeEntry(t *testing.T) {
	big := strings.Repeat("old line\n", 1000) + "the last line\n"
	got := logText([]audit.Entry{{Kind: "rx", Data: big}}, 500)
	if len(got) > 700 || !strings.Contains(got, "the last line") || !strings.Contains(got, "start of this one left out") {
		t.Fatalf("%d bytes:\n%s", len(got), got)
	}
}
