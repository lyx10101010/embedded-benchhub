package stream

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"regexp"
	"strings"
	"unicode/utf8"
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
	return expectMatch(ctx, r, since, re.FindIndex)
}

// matcher finds a match in the clean text seen so far and returns its
// [start, end) indexes, or nil.
type matcher func(text []byte) []int

// expectMatch is Expect with an arbitrary matcher.
func expectMatch(ctx context.Context, r *Ring, since int64, match matcher) (Match, error) {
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
// the echo was complete or not recognised.
type echoInfo struct {
	got, want int
}

// echoMatcher finds the end of the device's echo of cmd: the newline after
// its last character. A line editor breaks an echo that is wider than the
// terminal with a newline or spaces, so whitespace is ignored while
// comparing. Shells limit the length of a line (busybox to about 510
// characters) and echo only what they keep: an echo that agrees with the
// command for at least minCutEcho characters and then stops at a line break
// ends there, and info records how much came back. When the first line does
// not hold the start of the echo, the first line is taken as the echo.
func echoMatcher(cmd string, info *echoInfo) matcher {
	want := strings.Map(func(r rune) rune {
		if r < utf8.RuneSelf && isSpace(byte(r)) {
			return -1
		}
		return r
	}, cmd)
	info.want = len(want)
	return func(text []byte) []int {
		nl := bytes.IndexByte(text, '\n')
		if nl < 0 {
			return nil
		}
		info.got = 0
		if want != "" {
			cutEnd, cutGot := -1, 0
			for s := range min(nl, maxEchoLine) {
				if text[s] != want[0] {
					continue
				}
				end, more, got := echoFrom(text, s, want)
				if more {
					return nil
				}
				if end >= 0 && got == 0 {
					return []int{end, end + 1}
				}
				if end >= 0 && cutEnd < 0 {
					cutEnd, cutGot = end, got
				}
			}
			if cutEnd >= 0 {
				info.got = cutGot
				return []int{cutEnd, cutEnd + 1}
			}
		}
		return []int{nl, nl + 1}
	}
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

// Exec sends cmd followed by newline, skips the echoed command line, and
// waits for the shell prompt. It assumes the device echoes input, which
// shells and bootloaders on serial consoles do. A long command line may come
// back wrapped over several lines; all of them are skipped.
//
// known is the prompt seen last time, if any; pass the returned Prompt next
// time. It matters when a command's output has no trailing newline: the
// prompt then follows the output on the same line ("abcroot@host:~# "), and
// only a known prompt tells where the output ends. Without one, the prompt
// is taken from the last line before the command.
func Exec(ctx context.Context, r *Ring, cmd, newline string, prompt *regexp.Regexp, known string, write WriteFunc) (ExecResult, error) {
	_, start := r.Bounds()
	if known == "" {
		known = lastLinePrompt(r, start, prompt)
	}
	if err := write([]byte(cmd + newline)); err != nil {
		return ExecResult{}, err
	}
	var info echoInfo
	echo, err := expectMatch(ctx, r, start, echoMatcher(cmd, &info))
	if err != nil {
		return ExecResult{Output: echo.Before, Truncated: echo.Truncated}, err
	}
	m, err := expectMatch(ctx, r, echo.End, promptMatcher(prompt, known))
	res := ExecResult{Output: m.Before, Prompt: m.Text, Next: m.End, Truncated: m.Truncated}
	if info.got > 0 {
		res.Warning = fmt.Sprintf("the device echoed only %d of the %d characters of the command (not counting spaces): "+
			"its shell probably cut the line and ran only that part, or other output got in the way. "+
			"Many shells take about 500 characters per line; split long commands", info.got, info.want)
	}
	if err == nil && known != "" && len(m.Text) > len(known) && strings.HasSuffix(m.Text, known) {
		res.Output += m.Text[:len(m.Text)-len(known)]
		res.Prompt = known
	}
	// An echo that fills its last line exactly is followed by an empty line.
	res.Output = strings.TrimRight(strings.TrimLeft(res.Output, "\n"), " \t\n")
	return res, err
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
	data, _, _ := r.ReadFrom(max(0, end-1024), int(min(end, 1024)))
	text := StripANSI(data)
	line := text[strings.LastIndexByte(text, '\n')+1:]
	if i := promptSuffix(prompt, line); i >= 0 {
		return line[i:]
	}
	return ""
}
