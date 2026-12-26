package crash

import (
	"slices"
	"strings"
	"testing"
	"time"
)

// feed runs text through a detector in pieces of n bytes, each step apart,
// and returns the lines reported.
func feed(text string, n int, step time.Duration) []string {
	var got []string
	now := time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC)
	d := New(func(line string) { got = append(got, line) })
	d.now = func() time.Time { return now }
	for len(text) > 0 {
		k := min(n, len(text))
		_, _ = d.Write([]byte(text[:k]))
		text = text[k:]
		now = now.Add(step)
	}
	return got
}

// What firmware prints when it crashes, as its source has it.
func TestCrashesAreRecognised(t *testing.T) {
	for _, line := range []string{
		"Guru Meditation Error: Core  0 panic'ed (LoadProhibited). Exception was unhandled.",
		"Guru Meditation Error: Core  1 panic'ed (Interrupt wdt timeout on CPU1).",
		"abort() was called at PC 0x400d1a2b on core 0",
		"assert failed: app_main main.c:42 (x == 1)",
		"***ERROR*** A stack overflow in task main has been detected.",
		"CORRUPT HEAP: Bad head at 0x3ffb1234. Expected 0xabba1234 got 0x00000000",
		"Stack smashing protect failure!",
		"Brownout detector was triggered",
		"E (1234) BOD: Brownout detector was triggered",
		"[00:00:01.234,000] <err> os: >>> ZEPHYR FATAL ERROR 0: CPU exception on CPU 0",
		"ASSERTION FAIL [k_sem_count_get(&s) == 0] @ WEST_TOPDIR/app/src/main.c:12",
		"[   12.345678] Kernel panic - not syncing: Attempted to kill init! exitcode=0x0000000b",
		"[   12.345678] Unable to handle kernel NULL pointer dereference at virtual address 00000000",
		"[   12.345678] CPU 0 Unable to handle kernel paging request at virtual address 00000004, epc == 80001234, ra == 80001234",
		"[   12.345678] BUG: kernel NULL pointer dereference, address: 0000000000000008",
		"[   12.345678] BUG: unable to handle page fault for address: ffffffffc0000000",
		"[   12.345678] Internal error: Oops: 817 [#1] SMP ARM",
		"[   12.345678] Oops[#1]:",
		"[   12.345678] kernel BUG at mm/slub.c:305!",
		"[   12.345678] watchdog: BUG: soft lockup - CPU#0 stuck for 22s! [kworker/0:1:15]",
	} {
		for _, n := range []int{1, 7, 1000} {
			if got := feed("ok\r\n\x1b[0;31m"+line+"\x1b[0m\r\nmore\r\n", n, 0); !slices.Equal(got, []string{line}) {
				t.Errorf("in pieces of %d: %q for %q", n, got, line)
			}
		}
	}
}

func TestOrdinaryOutputIsNoCrash(t *testing.T) {
	for _, line := range []string{
		"rst:0x1 (POWERON),boot:0x13 (SPI_FAST_FLASH_BOOT)",
		"I (31) boot: ESP-IDF v5.3.1 2nd stage bootloader",
		"I (512) app: abort requested by user",
		"I (512) app: 12 assertions, 0 failed",
		"E (900) wifi: association failed: reason 201",
		"*** Booting Zephyr OS build v3.7.0 ***",
		"[    0.000000] Kernel command line: console=ttyS0,115200 panic=3 oops=panic",
		"[    1.234567] watchdog: watchdog0: watchdog did not stop!",
		"[    1.234567] debug: unhandled signal 11 code 0x1",
		"oops, wrong password",
		"Debug: kernel bugs fixed: 3",
	} {
		if got := feed(line+"\r\n", 1000, 0); got != nil {
			t.Errorf("%q is reported as %q", line, got)
		}
	}
}

// A crash prints several lines that each tell of it, one after another. A
// board that crashes again after its restart has crashed twice.
func TestTheLinesOfACrashAreOne(t *testing.T) {
	one := "Unable to handle kernel paging request\nInternal error: Oops: 5 [#1]\nKernel panic - not syncing: Fatal exception\n"
	if got := feed(one, 10, 20*time.Millisecond); len(got) != 1 || !strings.HasPrefix(got[0], "Unable") {
		t.Errorf("one crash: %q", got)
	}
	loop := strings.Repeat("Guru Meditation Error: Core  0 panic'ed\n", 5)
	if got := feed(loop, len(loop)/5, 4*time.Second); len(got) != 5 {
		t.Errorf("five crashes 4 s apart: %q", got)
	}
}

// Binary data without line ends must neither pile up nor hide a crash that
// follows it.
func TestEndlessLines(t *testing.T) {
	var got []string
	d := New(func(line string) { got = append(got, line) })
	for range 1000 {
		_, _ = d.Write([]byte(strings.Repeat("\x00\xff", 512)))
	}
	if n := cap(d.line); n > 16*maxLine {
		t.Fatalf("%d bytes kept", n)
	}
	_, _ = d.Write([]byte("\nabort() was called at PC 0x400d1a2b on core 0\n"))
	if len(got) != 1 {
		t.Fatalf("after binary data: %q", got)
	}
	// A crash that cuts a line short is on that line.
	got = nil
	d.last = time.Time{}
	_, _ = d.Write([]byte(strings.Repeat("v", 500) + "Guru Meditation Error: Core  0 panic'ed (StoreProhibited). " + strings.Repeat("x", 2000) + "\n"))
	if len(got) != 1 || !strings.HasPrefix(got[0], "Guru Meditation Error: Core  0 panic'ed (StoreProhibited)") || len(got[0]) > maxText+len("…") {
		t.Fatalf("a long line: %q", got)
	}
}
