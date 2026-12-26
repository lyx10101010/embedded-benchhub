package mcpserver

import (
	"context"
	"encoding/json"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/lyx10101010/embedded-benchhub/internal/api"
	"github.com/lyx10101010/embedded-benchhub/internal/audit"
	"github.com/lyx10101010/embedded-benchhub/internal/target"
)

// searchLog is get_log with any of the arguments of a search.
func (t *tools) searchLog(ctx context.Context, a target.Actor, tg *target.Target, in logIn) (*mcp.CallToolResult, any, error) {
	q, err := api.LogSearch{Day: in.Day, Since: in.Since, Until: in.Until, Pattern: in.Pattern, SkipOutput: in.SkipOutput, Limit: in.Limit}.Parse(time.Now())
	if err != nil {
		return nil, nil, toolErr(err, "")
	}
	sources, _, err := t.logSources(a, tg, in.Console, in.With)
	if err != nil {
		return nil, nil, toolErr(err, "")
	}
	r, err := api.SearchLogs(ctx, q, sources)
	if err != nil {
		return nil, nil, toolErr(err, "")
	}
	return text(reportText(r, sources, in.Count, q.Pattern == nil, logBytes(in.MaxBytes))), nil, nil
}

// logSources are the logs of tg and of the boards in with, as a names and
// may read them, and the boards.
func (t *tools) logSources(a target.Actor, tg *target.Target, console string, with []string) ([]audit.Source, []*target.Target, error) {
	bare := make([]string, len(with))
	for i, name := range with {
		// forward has refused boards of other hubs when target names one;
		// without a target it had nothing to compare with.
		hub, board, ok := api.SplitName(name, t.self())
		if !ok || hub != "" {
			return nil, nil, api.OtherHub(name, t.qualify(tg.Name))
		}
		bare[i] = board
	}
	return api.LogBoards{Caller: a, LogFor: t.opts.LogFor, Name: t.qualify,
		Lookup: func(name string) (*target.Target, error) { return t.lookup(a, name) }}.Sources(tg, console, bare)
}

// withArg rewrites the boards in a call's with argument to bare names, for
// the hub that owns them. It fails when one is on another hub than first.
func withArg(args map[string]json.RawMessage, hub, self, first string) error {
	var with []string
	if json.Unmarshal(args["with"], &with) != nil {
		return nil // left out, or no list of names: the tool deals with it
	}
	for i, name := range with {
		on, board, ok := api.SplitName(name, self)
		if !ok || on != hub {
			return api.OtherHub(name, first)
		}
		with[i] = board
	}
	raw, err := json.Marshal(with)
	if err == nil {
		args["with"] = raw
	}
	return err
}

// reportText prints a search's report in at most maxBytes of lines, newest
// kept: the counts, or the lines when count is false. timeline says that
// the lines are everything there was, events too.
func reportText(r api.LogReport, sources []audit.Source, count, timeline bool, maxBytes int) string {
	var b strings.Builder
	b.WriteString(reportHead(r, sources, count || !timeline))
	one, many := "matching line", "matching lines"
	if timeline {
		one, many = "entry", "entries"
	}
	if r.Total == 0 {
		return b.String() + "no " + many
	}
	b.WriteString(counted(r.Total, one, many))
	if count {
		return b.String() + ":\n" + countText(r)
	}
	lines, n := linesText(r, maxBytes)
	if n < r.Total {
		fmt.Fprintf(&b, ", the newest %d follow; narrow the pattern or the time, pass count, or raise limit or max_bytes for the rest", n)
	}
	return b.String() + ":\n" + lines
}

// reportHead is what a report is about, the boards that were silent and,
// with events, crashes and what interrupted the output.
func reportHead(r api.LogReport, sources []audit.Source, events bool) string {
	var b strings.Builder
	for _, w := range r.Warnings {
		fmt.Fprintf(&b, "warning: %s\n", w)
	}
	names := make([]string, 0, len(sources))
	for _, s := range sources {
		if len(s.Consoles) == 0 {
			names = append(names, s.Board)
		}
		for _, c := range s.Consoles {
			names = append(names, place(s.Board, c))
		}
	}
	fmt.Fprintf(&b, "%s, %s to %s (hub time, UTC%s)\n", strings.Join(names, ", "),
		r.From.Local().Format(time.DateTime), r.To.Local().Format(time.DateTime), r.To.Local().Format("-07:00"))
	for _, s := range r.Silent {
		fmt.Fprintf(&b, "no output at all from %s in this time\n", s)
	}
	if !events {
		return b.String()
	}
	at := stampOf(r)
	list := func(title string, total int, lines []audit.Line, text func(audit.Line) string) {
		if total == 0 {
			return
		}
		b.WriteString(title)
		if n := total - len(lines); n > 0 {
			fmt.Fprintf(&b, " (%d earlier ones left out)", n)
		}
		b.WriteByte('\n')
		for _, l := range lines {
			fmt.Fprintf(&b, "  %s %s %s\n", at(l.Time), place(l.Board, l.Console), text(l))
		}
	}
	list(counted(r.CrashTotal, "crash", "crashes")+":", r.CrashTotal, r.Crashes, func(l audit.Line) string { return l.Text })
	list("ports, connections, power and flashing:", r.EventTotal, r.Events, eventText)
	return b.String()
}

// counted is "1 crash", "2 crashes".
func counted(n int, one, many string) string {
	if n == 1 {
		return "1 " + one
	}
	return fmt.Sprintf("%d %s", n, many)
}

// place is a console as the with argument names it.
func place(board, console string) string {
	if console == "" {
		return board
	}
	return board + ":" + console
}

// stampOf formats times of r: with the day when it spans several.
func stampOf(r api.LogReport) func(time.Time) string {
	stamp := "15:04:05.000"
	if y, m, d := r.From.Local().Date(); !time.Date(y, m, d+1, 0, 0, 0, 0, time.Local).After(r.To) {
		stamp = "01-02 " + stamp
	}
	return func(t time.Time) string { return t.Local().Format(stamp) }
}

// linesText prints the newest lines of r in at most maxBytes, at least one,
// and says how many.
func linesText(r api.LogReport, maxBytes int) (string, int) {
	at, width := stampOf(r), 0
	for _, l := range r.Lines {
		width = max(width, len(place(l.Board, l.Console)))
	}
	lines := make([]string, 0, len(r.Lines))
	size := 0
	for _, l := range slices.Backward(r.Lines) {
		body := l.Text
		switch {
		case l.Kind == "tx":
			body = "[tx " + l.Actor + "] " + target.Printable([]byte(body), 200)
		case l.Kind != "rx":
			body = "[" + eventText(l) + "]"
		}
		line := fmt.Sprintf("%s %-*s %s\n", at(l.Time), width, place(l.Board, l.Console), strings.TrimRight(body, "\r\n"))
		if size += len(line); size > maxBytes {
			if len(lines) == 0 {
				lines = append(lines, strings.ToValidUTF8(line[:maxBytes], "")+"… (cut)\n")
			}
			break
		}
		lines = append(lines, line)
	}
	slices.Reverse(lines)
	return strings.Join(lines, ""), len(lines)
}

// eventText is an event with its kind, unless it starts with it ("port
// closed"), and who did it.
func eventText(l audit.Line) string {
	s := l.Text
	if !strings.HasPrefix(s, l.Kind) {
		s = strings.TrimSpace(l.Kind + ": " + s)
	}
	if l.Actor != "" {
		s += ", by " + l.Actor
	}
	return s
}

// countText is a report's groups as a table.
func countText(r api.LogReport) string {
	at, wide, value, digits := stampOf(r), 0, 0, 0
	for _, g := range r.Groups {
		wide = max(wide, len(place(g.Board, g.Console)))
		value = max(value, len(g.Value))
		digits = max(digits, len(fmt.Sprint(g.Count)))
	}
	var b strings.Builder
	for _, g := range r.Groups {
		fmt.Fprintf(&b, "%-*s ", wide, place(g.Board, g.Console))
		if value > 0 {
			fmt.Fprintf(&b, " %-*s ", value, g.Value)
		}
		fmt.Fprintf(&b, " %*d  first %s  last %s\n", digits, g.Count, at(g.First), at(g.Last))
	}
	if r.Ungrouped > 0 {
		fmt.Fprintf(&b, "%d more lines have other values; make the pattern's group match fewer different texts\n", r.Ungrouped)
	}
	return b.String()
}
