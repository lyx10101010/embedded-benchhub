package serial

import "testing"

// A port opened for a chip whose reset and boot pins hang on DTR and RTS
// (Espressif's auto-reset, the ESP32-S3's own USB port) must not raise
// them: Windows raises both on open and drops them one at a time on
// close, which resets the chip, sometimes into its bootloader.
func TestLinesLowOpensWithBothLinesOff(t *testing.T) {
	old := goos
	t.Cleanup(func() { goos = old })
	goos = "windows"
	m, err := toMode(Config{Port: "COM13", LinesLow: true})
	if err != nil {
		t.Fatal(err)
	}
	if b := m.InitialStatusBits; b == nil || b.DTR || b.RTS {
		t.Fatalf("lines on open: %+v", b)
	}
	m, err = toMode(Config{Port: "COM13"})
	if err != nil {
		t.Fatal(err)
	}
	if m.InitialStatusBits != nil {
		t.Fatalf("a plain port changed its lines: %+v", m.InitialStatusBits)
	}
}

type lineRecorder struct{ seen []string }

func (r *lineRecorder) SetDTR(on bool) error {
	r.seen = append(r.seen, map[bool]string{true: "DTR", false: "dtr"}[on])
	return nil
}

func (r *lineRecorder) SetRTS(on bool) error {
	r.seen = append(r.seen, map[bool]string{true: "RTS", false: "rts"}[on])
	return nil
}

// Elsewhere the system raises both lines on open and they are dropped
// after it, RTS first: RTS up with DTR down is what resets the chip.
func TestDropLinesDropsRTSFirst(t *testing.T) {
	var r lineRecorder
	dropLines(&r)
	if got := len(r.seen); got != 2 || r.seen[0] != "rts" || r.seen[1] != "dtr" {
		t.Fatalf("got %v", r.seen)
	}
}
