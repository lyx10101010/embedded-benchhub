package mcpserver

import (
	"fmt"
	"strings"
	"testing"

	"github.com/lyx10101010/embedded-benchhub/internal/stream"
)

// A match after a whole boot log shows only the lines just before it, so
// one console_expect does not fill an agent's context.
func TestMatchTextKeepsTheLastLinesBeforeTheMatch(t *testing.T) {
	var b strings.Builder
	for i := 1; i <= 200; i++ {
		fmt.Fprintf(&b, "line %d\n", i)
	}
	got := matchText(stream.Match{Text: "ready", Start: 5000, End: 5005, Before: b.String()})
	if strings.Contains(got, "line 1\n") || strings.Contains(got, "line 160\n") {
		t.Fatalf("early lines kept:\n%s", got)
	}
	if !strings.Contains(got, "line 200") || !strings.Contains(got, "line 161\n") {
		t.Fatalf("last lines missing:\n%s", got)
	}
	if !strings.Contains(got, "160 earlier lines omitted") {
		t.Fatalf("no note of the omitted lines:\n%s", got)
	}
	short := matchText(stream.Match{Text: "ready", Before: "a\nb\n"})
	if strings.Contains(short, "omitted") || !strings.Contains(short, "a\nb\n") {
		t.Fatalf("short output changed:\n%s", short)
	}
}

func TestToolErrKeepsTheLastLinesSeen(t *testing.T) {
	var b strings.Builder
	for i := 1; i <= 200; i++ {
		fmt.Fprintf(&b, "line %d\n", i)
	}
	msg := toolErr(fmt.Errorf("timeout"), b.String()).Error()
	if strings.Contains(msg, "line 1\n") || !strings.Contains(msg, "line 200") || !strings.Contains(msg, "omitted") {
		t.Fatalf("got:\n%s", msg)
	}
}
