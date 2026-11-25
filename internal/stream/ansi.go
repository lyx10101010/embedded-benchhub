package stream

// Terminal output is full of escape sequences (colors, cursor moves, title
// changes) that mean nothing to an AI agent reading text. The stripper below
// removes them, together with carriage returns and other control characters,
// while remembering which raw stream offset each kept character came from, so
// a match in the clean text can be mapped back to a stream position.

type ansiState int

const (
	ansiNormal  ansiState = iota
	ansiEsc               // after ESC
	ansiCSI               // inside ESC [ ... final
	ansiOSC               // inside ESC ] ... BEL or ESC \
	ansiOSCEsc            // ESC seen inside OSC
	ansiCharset           // ESC ( or ESC ) waiting for one more byte
)

// Stripper removes ANSI escape sequences and control characters from a byte
// stream. It keeps state between calls, so sequences split across chunks are
// handled. The zero value is ready to use.
type Stripper struct {
	state ansiState
}

// Feed processes p, whose first byte sits at stream offset base. Kept bytes
// are appended to text and their stream offsets to offs (offs may be nil when
// offsets are not needed).
func (s *Stripper) Feed(p []byte, base int64, text []byte, offs []int64) ([]byte, []int64) {
	for i, b := range p {
		switch s.state {
		case ansiNormal:
			switch {
			case b == 0x1b:
				s.state = ansiEsc
				continue
			case b == '\n' || b == '\t':
			case b < 0x20 || b == 0x7f:
				// Drop CR, BEL, backspace and the rest of C0.
				continue
			}
			text = append(text, b)
			if offs != nil {
				offs = append(offs, base+int64(i))
			}
		case ansiEsc:
			switch b {
			case '[':
				s.state = ansiCSI
			case ']':
				s.state = ansiOSC
			case '(', ')', '*', '+':
				s.state = ansiCharset
			default:
				s.state = ansiNormal
			}
		case ansiCSI:
			if b >= 0x40 && b <= 0x7e {
				s.state = ansiNormal
			}
		case ansiOSC:
			switch b {
			case 0x07:
				s.state = ansiNormal
			case 0x1b:
				s.state = ansiOSCEsc
			}
		case ansiOSCEsc:
			if b == '\\' {
				s.state = ansiNormal
			} else {
				s.state = ansiOSC
			}
		case ansiCharset:
			s.state = ansiNormal
		}
	}
	return text, offs
}

// StripANSI returns p without escape sequences and control characters other
// than newline and tab.
func StripANSI(p []byte) string {
	var s Stripper
	text, _ := s.Feed(p, 0, make([]byte, 0, len(p)), nil)
	return string(text)
}
