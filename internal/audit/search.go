package audit

import (
	"bufio"
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/lyx10101010/embedded-benchhub/internal/stream"
	"github.com/lyx10101010/embedded-benchhub/internal/target"
)

// Limits of a search.
const (
	// MaxDays is how many days a search may span; each is a file to read.
	MaxDays = 31
	// DefaultLimit is how many lines a report holds unless asked otherwise.
	DefaultLimit = 200
	// defaultGroups is how many different values a report counts.
	defaultGroups = 50
	// maxEvents is how many of the newest events a report holds.
	maxEvents = 20
	// maxValue cuts the value a group is named by, and maxPartial an
	// output line that never ends, such as a stream of binary data.
	maxValue   = 80
	maxPartial = 64 << 10
)

// Source is one board, or some of its consoles, in a search.
type Source struct {
	// Board names the board in the report.
	Board string
	Log   *Log
	// Consoles leaves out the other consoles when not empty. Events of the
	// whole board stay.
	Consoles []string
	// Allow, when set, keeps only the entries it accepts.
	Allow func(Entry) bool
}

// Search looks through session logs line by line.
type Search struct {
	// Since and Until bound the time. Both must be set for Run.
	Since, Until time.Time
	// Pattern keeps the output lines it matches, without escape sequences;
	// nil keeps every line, and what was typed and done as well.
	Pattern *regexp.Regexp
	// SkipOutput looks at what was typed and done instead of the output.
	SkipOutput bool
	// Limit is how many of the newest lines the report holds
	// (DefaultLimit when 0), MaxGroups how many different values it counts.
	Limit, MaxGroups int
}

// Line is one line of output, or one other entry.
type Line struct {
	Time    time.Time `json:"time"`
	Board   string    `json:"board"`
	Console string    `json:"console,omitempty"`
	Kind    string    `json:"kind"`
	Actor   string    `json:"actor,omitempty"`
	Text    string    `json:"text"`
}

// Group counts the matching lines of one console that have the same Value:
// what the pattern's first group matched, "" when it has none.
type Group struct {
	Board   string    `json:"board"`
	Console string    `json:"console,omitempty"`
	Value   string    `json:"value,omitempty"`
	Count   int       `json:"count"`
	First   time.Time `json:"first"`
	Last    time.Time `json:"last"`
}

// Report is what a search found.
type Report struct {
	From time.Time `json:"from"`
	To   time.Time `json:"to"`
	// Total counts the matching lines; Lines holds the newest, oldest
	// first.
	Total int    `json:"total"`
	Lines []Line `json:"lines"`
	// Groups counts them by console and value, the most frequent value of
	// a console first. Ungrouped counts the lines whose value came after
	// MaxGroups others.
	Groups    []Group `json:"groups"`
	Ungrouped int     `json:"ungrouped,omitempty"`
	// Crashes are the newest crashes of the boards, CrashTotal how many
	// there were.
	Crashes    []Line `json:"crashes"`
	CrashTotal int    `json:"crash_total"`
	// Events are the newest of what interrupts a board's output: ports,
	// connecting, power and flashing. They tell a silent board from one
	// that nobody listened to. EventTotal counts them all.
	Events     []Line `json:"events"`
	EventTotal int    `json:"event_total"`
	// Silent names the boards without any output in this time, matching or
	// not: nothing found on them says little.
	Silent []string `json:"silent,omitempty"`
}

// interrupts are the kinds of Report.Events.
var interrupts = []string{"port", "connection", "power", "flash"}

// Run searches the logs of sources together, in the order of time.
func (q Search) Run(ctx context.Context, sources ...Source) (Report, error) {
	c := newCollector(q, sources)
	readers := make([]*reader, len(sources))
	defer func() {
		for _, r := range readers {
			r.close()
		}
	}()
	for i, s := range sources {
		readers[i] = s.Log.reader(q.Since, q.Until)
		if err := readers[i].next(); err != nil {
			return Report{}, err
		}
	}
	for n := 0; ; n++ {
		if n%256 == 0 && ctx.Err() != nil {
			return Report{}, ctx.Err()
		}
		first := -1
		for i, r := range readers {
			if r.ok && (first < 0 || r.entry.Time.Before(readers[first].entry.Time)) {
				first = i
			}
		}
		if first < 0 {
			return c.finish(q.Until), nil
		}
		c.add(first, readers[first].entry)
		if err := readers[first].next(); err != nil {
			return Report{}, err
		}
	}
}

// reader goes through the entries of a log's days, one at a time.
type reader struct {
	log       *Log
	day, last time.Time
	f         *os.File
	sc        *bufio.Scanner
	entry     Entry
	ok        bool
}

// reader starts at the day of from: its earlier entries hold the start of
// lines that end later.
func (l *Log) reader(from, to time.Time) *reader {
	l.mu.Lock()
	if l.w != nil {
		_ = l.w.Flush()
	}
	l.mu.Unlock()
	from, to = from.Local(), to.Local()
	return &reader{log: l, day: startOfDay(from), last: startOfDay(to)}
}

func startOfDay(t time.Time) time.Time {
	return time.Date(t.Year(), t.Month(), t.Day(), 0, 0, 0, 0, t.Location())
}

func (r *reader) close() {
	if r != nil && r.f != nil {
		_ = r.f.Close()
		r.f = nil
	}
}

// next reads the next entry into r.entry; r.ok is false after the last.
func (r *reader) next() error {
	r.ok = false
	for {
		for r.f == nil {
			if r.day.After(r.last) {
				return nil
			}
			f, err := os.Open(filepath.Join(r.log.dir, r.day.Format("2006-01-02")+".jsonl"))
			r.day = r.day.AddDate(0, 0, 1)
			if errors.Is(err, fs.ErrNotExist) {
				continue
			}
			if err != nil {
				return err
			}
			r.f, r.sc = f, bufio.NewScanner(f)
			r.sc.Buffer(make([]byte, 64<<10), 8<<20)
		}
		for r.sc.Scan() {
			var e Entry
			if json.Unmarshal(r.sc.Bytes(), &e) == nil {
				r.entry, r.ok = e, true
				return nil
			}
		}
		err := r.sc.Err()
		r.close()
		if err != nil {
			return err
		}
	}
}

// collector makes a report out of entries, from the files or as they
// happen.
type collector struct {
	q       Search
	sources []Source
	// heard tells which sources had output in the time asked for.
	heard   []bool
	report  Report
	groups  map[groupKey]*Group
	partial map[partKey]*part
	// all counts every entry, for want of a pattern.
	all bool
	// early matches a line before it ends, for output that stops at a
	// prompt; it is still counted once.
	early bool
}

type groupKey struct {
	source         int
	console, value string
}

type partKey struct {
	source  int
	console string
}

// part is a line of output that has not ended.
type part struct {
	time time.Time
	text string
	// counted says it matched already.
	counted bool
}

func newCollector(q Search, sources []Source) *collector {
	if q.Limit <= 0 {
		q.Limit = DefaultLimit
	}
	if q.MaxGroups <= 0 {
		q.MaxGroups = defaultGroups
	}
	return &collector{q: q, sources: sources, heard: make([]bool, len(sources)), groups: map[groupKey]*Group{}, partial: map[partKey]*part{}, all: q.Pattern == nil,
		report: Report{From: q.Since, Lines: []Line{}, Groups: []Group{}, Crashes: []Line{}, Events: []Line{}}}
}

// add takes the next entry of the source with index i, and says whether a
// line matched.
func (c *collector) add(i int, e Entry) (matched bool) {
	s := &c.sources[i]
	if len(s.Consoles) > 0 && e.Console != "" && !slices.Contains(s.Consoles, e.Console) {
		return false
	}
	if s.Allow != nil && !s.Allow(e) {
		return false
	}
	if e.Kind == "rx" {
		c.heard[i] = c.heard[i] || c.within(e.Time)
		return (c.all || c.q.Pattern != nil) && !c.q.SkipOutput && c.output(i, e)
	}
	if !c.within(e.Time) {
		return false
	}
	l := Line{Time: e.Time, Board: s.Board, Console: e.Console, Kind: e.Kind, Actor: e.Actor, Text: e.Data}
	switch {
	case e.Kind == target.KindCrash:
		c.report.CrashTotal++
		c.report.Crashes = keepLast(append(c.report.Crashes, l), maxEvents)
	case slices.Contains(interrupts, e.Kind):
		c.report.EventTotal++
		c.report.Events = keepLast(append(c.report.Events, l), maxEvents)
	}
	return (c.all || c.q.SkipOutput) && c.line(i, l)
}

// output joins what the log wrote in parts and looks at each line. A line
// has the time of its end: the prompt before a command may be hours older.
func (c *collector) output(i int, e Entry) (matched bool) {
	key := partKey{i, e.Console}
	p := c.partial[key]
	if p == nil {
		p = &part{}
		c.partial[key] = p
	}
	p.time = e.Time
	look := func(text string) bool {
		return c.within(e.Time) && c.line(i, Line{Time: e.Time, Board: c.sources[i].Board, Console: e.Console, Kind: "rx", Text: stream.StripANSI([]byte(text))})
	}
	rest := e.Data
	for {
		line, after, ended := strings.Cut(rest, "\n")
		p.text += line
		if !ended && len(p.text) < maxPartial {
			break
		}
		if !p.counted && look(p.text) {
			matched = true
		}
		p.text, p.counted = "", false
		if rest = after; !ended {
			break
		}
	}
	if c.early && p.text != "" && !p.counted && look(p.text) {
		p.counted, matched = true, true
	}
	return matched
}

func (c *collector) within(t time.Time) bool {
	return !t.Before(c.q.Since) && (c.q.Until.IsZero() || !t.After(c.q.Until))
}

// line counts and keeps l when it matches.
func (c *collector) line(i int, l Line) bool {
	value := ""
	if c.q.Pattern != nil {
		m := c.q.Pattern.FindStringSubmatch(l.Text)
		if m == nil {
			return false
		}
		if len(m) > 1 {
			value = m[1]
			if len(value) > maxValue {
				value = strings.ToValidUTF8(value[:maxValue], "") + "…"
			}
		}
	}
	c.report.Total++
	c.report.Lines = keepLast(append(c.report.Lines, l), c.q.Limit)
	key := groupKey{i, l.Console, value}
	g := c.groups[key]
	if g == nil {
		if len(c.groups) >= c.q.MaxGroups {
			c.report.Ungrouped++
			return true
		}
		g = &Group{Board: l.Board, Console: l.Console, Value: value, First: l.Time}
		c.groups[key] = g
	}
	g.Count++
	g.Last = l.Time
	return true
}

// keepLast drops the oldest lines beyond max, now and then: the slice may
// be up to twice as long in between.
func keepLast(lines []Line, max int) []Line {
	if len(lines) > 2*max {
		lines = append(lines[:0], lines[len(lines)-max:]...)
	}
	return lines
}

func lastOf(lines []Line, max int) []Line { return lines[len(lines)-min(max, len(lines)):] }

// finish returns the report up to now, with the lines that have not ended.
func (c *collector) finish(now time.Time) Report {
	for key, p := range c.partial {
		if p.text != "" && !p.counted && c.within(p.time) {
			c.line(key.source, Line{Time: p.time, Board: c.sources[key.source].Board, Console: key.console, Kind: "rx", Text: stream.StripANSI([]byte(p.text))})
			p.counted = true
		}
	}
	r := c.report
	r.To = now
	byTime := func(a, b Line) int { return a.Time.Compare(b.Time) }
	r.Lines = slices.Clone(r.Lines)
	slices.SortStableFunc(r.Lines, byTime)
	r.Lines = lastOf(r.Lines, c.q.Limit)
	r.Crashes = slices.Clone(lastOf(r.Crashes, maxEvents))
	r.Events = slices.Clone(lastOf(r.Events, maxEvents))
	r.Silent = nil
	for i, s := range c.sources {
		if !c.heard[i] {
			r.Silent = append(r.Silent, s.Board)
		}
	}
	keys := make([]groupKey, 0, len(c.groups))
	for k := range c.groups {
		keys = append(keys, k)
	}
	slices.SortFunc(keys, func(a, b groupKey) int {
		return cmp.Or(cmp.Compare(a.source, b.source), cmp.Compare(a.console, b.console),
			cmp.Compare(c.groups[b].Count, c.groups[a].Count), cmp.Compare(a.value, b.value))
	})
	r.Groups = make([]Group, len(keys))
	for i, k := range keys {
		r.Groups[i] = *c.groups[k]
	}
	return r
}

// days is the number of days in a duration such as 2d or 1d12h.
var days = regexp.MustCompile(`^(\d+)d(.*)$`)

// ParseTime reads a time as people write it, in this machine's time zone:
// a duration back from now ("90m", "2d"), a time of the last 24 hours
// ("14:05"), a day or a day and time ("2026-01-02 14:05"), or RFC 3339. A
// day alone is its start, or its end with end.
func ParseTime(s string, now time.Time, end bool) (time.Time, error) {
	s = strings.TrimSpace(s)
	back, rest := time.Duration(0), s
	if m := days.FindStringSubmatch(s); m != nil {
		n, err := strconv.Atoi(m[1])
		if err == nil && n <= 10*366 {
			back, rest = time.Duration(n)*24*time.Hour, m[2]
			if rest == "" {
				rest = "0s"
			}
		}
	}
	if d, err := time.ParseDuration(rest); err == nil && d >= 0 && !strings.HasPrefix(rest, "-") {
		return now.Add(-back - d), nil
	}
	for _, layout := range []string{"15:04", "15:04:05"} {
		if t, err := time.ParseInLocation(layout, s, now.Location()); err == nil {
			at := time.Date(now.Year(), now.Month(), now.Day(), t.Hour(), t.Minute(), t.Second(), t.Nanosecond(), now.Location())
			if at.After(now) {
				at = at.AddDate(0, 0, -1)
			}
			return at, nil
		}
	}
	if t, err := time.ParseInLocation("2006-01-02", s, now.Location()); err == nil {
		if end {
			t = t.AddDate(0, 0, 1).Add(-time.Nanosecond)
		}
		return t, nil
	}
	for _, layout := range []string{"2006-01-02 15:04", "2006-01-02T15:04", "2006-01-02 15:04:05", "2006-01-02T15:04:05", time.RFC3339} {
		if t, err := time.ParseInLocation(layout, s, now.Location()); err == nil {
			return t, nil
		}
	}
	return time.Time{}, fmt.Errorf("%q is not a time: give how long ago, such as 90m, 8h or 2d, a time such as 14:05, or a day and time such as 2026-01-02 14:05", s)
}
