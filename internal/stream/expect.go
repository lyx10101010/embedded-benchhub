package stream

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"regexp"
	"strings"
	"time"
	"unicode/utf8"
)

// ErrTimeout is returned when a pattern does not show up before the deadline.
var ErrTimeout = errors.New("timed out waiting for pattern")

// ErrBusy is returned by Exec, before it writes anything, when an earlier
// command on the console has not come back to the prompt.
var ErrBusy = errors.New("the console is not back at its prompt since an earlier command")

// ErrContinuation is returned by Exec when the shell shows its continuation
// prompt (">"): it holds an unfinished command line and would take anything
// written now as the rest of it.
var ErrContinuation = errors.New(`the shell is waiting for the rest of a command line (prompt ">")`)

// errStuck ends a wait early: see expectIdle.
var errStuck = errors.New("stuck")

// contIdle is how long the output must stay at a continuation prompt before
// Exec gives up waiting for the real one.
var contIdle = time.Second

const (
	// maxWindow bounds how much clean text a single expect keeps in memory.
	maxWindow = 256 << 10
	// keepTail is how much text survives when the window is trimmed, so a
	// match can still span the trim point.
	keepTail = 16 << 10
	// readChunk is how much is pulled from the ring per iteration.
	readChunk = 64 << 10
)

// Match describes where a pattern was found.
type Match struct {
	// Text is the matched text, with escape sequences removed.
	Text string `json:"text"`
	// Before is the clean text between the search start and the match. It
	// may be truncated at the front for very long outputs (see Truncated).
	Before string `json:"before"`
	// Start and End are the raw stream offsets of the match: [Start, End).
	Start int64 `json:"start"`
	End   int64 `json:"end"`
	// Lost counts bytes that had already left the ring when the search began.
	Lost int64 `json:"lost,omitempty"`
	// Truncated reports that the front of Before was dropped.
	Truncated bool `json:"truncated,omitempty"`
}

// Expect waits until re matches the stream output at or after offset since.
//
// Matching runs on text with escape sequences and carriage returns removed,
// and works across chunk boundaries. On timeout it returns ErrTimeout and a
// Match whose Before holds the text seen so far, which helps the caller see
// what the device printed instead. If ctx is cancelled with a cause, the
// cause is returned.
func Expect(ctx context.Context, r *Ring, since int64, re *regexp.Regexp) (Match, error) {
	return expectMatch(ctx, r, since, re.FindIndex)
}

// matcher finds a match in the clean text seen so far and returns its
// [start, end) indexes, or nil.
type matcher func(text []byte) []int

// expectMatch is Expect with an arbitrary matcher.
func expectMatch(ctx context.Context, r *Ring, since int64, match matcher) (Match, error) {
	return expectIdle(ctx, r, since, match, nil, 0)
}

// expectIdle is expectMatch that also gives up, with errStuck, when stuck
// reports true for the text seen so far and nothing more arrives for idle.
func expectIdle(ctx context.Context, r *Ring, since int64, match matcher, stuck func(text []byte) bool, idle time.Duration) (Match, error) {
	var (
		st        Stripper
		text      []byte
		offs      = make([]int64, 0, 1024)
		pos       = since
		lost      int64
		truncated bool
	)
	for {
		changed := r.Changed()
		data, next, l := r.ReadFrom(pos, readChunk)
		lost += l
		if len(data) > 0 {
			text, offs = st.Feed(data, next-int64(len(data)), text, offs)
			pos = next
			if loc := match(text); loc != nil {
				m := Match{
					Text:      string(text[loc[0]:loc[1]]),
					Before:    string(text[:loc[0]]),
					End:       pos,
					Lost:      lost,
					Truncated: truncated,
				}
				if loc[1] > loc[0] {
					m.Start = offs[loc[0]]
					m.End = offs[loc[1]-1] + 1
				} else if loc[0] < len(offs) {
					m.Start, m.End = offs[loc[0]], offs[loc[0]]
				} else {
					m.Start = pos
				}
				return m, nil
			}
			if len(text) > maxWindow {
				cut := len(text) - keepTail
				text = append(text[:0], text[cut:]...)
				offs = append(offs[:0], offs[cut:]...)
				truncated = true
			}
			if len(data) == readChunk {
				continue
			}
		}
		var idleC <-chan time.Time
		if stuck != nil && stuck(text) {
			idleC = time.After(idle)
		}
		partial := Match{Before: string(text), Start: pos, End: pos, Lost: lost, Truncated: truncated}
		select {
		case <-changed:
		case <-idleC:
			return partial, errStuck
		case <-ctx.Done():
			return partial, ctxErr(ctx)
		}
	}
}

// ctxErr maps a finished context to the error callers should see.
func ctxErr(ctx context.Context) error {
	if errors.Is(ctx.Err(), context.DeadlineExceeded) {
		return ErrTimeout
	}
	if cause := context.Cause(ctx); cause != nil {
		return cause
	}
	return ctx.Err()
}

// WriteFunc sends bytes to the device.
type WriteFunc func(p []byte) error

// ExpectSend waits for re after offset since and sends reply as soon as it
// matches, without a round trip to the caller. This is what catches short
// windows such as a bootloader's "press any key" countdown.
func ExpectSend(ctx context.Context, r *Ring, since int64, re *regexp.Regexp, reply []byte, write WriteFunc) (Match, error) {
	m, err := Expect(ctx, r, since, re)
	if err != nil {
		return m, err
	}
	return m, write(reply)
}

// ExecResult is the outcome of running one command line.
type ExecResult struct {
	// Output is the clean text printed between the echoed command line and
	// the prompt.
	Output string `json:"output"`
	// Prompt is the prompt text that ended the command.
	Prompt string `json:"prompt"`
	// Next is the stream offset just after the prompt.
	Next int64 `json:"next"`
	// Truncated reports that the front of Output was dropped.
	Truncated bool `json:"truncated,omitempty"`
	// Warning says that the device echoed only part of the command: its
	// shell probably cut the line and ran what it kept.
	Warning string `json:"warning,omitempty"`
}

// maxEchoLine bounds how much of the first line is searched for the echo.
const maxEchoLine = 4 << 10

// minCutEcho is how many characters of a command must have come back before
// an echo that stops at a line break counts as a line the device cut.
const minCutEcho = 32

// echoInfo tells how much of the command the device echoed. Got is 0 when
// the echo was complete or not recognised. Kept is output that came between
// the echoes of a multi-line command's lines.
type echoInfo struct {
	got, want int
	kept      string
}

// echoMatcher finds the end of the device's echo of cmd: the newline after
// its last character. A line editor breaks an echo that is wider than the
// terminal with a newline or spaces, so whitespace is ignored while
// comparing. Shells limit the length of a line (busybox to about 510
// characters) and echo only what they keep: an echo that agrees with a line
// of the command for at least minCutEcho characters and then stops at a line
// break ends there, and info records how much came back. When the first
// output line does not hold the start of the echo, it is taken as the echo.
//
// A command of several lines (a here-document, or commands one per line) is
// echoed line by line: each later line comes back after the continuation
// prompt ("> ") or after a new prompt, possibly with output of the earlier
// lines in between. The matcher waits for the echo of every line, so the
// prompt between them does not end the command; the output in between goes
// to info.kept. prompt and known recognise those prompts.
func echoMatcher(cmd string, prompt *regexp.Regexp, known string, info *echoInfo) matcher {
	lines := strings.Split(cmd, "\n")
	wants := make([]string, len(lines))
	info.want = 0
	for i, l := range lines {
		wants[i] = withoutSpace(l)
		info.want += len(wants[i])
	}
	return func(text []byte) []int {
		info.got, info.kept = 0, ""
		end, got, echoed := firstEcho(text, wants[0])
		if end < 0 {
			return nil
		}
		info.got = got
		if !echoed {
			// No recognisable echo: the device does not echo, so there is
			// nothing to find for the later lines either.
			return []int{end, end + 1}
		}
		var kept []byte
		done := len(wants[0])
		for _, want := range wants[1:] {
			from, lineEnd, got := laterEcho(text, end+1, want, prompt, known)
			if lineEnd < 0 {
				return nil
			}
			kept = append(kept, text[end+1:from]...)
			if got > 0 && info.got == 0 {
				info.got = done + got
			}
			done += len(want)
			end = lineEnd
		}
		info.kept = string(kept)
		return []int{end, end + 1}
	}
}

// firstEcho finds the echo of the command's first line, want, in the first
// line of text. It returns the index of the newline that ends the echo, or
// -1 to wait for more text; got is how much of a cut line came back, and
// echoed is false when the first line was taken without recognising it.
func firstEcho(text []byte, want string) (end, got int, echoed bool) {
	nl := bytes.IndexByte(text, '\n')
	if nl < 0 {
		return -1, 0, false
	}
	if want == "" {
		return nl, 0, true
	}
	cutEnd, cutGot := -1, 0
	for s := range min(nl, maxEchoLine) {
		if text[s] != want[0] {
			continue
		}
		end, more, got := echoFrom(text, s, want)
		if more {
			return -1, 0, false
		}
		if end >= 0 && got == 0 {
			return end, 0, true
		}
		if end >= 0 && cutEnd < 0 {
			cutEnd, cutGot = end, got
		}
	}
	if cutEnd >= 0 {
		return cutEnd, cutGot, true
	}
	return nl, 0, false
}

// laterEcho finds the echo of a later line of a multi-line command, want, in
// text from index p: a line that starts with a continuation prompt or a
// shell prompt, followed by want. from is where that prompt starts, so that
// text[p:from] is output of the earlier lines; end is the newline that ends
// the echo, or -1 to wait for more text; got is as for echoFrom.
func laterEcho(text []byte, p int, want string, prompt *regexp.Regexp, known string) (from, end, got int) {
	for ls := p; ls < len(text); {
		nl := bytes.IndexByte(text[ls:], '\n')
		if nl < 0 {
			nl = len(text)
		} else {
			nl += ls
		}
		for s := ls; s <= nl && s < len(text); s++ {
			if want != "" && text[s] != want[0] || want == "" && s != nl {
				continue
			}
			d := promptStart(string(text[ls:s]), prompt, known)
			if d < 0 {
				continue
			}
			end, more, got := echoFrom(text, s, want)
			if more {
				return -1, -1, 0
			}
			if end >= 0 {
				return ls + d, end, got
			}
		}
		ls = nl + 1
	}
	return -1, -1, 0
}

// promptStart returns where a prompt that ends prefix starts: a
// continuation prompt (">", "> > "), the known prompt, or a match of the
// prompt pattern. It returns -1 when prefix does not end with one.
func promptStart(prefix string, prompt *regexp.Regexp, known string) int {
	if strings.Contains(prefix, ">") && strings.Trim(prefix, "> ") == "" {
		return 0
	}
	if known != "" && strings.HasSuffix(prefix, known) {
		return len(prefix) - len(known)
	}
	if prefix == "" || prompt == nil {
		return -1
	}
	return promptSuffix(prompt, prefix)
}

// withoutSpace drops ASCII whitespace from s.
func withoutSpace(s string) string {
	return strings.Map(func(r rune) rune {
		if r < utf8.RuneSelf && isSpace(byte(r)) {
			return -1
		}
		return r
	}, s)
}

// echoFrom compares text from index s with want, skipping whitespace in
// text. It returns the index of the newline that ends the echo, or -1 when
// text differs; more reports that text agrees so far but ends too early to
// tell. When the echo stops right after a line break, having matched at
// least minCutEcho characters, end is that line break and got how many
// characters of want came back.
func echoFrom(text []byte, s int, want string) (end int, more bool, got int) {
	i, j := s, 0
	brk := -1 // a line break since the last matching character
	for j < len(want) {
		switch {
		case i == len(text):
			return -1, true, 0
		case text[i] == want[j]:
			i, j, brk = i+1, j+1, -1
		case isSpace(text[i]):
			if text[i] == '\n' && brk < 0 {
				brk = i
			}
			i++
		case j >= minCutEcho && brk >= 0:
			return brk, false, j
		default:
			return -1, false, 0
		}
	}
	if k := bytes.IndexByte(text[i:], '\n'); k >= 0 {
		return i + k, false, 0
	}
	return -1, true, 0
}

func isSpace(c byte) bool {
	return c == ' ' || c == '\t' || c == '\n' || c == '\r' || c == '\v' || c == '\f'
}

// ExecState is what Exec remembers about one console between calls.
type ExecState struct {
	// Prompt is the prompt that ended the last command. It matters when a
	// command's output has no trailing newline: the prompt then follows the
	// output on the same line ("abcroot@host:~# "), and only a known prompt
	// tells where the output ends. Without one, the prompt is taken from the
	// last line before the command.
	Prompt string
	// Pending reports that a command did not come back to the prompt
	// (timeout, cancelled wait); Since is where that command started.
	Pending bool
	Since   int64
}

// Exec runs one command with no memory of earlier ones except the prompt.
func Exec(ctx context.Context, r *Ring, cmd, newline string, prompt *regexp.Regexp, known string, write WriteFunc) (ExecResult, error) {
	return ExecWith(ctx, r, cmd, newline, prompt, &ExecState{Prompt: known}, false, write)
}

// ExecWith sends cmd followed by newline, skips the echoed command line, and
// waits for the shell prompt. It assumes the device echoes input, which
// shells and bootloaders on serial consoles do. A long command line may come
// back wrapped over several lines; all of them are skipped.
//
// It refuses to write when the console is in no state to take a command:
// with ErrBusy while a command that st marks as pending has not returned to
// the prompt, and with ErrContinuation while the shell shows ">". Typing
// into either would run the new line later, or as the tail of the unfinished
// one, and mix the outputs. The result then holds the recent output.
// interrupt sends Ctrl-C first in those two cases and goes on once the
// prompt is back.
//
// A command that leaves the shell at ">" (an unclosed quote, or a line the
// shell cut) fails with ErrContinuation as soon as the output settles there,
// without waiting for the deadline.
func ExecWith(ctx context.Context, r *Ring, cmd, newline string, prompt *regexp.Regexp, st *ExecState, interrupt bool, write WriteFunc) (ExecResult, error) {
	_, start := r.Bounds()
	if err := execReady(r, start, prompt, st); err != nil {
		if !interrupt {
			return ExecResult{Output: recentOutput(r, st, start)}, err
		}
		if werr := write([]byte{0x03}); werr != nil {
			return ExecResult{}, werr
		}
		m, werr := expectMatch(ctx, r, start, promptMatcher(prompt, st.Prompt))
		if werr != nil {
			return ExecResult{Output: m.Before}, fmt.Errorf("%w; Ctrl-C did not bring the prompt back: %w", err, werr)
		}
		st.Pending = false
		_, start = r.Bounds()
	}
	known := st.Prompt
	if known == "" {
		known = lastLinePrompt(r, start, prompt)
	}
	if err := write([]byte(cmd + newline)); err != nil {
		return ExecResult{}, err
	}
	st.Pending, st.Since = true, start
	var info echoInfo
	echo, err := expectMatch(ctx, r, start, echoMatcher(cmd, prompt, known, &info))
	if err != nil {
		return ExecResult{Output: echo.Before, Truncated: echo.Truncated}, err
	}
	m, err := expectIdle(ctx, r, echo.End, promptMatcher(prompt, known), func(text []byte) bool {
		return isContinuation(lastLine(string(text)))
	}, contIdle)
	res := ExecResult{Output: info.kept + m.Before, Prompt: m.Text, Next: m.End, Truncated: m.Truncated}
	if info.got > 0 {
		res.Warning = fmt.Sprintf("the device echoed only %d of the %d characters of the command (not counting spaces): "+
			"its shell probably cut the line and ran only that part, or other output got in the way. "+
			"Many shells take about 500 characters per line; split long commands", info.got, info.want)
	}
	if errors.Is(err, errStuck) {
		// The output ends with the ">" line itself; look before it.
		printed := m.Before[:strings.LastIndexByte(m.Before, '\n')+1]
		if strings.TrimSpace(printed) != "" {
			// A continuation prompt follows the echo at once. Output in
			// between means the command ran and ">" is the device's prompt.
			err = fmt.Errorf("%w: the command printed output and then \">\". %s", ErrContinuation, ownPromptHint)
		} else {
			err = fmt.Errorf("%w: the command line (%d characters) has an unclosed quote or bracket, or the shell cut it "+
				"(many shells keep about 500 characters per line). Nothing ran. "+
				`Send "\x03" with console_write to drop the line. %s`, ErrContinuation, len(cmd), ownPromptHint)
		}
	}
	if err == nil {
		st.Pending = false
		if known != "" && len(m.Text) > len(known) && strings.HasSuffix(m.Text, known) {
			res.Output += m.Text[:len(m.Text)-len(known)]
			res.Prompt = known
		}
		st.Prompt = res.Prompt
	}
	// An echo that fills its last line exactly is followed by an empty line.
	res.Output = strings.TrimRight(strings.TrimLeft(res.Output, "\n"), " \t\n")
	return res, err
}

// execReady reports whether the console can take a command line now.
func execReady(r *Ring, end int64, prompt *regexp.Regexp, st *ExecState) error {
	n := int64(1024)
	if st.Pending {
		// Only output written after the pending command can show the shell
		// back at its prompt. Until the device echoes, the last line is still
		// the prompt from before that command.
		n = min(n, end-st.Since)
	}
	line := lastLine(tailText(r, end, n))
	atPrompt := promptSuffix(prompt, line) >= 0 || (st.Prompt != "" && strings.HasSuffix(line, st.Prompt))
	switch {
	case atPrompt:
		st.Pending = false
		return nil
	case isContinuation(line):
		return fmt.Errorf(`%w. Send "\x03" with console_write to drop that line, then run the command again. %s`, ErrContinuation, ownPromptHint)
	case st.Pending:
		return fmt.Errorf("%w: it may still be running, and a new command line would run after it or be read by it. "+
			`Read the console to see; send "\x03" with console_write to stop it. Last line: %q`, ErrBusy, line)
	}
	// Not at a recognisable prompt, but nothing says a command is running:
	// boot messages or kernel logs after the prompt look like this.
	return nil
}

// recentOutput is the clean text an unfinished command printed, at most the
// last few kilobytes of it.
func recentOutput(r *Ring, st *ExecState, end int64) string {
	n := int64(4096)
	if st.Pending && end-st.Since < n {
		n = end - st.Since
	}
	return strings.TrimRight(tailText(r, end, n), " \t\n")
}

// tailText returns the clean text of the n bytes before offset end.
func tailText(r *Ring, end, n int64) string {
	n = max(0, min(n, end))
	data, _, _ := r.ReadFrom(end-n, int(n))
	return StripANSI(data)
}

func lastLine(text string) string {
	return text[strings.LastIndexByte(text, '\n')+1:]
}

// ownPromptHint is for devices whose own prompt is ">", which looks like a
// shell's continuation prompt to a pattern that does not match it.
const ownPromptHint = `If ">" is this device's own prompt, set the console's prompt to match it, or pass prompt "> ?$"`

// isContinuation reports whether line is a shell's continuation prompt.
func isContinuation(line string) bool {
	return strings.TrimRight(line, " ") == ">"
}

// promptMatcher decides when the shell is back at its prompt. In order:
//   - the output ends with the known prompt;
//   - the pattern matches somewhere (patterns written for the end of the
//     output, like the web UI presets, match only there);
//   - the last line ends with a word-aligned piece that the pattern matches
//     on its own, which catches line-anchored patterns ("(?m)^...") when the
//     prompt follows output on the same line.
func promptMatcher(re *regexp.Regexp, known string) matcher {
	return func(text []byte) []int {
		if known != "" && strings.HasSuffix(string(text), known) {
			return []int{len(text) - len(known), len(text)}
		}
		if loc := re.FindIndex(text); loc != nil {
			return loc
		}
		lineStart := strings.LastIndexByte(string(text), '\n') + 1
		if i := promptSuffix(re, string(text[lineStart:])); i >= 0 {
			return []int{lineStart + i, len(text)}
		}
		return nil
	}
}

// promptSuffix returns the index of the longest word-aligned suffix of line
// that re matches entirely, or -1.
func promptSuffix(re *regexp.Regexp, line string) int {
	for i := 0; i < len(line); i++ {
		if i > 0 && line[i-1] != ' ' {
			continue
		}
		if loc := re.FindStringIndex(line[i:]); loc != nil && loc[0] == 0 && loc[1] == len(line)-i {
			return i
		}
	}
	return -1
}

// lastLinePrompt returns the prompt the device shows on its last line
// before offset end, or "" when it is not sitting at a prompt.
func lastLinePrompt(r *Ring, end int64, prompt *regexp.Regexp) string {
	line := lastLine(tailText(r, end, 1024))
	if i := promptSuffix(prompt, line); i >= 0 {
		return line[i:]
	}
	return ""
}
