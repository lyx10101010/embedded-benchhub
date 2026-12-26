package api

import "testing"

func TestIsTerminalReport(t *testing.T) {
	reports := []string{"\x1b[6;14R", "\x1b[42;108R", "\x1b[?1;2c", "\x1b[>0;276;0c", "\x1b[0n", "\x1b[I", "\x1b[O",
		"\x1b[?2026;2$y", "\x1b[4;2$y", "\x1b[?6;14R", "\x1b]11;rgb:1818/1818/1c1c\x1b\\", "\x1b]10;rgb:e7e7/e7e7/ecec\a", "\x1bP>|xterm.js(6.0.0)\x1b\\", "\x1bP1$r0m\x1b\\"}
	keys := []string{"\x1b", ":", "q", "\r", "\x1b[A", "\x1b[2~", "\x1bOP", ":q!\r", "\x1b[6;14Rx",
		"\x1b]", "\x1bP", "\x1b[200~\x1b]11;x\x1b\\", "$y"}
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
