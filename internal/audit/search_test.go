package audit

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"
	"time"
)

// at is a time on 2 January 2026, or a day before or after it.
func at(day int, clock string) time.Time {
	t, err := time.ParseInLocation("15:04:05.000", clock, time.Local)
	if err != nil {
		panic(err)
	}
	return time.Date(2026, 1, 2+day, t.Hour(), t.Minute(), t.Second(), t.Nanosecond(), time.Local)
}

// logWith is a session log of board that holds entries.
func logWith(t *testing.T, board string, entries ...Entry) *Log {
	t.Helper()
	root := t.TempDir()
	for _, e := range entries {
		line, err := json.Marshal(e)
		if err != nil {
			t.Fatal(err)
		}
		if err := os.MkdirAll(filepath.Join(root, board), 0o700); err != nil {
			t.Fatal(err)
		}
		f, err := os.OpenFile(filepath.Join(root, board, e.Time.Format("2006-01-02")+".jsonl"), os.O_WRONLY|os.O_CREATE|os.O_APPEND, 0o600)
		if err != nil {
			t.Fatal(err)
		}
		_, _ = fmt.Fprintf(f, "%s\n", line)
		_ = f.Close()
	}
	l := Open(root, board)
	t.Cleanup(func() { _ = l.Close() })
	return l
}

func rx(tm time.Time, console, data string) Entry {
	return Entry{Time: tm, Kind: "rx", Console: console, Data: data}
}

// shown is a report's lines, one string each.
func shown(r Report) []string {
	out := []string{}
	for _, l := range r.Lines {
		s := l.Time.Format("02 15:04:05.000 ") + l.Board
		if l.Console != "" {
			s += "/" + l.Console
		}
		if l.Kind != "rx" {
			s += " " + l.Kind
		}
		out = append(out, s+" "+l.Text)
	}
	return out
}

func expectLines(t *testing.T, r Report, want ...string) {
	t.Helper()
	if got := shown(r); !slices.Equal(got, want) {
		t.Fatalf("got\n  %s\nwant\n  %s", strings.Join(got, "\n  "), strings.Join(want, "\n  "))
	}
}

func search(t *testing.T, q Search, sources ...Source) Report {
	t.Helper()
	r, err := q.Run(context.Background(), sources...)
	if err != nil {
		t.Fatal(err)
	}
	return r
}

// Boards that work together are read together: their lines in the order
// they came, over midnight, each with its board and console.
func TestSearchMergesBoardsByTime(t *testing.T) {
	node := logWith(t, "node",
		rx(at(-1, "23:59:58.000"), "uart", "tx 1\r\nnoise\r\n"),
		rx(at(0, "00:00:02.000"), "uart", "\x1b[32mtx 2\x1b[0m\r\n"),
		rx(at(0, "00:00:09.000"), "uart", "tx 3\r\n"))
	gw := logWith(t, "gateway",
		rx(at(-1, "23:59:58.100"), "shell", "rx 1\n"),
		rx(at(0, "00:00:02.100"), "shell", "rx 2\n"),
		rx(at(0, "00:00:02.200"), "uart0", "rx 2 again\n"))
	q := Search{Since: at(-1, "23:59:00.000"), Until: at(0, "00:00:05.000"), Pattern: regexp.MustCompile(`^[tr]x \d`)}
	r := search(t, q, Source{Board: "node", Log: node}, Source{Board: "gateway", Log: gw, Consoles: []string{"shell"}})
	expectLines(t, r,
		"01 23:59:58.000 node/uart tx 1",
		"01 23:59:58.100 gateway/shell rx 1",
		"02 00:00:02.000 node/uart tx 2",
		"02 00:00:02.100 gateway/shell rx 2")
	if r.Total != 4 {
		t.Fatalf("total %d", r.Total)
	}

	// Only the newest are kept; the total still counts them all.
	q.Limit = 1
	r = search(t, q, Source{Board: "node", Log: node}, Source{Board: "gateway", Log: gw, Consoles: []string{"shell"}})
	expectLines(t, r, "02 00:00:02.100 gateway/shell rx 2")
	if r.Total != 4 {
		t.Fatalf("total %d", r.Total)
	}
}

// The log writes a line in parts when the board pauses in it. A search
// sees the whole line, at the time it was complete: a prompt waits for
// hours until somebody types behind it.
func TestSearchJoinsLines(t *testing.T) {
	l := logWith(t, "board",
		rx(at(0, "08:00:00.000"), "uart", "boot\r\nroot@dev:~# "),
		rx(at(0, "08:00:00.000"), "shell", "other con"),
		rx(at(0, "10:00:00.000"), "uart", "reb"),
		rx(at(0, "10:00:00.400"), "uart", "oot\r\n"),
		rx(at(0, "10:00:01.000"), "shell", "sole\n"),
		rx(at(0, "10:00:02.000"), "uart", "login: "))
	r := search(t, Search{Since: at(0, "09:00:00.000"), Until: at(0, "11:00:00.000"), Pattern: regexp.MustCompile(`reboot|console|login`)}, Source{Board: "board", Log: l})
	expectLines(t, r,
		"02 10:00:00.400 board/uart root@dev:~# reboot",
		"02 10:00:01.000 board/shell other console",
		"02 10:00:02.000 board/uart login: ")
}

// Counting answers "how many of which, since when" without the lines.
func TestSearchCounts(t *testing.T) {
	var entries []Entry
	for i := range 40 {
		kind := "tx"
		if i%4 == 3 {
			kind = "join"
		}
		entries = append(entries, rx(at(0, "10:00:00.000").Add(time.Duration(i)*time.Second), "uart", fmt.Sprintf("@EVT {\"ev\":%q,\"n\":%d}\r\n", kind, i)))
	}
	node := logWith(t, "node", entries...)
	r := search(t, Search{Since: at(0, "00:00:00.000"), Until: at(0, "23:00:00.000"), Pattern: regexp.MustCompile(`"ev":"(\w+)"`)}, Source{Board: "node", Log: node})
	want := []Group{
		{Board: "node", Console: "uart", Value: "tx", Count: 30, First: at(0, "10:00:00.000"), Last: at(0, "10:00:38.000")},
		{Board: "node", Console: "uart", Value: "join", Count: 10, First: at(0, "10:00:03.000"), Last: at(0, "10:00:39.000")},
	}
	if len(r.Groups) != 2 || r.Total != 40 {
		t.Fatalf("groups %+v of %d", r.Groups, r.Total)
	}
	for i, g := range r.Groups {
		w := want[i]
		if g.Board != w.Board || g.Console != w.Console || g.Value != w.Value || g.Count != w.Count || !g.First.Equal(w.First) || !g.Last.Equal(w.Last) {
			t.Fatalf("group %d: %+v, want %+v", i, g, w)
		}
	}

	// A value that differs on every line does not grow without end.
	r = search(t, Search{Since: at(0, "00:00:00.000"), Until: at(0, "23:00:00.000"), Pattern: regexp.MustCompile(`"n":(\d+)`), MaxGroups: 10}, Source{Board: "node", Log: node})
	if len(r.Groups) != 10 || r.Ungrouped != 30 || r.Total != 40 {
		t.Fatalf("%d groups, %d lines without one, total %d", len(r.Groups), r.Ungrouped, r.Total)
	}
}

// Nothing found means nothing only while the port was open, so what
// closes a port is always told. What was typed is not output: a search
// for a command finds its echo once, not the keys and the exec as well.
func TestSearchTellsWhatInterruptedTheOutput(t *testing.T) {
	l := logWith(t, "board",
		Entry{Time: at(0, "09:00:00.000"), Kind: "port", Console: "uart", Data: "before the time asked for"},
		Entry{Time: at(0, "10:00:00.000"), Kind: "exec", Console: "uart", Actor: "agent:claude", Data: "lw send"},
		Entry{Time: at(0, "10:00:00.010"), Kind: "tx", Console: "uart", Actor: "agent:claude", Data: "lw send\r"},
		rx(at(0, "10:00:00.020"), "uart", "lw send\r\n"),
		Entry{Time: at(0, "10:00:05.000"), Kind: "port", Console: "uart", Data: "port closed: gone"},
		Entry{Time: at(0, "10:00:06.000"), Kind: "port", Console: "shell", Data: "of another console"},
		Entry{Time: at(0, "10:00:09.000"), Kind: "connection", Data: "disconnected"},
		Entry{Time: at(0, "10:00:10.000"), Kind: "control", Data: "released control"})
	q := Search{Since: at(0, "10:00:00.000"), Until: at(0, "11:00:00.000"), Pattern: regexp.MustCompile(`lw send`)}
	src := Source{Board: "board", Log: l, Consoles: []string{"uart"}}
	r := search(t, q, src)
	expectLines(t, r, "02 10:00:00.020 board/uart lw send")
	if len(r.Events) != 2 || r.Events[0].Text != "port closed: gone" || r.Events[1].Text != "disconnected" {
		t.Fatalf("events: %+v", r.Events)
	}

	// Without a pattern it is the whole timeline, without the output what
	// people and agents did.
	q.Pattern = nil
	r = search(t, q, src)
	if len(r.Lines) != 6 || r.Total != 6 {
		t.Fatalf("timeline: %v", shown(r))
	}
	q.SkipOutput, q.Pattern = true, regexp.MustCompile(`lw`)
	expectLines(t, search(t, q, src),
		"02 10:00:00.000 board/uart exec lw send",
		"02 10:00:00.010 board/uart tx lw send\r")
}

// "Nothing found" on a board that printed nothing at all is another answer
// than on one that printed something else.
func TestSearchNamesSilentBoards(t *testing.T) {
	loud := logWith(t, "loud", rx(at(0, "10:00:00.000"), "uart", "hello\n"))
	still := logWith(t, "still", rx(at(0, "08:00:00.000"), "uart", "too early\n"),
		Entry{Time: at(0, "10:00:00.000"), Kind: "port", Console: "uart", Data: "port closed"})
	r := search(t, Search{Since: at(0, "09:00:00.000"), Until: at(0, "11:00:00.000"), Pattern: regexp.MustCompile("none")},
		Source{Board: "loud", Log: loud}, Source{Board: "still", Log: still})
	if r.Total != 0 || !slices.Equal(r.Silent, []string{"still"}) {
		t.Fatalf("total %d, silent %v", r.Total, r.Silent)
	}
}

func TestSearchObeysAllowAndCancel(t *testing.T) {
	l := logWith(t, "board", rx(at(0, "10:00:00.000"), "uart", "open\n"), rx(at(0, "10:00:01.000"), "secret", "hidden\n"))
	q := Search{Since: at(0, "00:00:00.000"), Until: at(0, "23:00:00.000")}
	r := search(t, q, Source{Board: "board", Log: l, Allow: func(e Entry) bool { return e.Console != "secret" }})
	expectLines(t, r, "02 10:00:00.000 board/uart open")

	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err := q.Run(ctx, Source{Board: "board", Log: l}); err != context.Canceled {
		t.Fatalf("a caller that went away: %v", err)
	}
}

func TestParseTime(t *testing.T) {
	now := at(0, "12:30:00.000")
	for in, want := range map[string]time.Time{
		"90m":                 at(0, "11:00:00.000"),
		"2d":                  at(-2, "12:30:00.000"),
		"1d12h":               at(-1, "00:30:00.000"),
		"08:15":               at(0, "08:15:00.000"),
		"08:15:30.250":        at(0, "08:15:30.250"),
		"23:50":               at(-1, "23:50:00.000"),
		"2026-01-01":          at(-1, "00:00:00.000"),
		"2026-01-01 22:00":    at(-1, "22:00:00.000"),
		"2026-01-01T22:00:05": at(-1, "22:00:05.000"),
	} {
		if got, err := ParseTime(in, now, false); err != nil || !got.Equal(want) {
			t.Errorf("%q: %v, %v; want %v", in, got, err, want)
		}
	}
	if got, err := ParseTime(at(-1, "22:00:00.000").UTC().Format(time.RFC3339), now, false); err != nil || !got.Equal(at(-1, "22:00:00.000")) {
		t.Errorf("RFC 3339: %v, %v", got, err)
	}
	// A day as the end is the end of that day.
	if got, err := ParseTime("2026-01-01", now, true); err != nil || !got.Equal(at(0, "00:00:00.000").Add(-time.Nanosecond)) {
		t.Errorf("a day as the end: %v, %v", got, err)
	}
	for _, in := range []string{"", "soon", "-5m", "25:00", "2026-13-01"} {
		if got, err := ParseTime(in, now, false); err == nil {
			t.Errorf("%q gave %v", in, got)
		}
	}
}

func crashAt(tm time.Time, console, text string) Entry {
	return Entry{Time: tm, Kind: "crash", Console: console, Data: text}
}

// Crashes are told whatever the pattern is.
func TestSearchTellsCrashes(t *testing.T) {
	var entries []Entry
	for i := range 30 {
		entries = append(entries, crashAt(at(0, "10:00:00.000").Add(time.Duration(i)*time.Minute), "uart", fmt.Sprintf("panic %d", i)))
	}
	l := logWith(t, "board", entries...)
	r := search(t, Search{Since: at(0, "09:00:00.000"), Until: at(0, "11:00:00.000"), Pattern: regexp.MustCompile("none")}, Source{Board: "board", Log: l})
	if r.CrashTotal != 30 || len(r.Crashes) != maxEvents || r.Crashes[maxEvents-1].Text != "panic 29" || r.EventTotal != 0 || r.Total != 0 {
		t.Fatalf("%d crashes, %d listed, %d events, %d lines", r.CrashTotal, len(r.Crashes), r.EventTotal, r.Total)
	}
}

// next takes what arrives on w until something matched or a board crashed.
func next(t *testing.T, w *Watch) (bool, *Line) {
	t.Helper()
	deadline := time.After(2 * time.Second)
	for {
		if matched, crash := w.Take(); matched || crash != nil {
			return matched, crash
		}
		select {
		case <-w.More():
		case <-deadline:
			t.Fatal("nothing arrived")
		}
	}
}

func TestWatch(t *testing.T) {
	root := t.TempDir()
	node, gw := Open(root, "node"), Open(root, "gateway")
	defer node.Close()
	defer gw.Close()
	node.RX("uart")([]byte("join ok before\n"))
	w := Search{Pattern: regexp.MustCompile(`join (\w+)`)}.Watch(true, Source{Board: "node", Log: node}, Source{Board: "gateway", Log: gw, Consoles: []string{"shell"}})
	node.RX("uart")([]byte("noise\n"))
	gw.RX("uart")([]byte("join other console\n"))
	gw.RX("shell")([]byte("join failed\n"))
	if matched, crash := next(t, w); !matched || crash != nil {
		t.Fatalf("matched %v, crash %v", matched, crash)
	}
	// A line that does not end, such as a prompt, counts once.
	node.RX("uart")([]byte("join prompt> "))
	next(t, w)
	node.RX("uart")([]byte("\n"))
	node.write(crashAt(time.Now(), "uart", "panic"))
	if matched, crash := next(t, w); matched || crash == nil || crash.Board != "node" || crash.Text != "panic" {
		t.Fatalf("matched %v, crash %v", matched, crash)
	}
	r := w.Close()
	if r.Total != 2 || len(r.Groups) != 2 || r.CrashTotal != 1 || r.Silent != nil {
		t.Fatalf("report: %+v", r)
	}
	node.RX("uart")([]byte("join late\n"))
	if n := len(node.subs) + len(gw.subs); n != 0 {
		t.Fatalf("%d subscriptions left", n)
	}
}

// A watch goes on while nothing can be written, and without a pattern it
// is for crashes only.
func TestWatchWithoutPatternOrDisk(t *testing.T) {
	root := t.TempDir()
	if err := os.WriteFile(filepath.Join(root, "board"), nil, 0o600); err != nil {
		t.Fatal(err)
	}
	l := Open(root, "board")
	defer l.Close()
	w := Search{}.Watch(false, Source{Board: "board", Log: l})
	l.RX("uart")([]byte("output\n"))
	l.write(crashAt(time.Now(), "uart", "panic"))
	if matched, crash := next(t, w); matched || crash == nil {
		t.Fatalf("matched %v, crash %v", matched, crash)
	}
	if r := w.Close(); r.Total != 0 || r.CrashTotal != 1 || len(r.Silent) != 0 || l.Err() == nil {
		t.Fatalf("report %+v, log error %v", r, l.Err())
	}
}
