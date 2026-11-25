package stream

import (
	"context"
	"errors"
	"regexp"
	"strings"
)

// ErrTimeout is returned when a pattern does not show up before the deadline.
var ErrTimeout = errors.New("timed out waiting for pattern")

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
			if loc := re.FindIndex(text); loc != nil {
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
		select {
		case <-changed:
		case <-ctx.Done():
			partial := Match{Before: string(text), Start: pos, End: pos, Lost: lost, Truncated: truncated}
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
}

var newlineRE = regexp.MustCompile(`\n`)

// Exec sends cmd followed by newline, skips the echoed command line, and
// waits for prompt. It assumes the device echoes input, which shells and
// bootloaders on serial consoles do.
//
// Write prompt patterns to match at the end of the output ("...# $"), not
// at the start of a line: when a command's output has no trailing newline
// the prompt follows it on the same line.
func Exec(ctx context.Context, r *Ring, cmd, newline string, prompt *regexp.Regexp, write WriteFunc) (ExecResult, error) {
	_, start := r.Bounds()
	before := currentPrompt(r, start, prompt)
	if err := write([]byte(cmd + newline)); err != nil {
		return ExecResult{}, err
	}
	echo, err := Expect(ctx, r, start, newlineRE)
	if err != nil {
		return ExecResult{Output: echo.Before, Truncated: echo.Truncated}, err
	}
	wait := prompt
	if before != "" {
		// Also accept the exact prompt seen before the command at the end
		// of the output, which works even for line-anchored patterns.
		if re, cerr := regexp.Compile(`(?:` + prompt.String() + `)|(?:` + regexp.QuoteMeta(before) + `\z)`); cerr == nil {
			wait = re
		}
	}
	m, err := Expect(ctx, r, echo.End, wait)
	res := ExecResult{
		Output:    m.Before,
		Prompt:    m.Text,
		Next:      m.End,
		Truncated: m.Truncated,
	}
	// Output without a trailing newline runs into the next prompt
	// ("abcroot@host:~# "), and a pattern such as \S+@ swallows it. The
	// prompt shown before the command tells where the prompt really starts.
	if err == nil && before != "" && len(m.Text) > len(before) && strings.HasSuffix(m.Text, before) {
		res.Output += m.Text[:len(m.Text)-len(before)]
		res.Prompt = before
	}
	res.Output = strings.TrimRight(res.Output, " \t\n")
	return res, err
}

// currentPrompt returns the last line of output before offset end if the
// prompt pattern covers all of it, that is, if the device is sitting at a
// prompt. Otherwise it returns "".
func currentPrompt(r *Ring, end int64, prompt *regexp.Regexp) string {
	data, _, _ := r.ReadFrom(max(0, end-1024), int(min(end, 1024)))
	text := StripANSI(data)
	line := text[strings.LastIndexByte(text, '\n')+1:]
	if loc := prompt.FindStringIndex(line); loc != nil && loc[0] == 0 && loc[1] == len(line) {
		return line
	}
	return ""
}
