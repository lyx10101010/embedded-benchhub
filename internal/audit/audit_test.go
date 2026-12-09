package audit

import (
	"testing"
	"time"

	"github.com/lyx10101010/embedded-benchhub/internal/target"
)

func TestLogGroupsLinesAndRecordsActors(t *testing.T) {
	l, err := Open(t.TempDir(), "board/01")
	if err != nil {
		t.Fatal(err)
	}
	tg := target.New("board/01", "", nil, target.NewEventLog(0))
	l.Attach(tg)
	rx := l.RX("uart0")
	rx([]byte("U-Boot 1.1"))
	rx([]byte(".3\r\nHit any key"))
	tg.Events().Add(target.Event{Kind: "control", Actor: &target.Actor{Kind: target.KindAgent, Name: "claude"}, Detail: "acquired control"})
	time.Sleep(flushDelay + 100*time.Millisecond)

	got, err := l.Read(Query{})
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 3 {
		t.Fatalf("got %d entries: %+v", len(got), got)
	}
	if got[0].Kind != "rx" || got[0].Data != "U-Boot 1.1.3\r\n" {
		t.Fatalf("first entry %+v", got[0])
	}
	if got[1].Kind != "control" || got[1].Actor != "agent:claude" {
		t.Fatalf("second entry %+v", got[1])
	}
	if got[2].Data != "Hit any key" {
		t.Fatalf("partial line not flushed: %+v", got[2])
	}
	if last, _ := l.Read(Query{Limit: 1}); len(last) != 1 || last[0].Data != "Hit any key" {
		t.Fatalf("limit: %+v", last)
	}
	if err := l.Close(); err != nil {
		t.Fatal(err)
	}
}

func TestFollowingTwiceWritesEachEventOnce(t *testing.T) {
	l, err := Open(t.TempDir(), "board")
	if err != nil {
		t.Fatal(err)
	}
	defer l.Close()
	events := target.NewEventLog(0)
	for range 3 {
		l.Attach(target.New("board", "", nil, events))
	}
	events.Add(target.Event{Kind: "note", Detail: "once"})
	if got, _ := l.Read(Query{}); len(got) != 1 {
		t.Fatalf("got %d entries: %+v", len(got), got)
	}
}
