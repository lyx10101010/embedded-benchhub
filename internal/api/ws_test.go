package api

import "testing"

func TestIsTerminalReport(t *testing.T) {
	reports := []string{"\x1b[6;14R", "\x1b[42;108R", "\x1b[?1;2c", "\x1b[>0;276;0c", "\x1b[0n", "\x1b[I", "\x1b[O"}
	keys := []string{"\x1b", ":", "q", "\r", "\x1b[A", "\x1b[2~", "\x1bOP", ":q!\r", "\x1b[6;14Rx"}
	for _, r := range reports {
		if !IsTerminalReport(r) {
			t.Errorf("%q should be a terminal report", r)
		}
	}
	for _, k := range keys {
		if IsTerminalReport(k) {
			t.Errorf("%q is a key, not a report", k)
		}
	}
}
