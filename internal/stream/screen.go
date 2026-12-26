package stream

import (
	"bytes"
	"cmp"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
)

// screen follows the private modes that a program sets in the terminal it
// runs in: the alternate screen, the mouse, the cursor. A page shows only
// the end of a console's history, which may begin long after tmux set
// them, and nobody takes them back when the session ends under tmux.
type screen struct {
	mu sync.Mutex
	// set are the modes that differ from a fresh terminal's, with the
	// offset of the sequence that did it.
	set map[int]int64
	// rest is the start of a sequence whose end has not come yet.
	rest []byte
}

// A mode's sequence is ESC [ ? 1000 ; 1006 h, or l to end it.
var (
	modeSeq = regexp.MustCompile(`\x1b(?:\[\?([0-9;]{1,40})([hl])|\[!p|c)`)
	modeCut = regexp.MustCompile(`\x1b(?:\[(?:\?[0-9;]{0,40}|!)?)?$`)
)

// Modes that are followed, by whether a fresh terminal has them.
var screenModes = map[int]bool{
	1:  false,                           // cursor keys send other sequences
	7:  true,                            // long lines wrap
	25: true,                            // the cursor shows
	47: false, 1047: false, 1049: false, // the alternate screen
	9: false, 1000: false, 1002: false, 1003: false, 1004: false, 1005: false, 1006: false, 1015: false, 1016: false, // the mouse
	2004: false, // a paste is marked
}

var altScreen = []int{47, 1047, 1049}

// feed looks at output that starts at offset off.
func (s *screen) feed(p []byte, off int64) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if len(s.rest) == 0 && bytes.IndexByte(p, 0x1b) < 0 {
		return
	}
	off -= int64(len(s.rest))
	p = append(s.rest, p...)
	s.rest = append([]byte(nil), modeCut.Find(p)...)
	for _, m := range modeSeq.FindAllSubmatchIndex(p, -1) {
		if m[2] < 0 {
			// The terminal was reset.
			s.set = nil
			continue
		}
		on := p[m[4]] == 'h'
		for _, n := range strings.Split(string(p[m[2]:m[3]]), ";") {
			mode, _ := strconv.Atoi(n)
			switch fresh, ok := screenModes[mode]; {
			case !ok:
			case on == fresh:
				delete(s.set, mode)
			default:
				if s.set == nil {
					s.set = map[int]int64{}
				}
				s.set[mode] = off + int64(m[0])
			}
		}
	}
}

// full tells whether a program has the whole screen.
func (s *screen) full() bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return slices.ContainsFunc(altScreen, func(m int) bool { _, ok := s.set[m]; return ok })
}

// before is what a terminal must get before output from off on: the modes
// that were set before it and still are.
func (s *screen) before(off int64) []byte {
	s.mu.Lock()
	defer s.mu.Unlock()
	var modes []int
	for m, at := range s.set {
		if at < off {
			modes = append(modes, m)
		}
	}
	return sequences(modes, false)
}

// end forgets the modes and returns what takes them back in a terminal
// that showed the output, nil when there is nothing to take back.
func (s *screen) end() []byte {
	s.mu.Lock()
	defer s.mu.Unlock()
	var modes []int
	for m := range s.set {
		modes = append(modes, m)
	}
	s.set, s.rest = nil, nil
	if len(modes) == 0 {
		return nil
	}
	// Colours and the scrolling region go too. The alternate screen is left
	// last: that also puts the cursor back to where it was.
	return append([]byte("\x1b[0m\x1b[r"), sequences(modes, true)...)
}

// sequences sets modes, or takes them back; the alternate screen comes
// first when it is entered and last when it is left.
func sequences(modes []int, back bool) []byte {
	slices.SortFunc(modes, func(a, b int) int {
		x, y := slices.Contains(altScreen, a), slices.Contains(altScreen, b)
		if x != y {
			if x != back {
				return -1
			}
			return 1
		}
		return cmp.Compare(a, b)
	})
	var out []byte
	for _, m := range modes {
		end := "h"
		if screenModes[m] != back {
			end = "l"
		}
		out = append(out, "\x1b[?"+strconv.Itoa(m)+end...)
	}
	return out
}
