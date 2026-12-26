package api

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"net/http"
	"regexp"
	"slices"
	"strings"
	"time"

	"github.com/lyx10101010/embedded-benchhub/internal/audit"
	"github.com/lyx10101010/embedded-benchhub/internal/target"
)

// LogSearch is what a caller asks of the session logs, as text: the same
// over REST and in an agent's get_log.
type LogSearch struct {
	// Day, YYYY-MM-DD, is the same as Since and Until of that day.
	Day string
	// Since and Until are times as audit.ParseTime reads them. Left out,
	// they mean the start of the day and now.
	Since, Until string
	// Pattern is a regular expression for output lines.
	Pattern    string
	SkipOutput bool
	Limit      int
}

// Parse checks the search and turns it into one the log understands.
func (q LogSearch) Parse(now time.Time) (audit.Search, error) {
	out := audit.Search{Until: now, SkipOutput: q.SkipOutput, Limit: q.Limit}
	since, until := q.Since, q.Until
	if q.Day != "" {
		if since != "" || until != "" {
			return out, errors.New("give day, or since and until, not both")
		}
		if _, err := time.Parse("2006-01-02", q.Day); err != nil {
			return out, fmt.Errorf("day must be YYYY-MM-DD: %w", err)
		}
		since, until = q.Day, q.Day
	}
	var err error
	if until != "" {
		if out.Until, err = audit.ParseTime(until, now, true); err != nil {
			return out, fmt.Errorf("until: %w", err)
		}
	}
	if since != "" {
		if out.Since, err = audit.ParseTime(since, now, false); err != nil {
			return out, fmt.Errorf("since: %w", err)
		}
	} else {
		y, m, d := out.Until.Date()
		out.Since = time.Date(y, m, d, 0, 0, 0, 0, out.Until.Location())
	}
	if out.Until.Before(out.Since) {
		return out, fmt.Errorf("since (%s) is after until (%s)", out.Since.Format(time.DateTime), out.Until.Format(time.DateTime))
	}
	if out.Until.Sub(out.Since) > audit.MaxDays*24*time.Hour {
		return out, fmt.Errorf("a search spans at most %d days", audit.MaxDays)
	}
	out.Pattern, err = LogPattern(q.Pattern)
	return out, err
}

// LogPattern compiles a pattern for output lines; nil when it is empty.
func LogPattern(pattern string) (*regexp.Regexp, error) {
	if pattern == "" {
		return nil, nil
	}
	re, err := regexp.Compile(pattern)
	if err != nil {
		return nil, fmt.Errorf("pattern: %w", err)
	}
	return re, nil
}

// LogBoards finds the session logs of the boards a caller names.
type LogBoards struct {
	Caller target.Actor
	// Lookup finds a board among those the caller may see, by the name the
	// caller uses.
	Lookup func(name string) (*target.Target, error)
	LogFor func(board string) *audit.Log
	// Name is a board's name as the caller knows it; nil leaves it as it is.
	Name func(board string) string
}

// Sources are the logs of t, or of one console of it, and of the boards in
// with, each "board" or "board:console", as the caller may read them, and
// with each its board.
func (b LogBoards) Sources(t *target.Target, console string, with []string) ([]audit.Source, []*target.Target, error) {
	var (
		out    []audit.Source
		boards []*target.Target
	)
	add := func(t *target.Target, console string) error {
		if console != "" {
			if _, err := t.Console(console); err != nil {
				return err
			}
		}
		if err := t.MayRead(b.Caller, console); err != nil {
			return err
		}
		name := t.Name
		if b.Name != nil {
			name = b.Name(name)
		}
		if i := slices.IndexFunc(out, func(s audit.Source) bool { return s.Board == name }); i >= 0 {
			// Two consoles of one board are one source, so its own events
			// count once. No consoles means all of them.
			switch {
			case console == "":
				out[i].Consoles = nil
			case len(out[i].Consoles) > 0 && !slices.Contains(out[i].Consoles, console):
				out[i].Consoles = append(out[i].Consoles, console)
			}
			return nil
		}
		var l *audit.Log
		if b.LogFor != nil {
			l = b.LogFor(t.Name)
		}
		if l == nil {
			return fmt.Errorf("%s has no session log", name)
		}
		s := audit.Source{Board: name, Log: l, Allow: MayReadEntry(t, b.Caller)}
		if console != "" {
			s.Consoles = []string{console}
		}
		out, boards = append(out, s), append(boards, t)
		return nil
	}
	if err := add(t, console); err != nil {
		return nil, nil, err
	}
	for _, w := range with {
		board, console, _ := strings.Cut(w, ":")
		if board == "" {
			return nil, nil, fmt.Errorf("with: %q is not a board or board:console", w)
		}
		t, err := b.Lookup(board)
		if err == nil {
			err = add(t, console)
		}
		if err != nil {
			return nil, nil, fmt.Errorf("with: %w", err)
		}
	}
	return out, boards, nil
}

// LogReport is a search's answer.
type LogReport struct {
	audit.Report
	// Warnings tell why entries may be missing from the logs.
	Warnings []string `json:"warnings,omitempty"`
}

// SearchLogs runs q over sources.
func SearchLogs(ctx context.Context, q audit.Search, sources []audit.Source) (LogReport, error) {
	r, err := q.Run(ctx, sources...)
	if err != nil {
		return LogReport{}, err
	}
	return LogReport{Report: r, Warnings: LogWarnings(sources)}, nil
}

// LogWarnings says of each log that is not being written that entries are
// missing: without it they pass for a silent board.
func LogWarnings(sources []audit.Source) []string {
	var out []string
	for _, s := range sources {
		if err := s.Log.Err(); err != nil {
			out = append(out, fmt.Sprintf("the session log of %s is not being written, so entries are missing: %v", s.Board, err))
		}
	}
	return out
}

// MayReadEntry tells which entries of t's session log a may read.
func MayReadEntry(t *target.Target, a target.Actor) func(audit.Entry) bool {
	return func(e audit.Entry) bool {
		return t.MayRead(a, e.Console) == nil &&
			t.MaySee(a, target.Event{Kind: e.Kind, Console: e.Console, Resources: e.Resources})
	}
}

// OtherHub refuses a board in with that is not on the same hub as first:
// two PCs' clocks differ, so their logs do not merge into one timeline.
func OtherHub(name, first string) error {
	return fmt.Errorf("with: %s is not on the same hub as %s; ask each hub on its own, their clocks differ", name, first)
}

// searchLog answers a log request that asks for more than a day's entries
// with a LogReport.
func (s *Server) searchLog(w http.ResponseWriter, r *http.Request, t *target.Target, limit int) {
	q := r.URL.Query()
	search, err := LogSearch{Day: q.Get("day"), Since: q.Get("since"), Until: q.Get("until"), Pattern: q.Get("pattern"),
		SkipOutput: q.Get("skip_output") == "1" || q.Get("skip_output") == "true", Limit: limit}.Parse(time.Now())
	if err != nil {
		writeErr(w, err)
		return
	}
	served := servedHub(r.Context())
	for _, name := range q["with"] {
		// A caller of another hub names this hub's boards hub/board, as in
		// the path. A bare name is a board of their own hub.
		hub, _, ok := SplitName(name, cmp.Or(served, s.meshSelf()))
		if !ok || hub != "" || served != "" && !strings.Contains(name, "/") {
			writeErr(w, OtherHub(name, qualify(r.Context(), t.Name)))
			return
		}
	}
	sources, _, err := LogBoards{Caller: actor(r), LogFor: s.LogFor,
		Name: func(board string) string { return qualify(r.Context(), board) },
		Lookup: func(name string) (*target.Target, error) {
			if _, board, ok := strings.Cut(name, "/"); ok {
				name = board
			}
			t, err := s.Registry.GetFor(actor(r), name)
			if err != nil && served != "" {
				err = unknownTarget{qualify(r.Context(), name)}
			}
			if err != nil {
				return nil, notFound{err}
			}
			return t, nil
		}}.Sources(t, q.Get("console"), q["with"])
	if err != nil {
		writeErr(w, err)
		return
	}
	report, err := SearchLogs(r.Context(), search, sources)
	if err != nil {
		writeErr(w, err)
		return
	}
	writeJSON(w, http.StatusOK, report)
}
