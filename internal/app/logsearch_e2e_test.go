//go:build !windows

package app

import (
	"net/http"
	"net/url"
	"regexp"
	"strings"
	"testing"

	"github.com/lyx10101010/embedded-benchhub/internal/config"
	"github.com/lyx10101010/embedded-benchhub/internal/fakedev"
	"github.com/lyx10101010/embedded-benchhub/internal/target"
)

// printed puts text in the session log of board's uart0 as if the board had
// printed it.
func (b *bench) printed(board, text string) {
	b.app.LogFor(board).RX("uart0")([]byte(text))
}

// matches fails unless out matches all of patterns.
func matches(t *testing.T, out string, patterns ...string) {
	t.Helper()
	for _, p := range patterns {
		if !regexp.MustCompile(p).MatchString(out) {
			t.Errorf("no match for %s in\n%s", p, out)
		}
	}
}

// An agent that tested a radio link for hours asks how many were sent and
// how many arrived, on two boards, and sees that one of them was unplugged.
func TestAgentSearchesTheLogsOfTwoBoards(t *testing.T) {
	b := newDisconnectedBench(t, withBoard2("operate"))
	cs := b.mcp(agentSecret)
	for range 3 {
		b.printed("board-01", "\x1b[32m@EVT tx ok\x1b[0m\r\nnoise\r\n")
		b.printed("board-02", "@EVT rx ok\r\n")
	}
	b.printed("board-01", "@EVT join false\r\n")
	tg, _ := b.app.Registry.Get("board-02")
	tg.Events().Add(target.Event{Kind: "port", Console: "uart0", Detail: "port closed: unplugged"})

	args := map[string]any{"target": "board-01", "with": []string{"board-02:uart0"}, "since": "5m", "pattern": `@EVT (\w+)`, "count": true}
	out, isErr := call(t, cs, "get_log", args)
	if isErr || strings.Contains(out, "noise") {
		t.Fatalf("count: %v %s", isErr, out)
	}
	matches(t, out, `^board-01, board-02:uart0, 20\d\d-\S+ \S+ to 20\d\d-\S+ \S+ \(hub time, UTC[+-]\d\d:\d\d\)\n`,
		`\n  \S+ \S*\s?board-02:uart0 port closed: unplugged\n`, `\n7 matching lines:\n`,
		`\nboard-01:uart0  tx    3  first \S+.*  last \S+`, `\nboard-01:uart0  join  1 `, `\nboard-02:uart0  rx    3 `)

	// Without count, the lines themselves in the order they came.
	delete(args, "count")
	out, isErr = call(t, cs, "get_log", args)
	if isErr || strings.Contains(out, "\x1b") {
		t.Fatalf("lines: %v %s", isErr, out)
	}
	matches(t, out, `(?s)board-01:uart0 @EVT tx ok\n.*board-02:uart0 @EVT rx ok\n.*board-01:uart0 @EVT join false\n$`)

	// The oldest are left out, and the reply says so.
	args["limit"] = 2
	out, _ = call(t, cs, "get_log", args)
	matches(t, out, `7 matching lines, the newest 2 follow; narrow`)
	if n := strings.Count(out, "@EVT"); n != 2 {
		t.Fatalf("%d lines with limit 2:\n%s", n, out)
	}
	args["limit"], args["max_bytes"] = 0, 60
	if out, _ = call(t, cs, "get_log", args); strings.Count(out, "@EVT") != 1 {
		t.Fatalf("max_bytes 60:\n%s", out)
	}

	// A time alone is the whole timeline, events and keys included.
	out, isErr = call(t, cs, "get_log", map[string]any{"target": "board-02", "since": "5m"})
	if isErr {
		t.Fatal(out)
	}
	matches(t, out, `\n4 entries:\n`, `board-02:uart0 \[port closed: unplugged\]`)

	// Nothing found, and why that says little.
	out, isErr = call(t, cs, "get_log", map[string]any{"target": "board-01", "with": []string{"board-02"}, "since": "5m", "until": "4m", "pattern": "@EVT"})
	if isErr {
		t.Fatal(out)
	}
	matches(t, out, `no output at all from board-01 in this time\nno output at all from board-02 in this time\nno matching lines$`)

	// Without the new arguments the reply is what it was.
	out, isErr = call(t, cs, "get_log", map[string]any{"target": "board-01", "limit": 1})
	if isErr || !regexp.MustCompile(`^\d\d:\d\d:\d\d\.\d{3} rx +@EVT join false\r?\n$`).MatchString(out) {
		t.Fatalf("a plain read: %v %q", isErr, out)
	}
}

func TestLogSearchArguments(t *testing.T) {
	b := newDisconnectedBench(t, withBoard2("operate"))
	cs := b.mcp(agentSecret)
	for _, c := range []struct {
		args map[string]any
		want string
	}{
		{map[string]any{"pattern": "("}, "[bad_request] pattern: "},
		{map[string]any{"since": "yesterday"}, `[bad_request] since: "yesterday" is not a time`},
		{map[string]any{"since": "40d"}, "[bad_request] a search spans at most 31 days"},
		{map[string]any{"since": "1h", "until": "2h"}, "[bad_request] since ("},
		{map[string]any{"since": "1h", "day": "2026-01-02"}, "[bad_request] give day, or since and until, not both"},
		{map[string]any{"since": "1h", "console": "uart9"}, "[not_found] "},
		{map[string]any{"with": []string{"board-02:uart9"}}, "[not_found] with: "},
		{map[string]any{"with": []string{"board-03"}}, "[not_found] with: "},
		{map[string]any{"with": []string{":uart0"}}, "[bad_request] with: "},
	} {
		c.args["target"] = "board-01"
		if out, isErr := call(t, cs, "get_log", c.args); !isErr || !strings.HasPrefix(out, c.want) {
			t.Errorf("%v: %v %s", c.args, isErr, out)
		}
	}
}

// A board an agent may not see is not in the reply, and asking for it reads
// like asking for one that does not exist.
func TestLogSearchKeepsToWhatTheCallerMaySee(t *testing.T) {
	b := newDisconnectedBench(t, withBoard2("none"))
	cs := b.mcp(agentSecret)
	b.printed("board-02", "secret\n")
	hidden, isErr := call(t, cs, "get_log", map[string]any{"target": "board-01", "with": []string{"board-02"}, "since": "5m"})
	missing, _ := call(t, cs, "get_log", map[string]any{"target": "board-01", "with": []string{"board-99"}, "since": "5m"})
	if !isErr || strings.ReplaceAll(hidden, "board-02", "board-99") != missing {
		t.Fatalf("hidden: %s\nmissing: %s", hidden, missing)
	}
	path := "/api/v1/targets/board-01/log?since=5m&with=board-02"
	if code, raw := b.raw("GET", path, agentSecret); code != http.StatusNotFound || strings.Contains(raw, "secret") {
		t.Fatalf("REST: %d %s", code, raw)
	}
	if code, raw := b.raw("GET", path, humanSecret); code != http.StatusOK || !strings.Contains(raw, "secret") {
		t.Fatalf("REST as the owner: %d %s", code, raw)
	}
}

func TestLogSearchOverREST(t *testing.T) {
	b := newDisconnectedBench(t, withBoard2("view"))
	b.printed("board-01", "tx 1\r\n")
	b.printed("board-02", "rx 1\r\n")
	q := url.Values{"since": {"5m"}, "with": {"board-02:uart0"}, "pattern": {`^([tr]x) \d`}}
	code, body := b.rest("GET", "/api/v1/targets/board-01/log?"+q.Encode(), agentSecret, nil)
	lines, _ := body["lines"].([]any)
	groups, _ := body["groups"].([]any)
	if code != http.StatusOK || body["total"] != 2.0 || len(lines) != 2 || len(groups) != 2 {
		t.Fatalf("%d %v", code, body)
	}
	if l, _ := lines[1].(map[string]any); l["board"] != "board-02" || l["console"] != "uart0" || l["text"] != "rx 1" {
		t.Fatalf("the second line: %v", l)
	}
	if code, body := b.rest("GET", "/api/v1/targets/board-01/log?pattern=(", agentSecret, nil); code != http.StatusBadRequest {
		t.Fatalf("a bad pattern: %d %v", code, body)
	}
}

// The boards of another hub are searched there. All must be on the same
// hub: a bare name is a board of the caller's own.
func TestLogSearchOnAnotherHub(t *testing.T) {
	both := func(cfg *config.Config, dev *fakedev.Device) {
		withBoard2("operate")(cfg, dev)
		cfg.Targets[1].Share = &config.Share{Others: "manage"}
	}
	mb := newMeshBenches(t, line3, map[string]func(*config.Config, *fakedev.Device){"lab-a": both, "lab-c": both})
	a, c := mb.hub("lab-a"), mb.hub("lab-c")
	a.printed("board-02", "here\n")
	c.printed("board-01", "there 1\n")
	c.printed("board-02", "there 2\n")
	cs := a.mcp(agentSecret)
	out, isErr := call(t, cs, "get_log", map[string]any{"target": "lab-c/board-01", "with": []string{"lab-c/board-02:uart0"}, "since": "5m", "pattern": "here"})
	if isErr || strings.Contains(out, " here") {
		t.Fatalf("%v %s", isErr, out)
	}
	matches(t, out, `^lab-c/board-01, lab-c/board-02:uart0, `, `\S+ +lab-c/board-01:uart0 there 1\n`, `\S+ +lab-c/board-02:uart0 there 2\n`)
	for name, args := range map[string]map[string]any{
		"own board with theirs": {"target": "lab-c/board-01", "with": []string{"board-02"}},
		"theirs with own":       {"target": "board-01", "with": []string{"lab-c/board-02"}},
	} {
		if out, isErr := call(t, cs, "get_log", args); !isErr || !strings.HasPrefix(out, "[bad_request] with: ") || !strings.Contains(out, "not on the same hub") {
			t.Errorf("%s: %v %s", name, isErr, out)
		}
	}
	// This hub's own name is as good as none.
	if out, isErr := call(t, cs, "get_log", map[string]any{"target": "board-01", "with": []string{"lab-a/board-02"}, "pattern": "here"}); isErr || !strings.Contains(out, "board-02:uart0 here") {
		t.Errorf("own hub's name: %v %s", isErr, out)
	}

	const path = "/api/v1/targets/lab-c%2Fboard-01/log?pattern=here&with="
	if code, raw := a.raw("GET", path+"lab-c%2Fboard-02", agentSecret); code != http.StatusOK || !strings.Contains(raw, `"board":"lab-c/board-02"`) || !strings.Contains(raw, "there 2") {
		t.Errorf("REST: %d %s", code, raw)
	}
	if code, raw := a.raw("GET", path+"board-02", agentSecret); code != http.StatusBadRequest {
		t.Errorf("REST with a bare name: %d %s", code, raw)
	}
}
