package audit

import (
	"bufio"
	"errors"
	"os"
	"path/filepath"
	"syscall"
	"testing"
	"time"

	"github.com/lyx10101010/embedded-benchhub/internal/folder"
	"github.com/lyx10101010/embedded-benchhub/internal/target"
)

func TestLogGroupsLinesAndRecordsActors(t *testing.T) {
	l := Open(t.TempDir(), "board/01")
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
	l := Open(t.TempDir(), "board")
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

// Entries that could not be written must not pass for silence on the
// board, so the log says that it fails, and stops saying so when it works
// again.
func TestLogTellsWhenItCannotBeWritten(t *testing.T) {
	root := t.TempDir()
	l := Open(root, "board")
	defer l.Close()
	events := target.NewEventLog(0)
	l.Follow(events)
	if l.Err() != nil {
		t.Fatalf("a new log fails: %v", l.Err())
	}

	// A file where the log's folder should be fails for every user, root
	// too.
	dir := filepath.Join(root, "board")
	if err := os.WriteFile(dir, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	events.Add(target.Event{Kind: "note", Detail: "lost"})
	var fe *folder.Error
	if err := l.Err(); !errors.As(err, &fe) || fe.Dir != dir {
		t.Fatalf("a log without its folder: %v", err)
	}

	if err := os.Remove(dir); err != nil {
		t.Fatal(err)
	}
	events.Add(target.Event{Kind: "note", Detail: "kept"})
	if err := l.Err(); err != nil {
		t.Fatalf("the log still fails: %v", err)
	}
	if got, err := l.Read(Query{}); err != nil || len(got) != 1 || got[0].Data != "kept" {
		t.Fatalf("after the folder is back: %+v, %v", got, err)
	}
}

// A full disk fails the write, not the open. The log goes on by itself
// once there is room, and what a torn line left behind costs no entry.
func TestLogGoesOnAfterAFullDisk(t *testing.T) {
	full, err := os.OpenFile("/dev/full", os.O_WRONLY, 0)
	if err != nil {
		t.Skipf("no /dev/full: %v", err)
	}
	root := t.TempDir()
	l := Open(root, "board")
	defer l.Close()
	events := target.NewEventLog(0)
	l.Follow(events)

	if err := os.Mkdir(filepath.Join(root, "board"), 0o700); err != nil {
		t.Fatal(err)
	}
	file := filepath.Join(root, "board", time.Now().Format("2006-01-02")+".jsonl")
	if err := os.WriteFile(file, []byte(`{"t":"2026-01-02T03:0`), 0o600); err != nil {
		t.Fatal(err)
	}
	l.mu.Lock()
	l.day, l.f, l.w = time.Now().Format("2006-01-02"), full, bufio.NewWriter(full)
	l.mu.Unlock()
	events.Add(target.Event{Kind: "note", Detail: "lost"})
	if err := l.Err(); !errors.Is(err, syscall.ENOSPC) {
		t.Fatalf("a full disk: %v", err)
	}
	events.Add(target.Event{Kind: "note", Detail: "kept"})
	if err := l.Err(); err != nil {
		t.Fatalf("the log still fails: %v", err)
	}
	if got, err := l.Read(Query{}); err != nil || len(got) != 1 || got[0].Data != "kept" {
		t.Fatalf("after there is room again: %+v, %v", got, err)
	}
}
