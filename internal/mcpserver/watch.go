package mcpserver

import (
	"context"
	"fmt"
	"regexp"
	"slices"
	"sync"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/lyx10101010/embedded-benchhub/internal/api"
	"github.com/lyx10101010/embedded-benchhub/internal/audit"
	"github.com/lyx10101010/embedded-benchhub/internal/auth"
	"github.com/lyx10101010/embedded-benchhub/internal/target"
)

// Limits of watch. A client that waits so long either moves the call to
// the background, as Claude Code does after two minutes, or gives up on it;
// then get_log still has everything.
const (
	watchMinutes    = 60
	maxWatchMinutes = 12 * 60
	// maxWatches is how many one caller may have at a time.
	maxWatches = 8
)

var (
	// crashTail is how long a watch goes on after a crash, for the
	// registers and the backtrace that follow it.
	crashTail = 2 * time.Second
	// watchCheck is how often a watch looks whether its boards still exist.
	watchCheck = time.Second
)

type watchIn struct {
	Target    string   `json:"target,omitempty" jsonschema:"board name, or hub/board for a board of another hub; may be omitted when this hub has only one board"`
	Console   string   `json:"console,omitempty" jsonschema:"only this console; left out, all of them"`
	With      []string `json:"with,omitempty" jsonschema:"more boards of the same hub, each board or board:console"`
	Pattern   string   `json:"pattern,omitempty" jsonschema:"regular expression for an output line to wait for; left out, only crashes count"`
	Minutes   float64  `json:"minutes,omitempty" jsonschema:"how long at most (default 60, max 720)"`
	KeepGoing bool     `json:"keep_going,omitempty" jsonschema:"do not stop at the first match or crash; count them until the time is up"`
}

// watchCount counts the running watches of each caller.
type watchCount struct {
	mu sync.Mutex
	n  map[string]int
}

func (c *watchCount) enter(who auth.Principal) (leave func(), err error) {
	key := string(who.Kind) + ":" + who.ID + "@" + who.OriginID
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.n[key] >= maxWatches {
		return nil, fmt.Errorf("%d of your watches are running already; one watch can cover several boards (with)", maxWatches)
	}
	if c.n == nil {
		c.n = make(map[string]int)
	}
	c.n[key]++
	return func() {
		c.mu.Lock()
		defer c.mu.Unlock()
		if c.n[key]--; c.n[key] == 0 {
			delete(c.n, key)
		}
	}, nil
}

// endWithRequest ends a watch, here or on the hub it was sent on to, when
// its HTTP request does. The SDK lets a call run on after its client went
// away, which is right for one that changes a board and soon over, but a
// watch would go on for hours and count against the caller.
func endWithRequest(next mcp.MethodHandler) mcp.MethodHandler {
	return func(ctx context.Context, method string, req mcp.Request) (mcp.Result, error) {
		call, ok := req.(*mcp.CallToolRequest)
		if !ok || call.Params == nil || call.Params.Name != "watch" || call.Extra == nil || call.Extra.TokenInfo == nil {
			return next(ctx, method, req)
		}
		if r, ok := call.Extra.TokenInfo.Extra[requestKey].(context.Context); ok {
			var cancel context.CancelFunc
			ctx, cancel = context.WithCancel(ctx)
			defer cancel()
			defer context.AfterFunc(r, cancel)()
		}
		return next(ctx, method, req)
	}
}

func (t *tools) watch(ctx context.Context, req *mcp.CallToolRequest, in watchIn) (*mcp.CallToolResult, any, error) {
	who, err := principalFrom(req)
	if err != nil {
		return nil, nil, err
	}
	// Taken before anything is looked up, so no change goes unnoticed.
	var changed <-chan struct{}
	if t.opts.Auth != nil {
		changed = t.opts.Auth.Changed()
	}
	tg, err := t.lookup(who.Actor, in.Target)
	if err != nil {
		return nil, nil, toolErr(err, "")
	}
	if in.Minutes == 0 {
		in.Minutes = watchMinutes
	}
	if in.Minutes < 0 || in.Minutes > maxWatchMinutes {
		return nil, nil, badArgs("minutes must be more than 0 and at most %d", maxWatchMinutes)
	}
	pattern, err := api.LogPattern(in.Pattern)
	if err != nil {
		return nil, nil, toolErr(err, "")
	}
	sources, boards, err := t.logSources(who.Actor, tg, in.Console, in.With)
	if err != nil {
		return nil, nil, toolErr(err, "")
	}
	crashes := false
	timelines := make([]*target.EventLog, len(boards))
	for i, b := range boards {
		if !b.Connected() {
			return nil, nil, toolErr(fmt.Errorf("%s: %w", sources[i].Board, target.ErrDisconnected), "")
		}
		crashes = crashes || tellsCrashes(b, sources[i].Consoles)
		timelines[i] = b.Events()
		// The board may be another one later, as a changed setting rebuilds
		// it, or none any more (watchable).
		sources[i].Allow = func(e audit.Entry) bool { return boards[i] != nil && api.MayReadEntry(boards[i], who.Actor)(e) }
	}
	if pattern == nil && !crashes {
		return nil, nil, badArgs("crashes are recognised on serial and RTT consoles only; pass a pattern")
	}
	leave, err := t.opts.watches.enter(who)
	if err != nil {
		return nil, nil, toolErr(err, "")
	}
	defer leave()

	w := audit.Search{Pattern: pattern}.Watch(!in.KeepGoing, sources...)
	long := time.Duration(in.Minutes * float64(time.Minute))
	what := "a crash"
	if in.Pattern != "" {
		what += " or a line with " + in.Pattern
	}
	// People see on the board's timeline who counts on it staying as it is.
	tell := func(format string, a ...any) {
		for _, l := range timelines {
			l.Add(target.Event{Kind: "watch", Actor: &who.Actor, Detail: fmt.Sprintf(format, a...)})
		}
	}
	tell("watching for %s, for up to %s", what, long.Round(time.Second))
	start, end := time.Now(), time.NewTimer(long)
	defer end.Stop()
	check := time.NewTicker(watchCheck)
	defer check.Stop()
	var (
		why   string
		crash *audit.Line
		tail  <-chan time.Time
	)
	for why == "" {
		select {
		case <-ctx.Done():
			// Nobody waits for the answer any more.
			w.Close()
			tell("stopped watching")
			return nil, nil, toolErr(ctx.Err(), "")
		case <-w.More():
			matched, c := w.Take()
			switch {
			case in.KeepGoing || crash != nil:
			case c != nil:
				crash, tail = c, time.After(crashTail)
			case matched:
				why = "a line matched"
			}
		case <-tail:
			why = place(crash.Board, crash.Console) + " crashed"
		case <-end.C:
			why = "the time is up"
			if crash != nil {
				why = place(crash.Board, crash.Console) + " crashed"
			}
		case <-changed:
			changed = t.opts.Auth.Changed()
			if _, ok := t.opts.Auth.Current(who); !ok {
				w.Close()
				tell("stopped watching")
				return nil, nil, toolErr(fmt.Errorf("%w: you were removed, or your token was replaced", target.ErrForbidden), "")
			}
			why = t.watchable(who.Actor, sources, boards)
		case <-check.C:
			why = t.watchable(who.Actor, sources, boards)
		}
	}
	r := api.LogReport{Report: w.Close(), Warnings: api.LogWarnings(sources)}
	tell("stopped watching: %s", why)
	out := fmt.Sprintf("%s, after %s\n", why, time.Since(start).Round(time.Second)) + reportHead(r, sources, true)
	if pattern != nil {
		out += watchLines(r)
	}
	if crash != nil {
		out += t.crashOutput(ctx, sources, crash)
	}
	return text(out), nil, nil
}

// tellsCrashes tells whether benchhub recognises crashes on one of b's
// consoles in names, or on any when names is empty.
func tellsCrashes(b *target.Target, names []string) bool {
	return slices.ContainsFunc(b.Status().Consoles, func(c target.ConsoleInfo) bool {
		return c.Driver != "ssh" && (len(names) == 0 || slices.Contains(names, c.Name))
	})
}

// watchable says why sources cannot be watched any longer, "" when they
// can. A board whose settings were saved is another target then, which
// takes its place in boards; one that a may not watch any longer leaves nil
// there, so that nothing it still printed is told.
func (t *tools) watchable(a target.Actor, sources []audit.Source, boards []*target.Target) string {
	for i, b := range boards {
		s := sources[i]
		gone := s.Board + " is gone: it was removed or renamed, or you may not watch it any longer"
		select {
		case <-b.Done():
			now, err := t.lookup(a, b.Name)
			if err != nil || t.opts.LogFor(b.Name) != s.Log {
				boards[i] = nil
				return gone
			}
			boards[i], b = now, now
		default:
		}
		if b.MayRead(a, "") != nil {
			boards[i] = nil
			return gone
		}
		for _, c := range s.Consoles {
			if _, err := b.Console(c); err != nil {
				return s.Board + " has no console " + c + " any longer"
			}
			if b.MayRead(a, c) != nil {
				boards[i] = nil
				return gone
			}
		}
	}
	return ""
}

// watchLines are the matching lines of a watch: all of them when they are
// few, else how many of each and the newest.
func watchLines(r api.LogReport) string {
	const few = 5
	switch {
	case r.Total == 0:
		return "no matching lines\n"
	case r.Total <= few:
		lines, _ := linesText(r, logBytes(0))
		return counted(r.Total, "matching line", "matching lines") + ":\n" + lines
	}
	newest := r
	newest.Lines = r.Lines[len(r.Lines)-few:]
	lines, _ := linesText(newest, logBytes(0))
	return fmt.Sprintf("%d matching lines:\n%sthe newest:\n%s", r.Total, countText(r), lines)
}

// everyLine matches output, but not what was typed or done.
var everyLine = regexp.MustCompile("")

// crashOutput is what the console printed around a crash.
func (t *tools) crashOutput(ctx context.Context, sources []audit.Source, crash *audit.Line) string {
	i := slices.IndexFunc(sources, func(s audit.Source) bool { return s.Board == crash.Board })
	if i < 0 {
		return ""
	}
	s := sources[i]
	s.Consoles = []string{crash.Console}
	r, err := audit.Search{Since: crash.Time.Add(-time.Second), Until: time.Now(), Pattern: everyLine, Limit: 60}.Run(ctx, s)
	if err != nil || r.Total == 0 {
		return ""
	}
	lines, _ := linesText(api.LogReport{Report: r}, logBytes(0))
	return "output around the crash:\n" + lines
}
