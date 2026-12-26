// Package crash recognises in a board's output that its firmware crashed:
// the lines that ESP-IDF, Zephyr and the Linux kernel print then.
package crash

import (
	"bytes"
	"regexp"
	"strings"
	"time"

	"github.com/lyx10101010/embedded-benchhub/internal/stream"
)

const (
	// maxLine is how much of a line is looked at. A crash cuts into a line
	// that was being printed, so it need not be at the start.
	maxLine = 1024
	// maxText cuts the line that is reported.
	maxText = 200
	// oneCrash is how long after a crash further lines belong to it. A
	// board that restarts and crashes again takes longer.
	oneCrash = 3 * time.Second
)

// lines match what the systems print, and no more than that: a reported
// crash sends somebody looking.
var lines = regexp.MustCompile(strings.Join([]string{
	// ESP-IDF
	`Guru Meditation Error: Core `,
	`abort\(\) was called at PC 0x`,
	`assert failed: `,
	`\*\*\*ERROR\*\*\* A stack overflow in task `,
	`CORRUPT HEAP: `,
	`Stack smashing protect failure!`,
	`Brownout detector was triggered`,
	// Zephyr
	`>>> ZEPHYR FATAL ERROR `,
	`ASSERTION FAIL `,
	// Linux
	`Kernel panic - not syncing`,
	`Unable to handle kernel `,
	`BUG: unable to handle `,
	`BUG: kernel NULL pointer`,
	`Internal error: .*\[#\d+\]`,
	`\bOops(: | - |\[#)`,
	`kernel BUG at `,
	`BUG: soft lockup - CPU#`,
}, "|"))

// Detector looks for crashes in the output of one console. It is an
// io.Writer for what the console receives, and not safe for use by several
// goroutines at once.
type Detector struct {
	report func(line string)
	now    func() time.Time
	line   []byte
	last   time.Time
}

// New returns a detector that calls report with the line that tells of a
// crash, once per crash.
func New(report func(line string)) *Detector {
	return &Detector{report: report, now: time.Now}
}

// Write takes the next output. It never fails.
func (d *Detector) Write(p []byte) (int, error) {
	n := len(p)
	for {
		i := bytes.IndexByte(p, '\n')
		part := p
		if i >= 0 {
			part = p[:i]
		}
		d.line = append(d.line, part[:min(len(part), maxLine-len(d.line))]...)
		if i < 0 {
			return n, nil
		}
		d.check()
		d.line = d.line[:0]
		p = p[i+1:]
	}
}

func (d *Detector) check() {
	line := d.line
	if bytes.IndexByte(line, 0x1b) >= 0 {
		line = []byte(stream.StripANSI(line))
	}
	at := lines.FindIndex(line)
	if at == nil {
		return
	}
	now := d.now()
	if !d.last.IsZero() && now.Sub(d.last) < oneCrash {
		return
	}
	d.last = now
	if len(line) > maxText {
		// What the crash cut short is of no use here.
		line = line[at[0]:]
	}
	text := strings.TrimSpace(strings.ToValidUTF8(string(line), ""))
	if len(text) > maxText {
		text = strings.ToValidUTF8(text[:maxText], "") + "…"
	}
	d.report(text)
}
