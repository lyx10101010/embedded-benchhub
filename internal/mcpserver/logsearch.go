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
	sources, err := t.logSources(a, tg, in.Console, in.With)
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
// may read them.
func (t *tools) logSources(a target.Actor, tg *target.Target, console string, with []string) ([]audit.Source, error) {
	bare := make([]string, len(with))
	for i, name := range with {
		// forward has refused boards of other hubs when target names one;
		// without a target it had nothing to compare with.
		hub, board, ok := api.SplitName(name, t.self())
		if !ok || hub != "" {
			return nil, api.OtherHub(name, t.qualify(tg.Name))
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

// reportText prints a report in at most maxBytes of lines, newest kept:
// the counts, or the lines when count is false. timeline says that the
// lines hold every event already.
func reportText(r api.LogReport, sources []audit.Source, count, timeline bool, maxBytes int) string {
	stamp := "15:04:05.000"
	if y, m, d := r.From.Local().Date(); !time.Date(y, m, d+1, 0, 0, 0, 0, time.Local).After(r.To) {
		stamp = "01-02 " + stamp
	}
	at := func(t time.Time) string { return t.Local().Format(stamp) }
	place := func(board, console string) string {
		if console != "" {
			return board + ":" + console
		}
		return board
	}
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
		r.From.Local().Format("2006-01-02 15:04:05"), r.To.Local().Format("2006-01-02 15:04:05"), r.To.Local().Format("-07:00"))
	for _, s := range r.Silent {
		fmt.Fprintf(&b, "no output at all from %s in this time\n", s)
	}
	if len(r.Events) > 0 && (count || !timeline) {
		b.WriteString("ports, connections, power and flashing:")
		if n := r.EventTotal - len(r.Events); n > 0 {
			fmt.Fprintf(&b, " (%d earlier ones left out)", n)
		}
		b.WriteByte('\n')
		for _, e := range r.Events {
			fmt.Fprintf(&b, "  %s %s %s\n", at(e.Time), place(e.Board, e.Console), eventText(e))
		}
	}
	what := "matching lines"
	if timeline {
		what = "entries"
	}
	if r.Total == 0 {
		return b.String() + "no " + what
	}
	fmt.Fprintf(&b, "%d %s", r.Total, what)
	if count {
		b.WriteString(":\n")
		b.WriteString(countText(r, place, at))
		return b.String()
	}
	width := 0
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
	if n := r.Total - len(lines); n > 0 {
		fmt.Fprintf(&b, ", the newest %d follow; narrow the pattern or the time, pass count, or raise limit or max_bytes for the rest", len(lines))
	}
	b.WriteString(":\n")
	b.WriteString(strings.Join(lines, ""))
	return b.String()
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
func countText(r api.LogReport, place func(board, console string) string, at func(time.Time) string) string {
	wide, value, digits := 0, 0, 0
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
