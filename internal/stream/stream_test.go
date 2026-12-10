package stream

import (
	"bytes"
	"context"
	"errors"
	"io"
	"regexp"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

func TestRingReadFrom(t *testing.T) {
	r := NewRing(8)
	r.Write([]byte("abcde"))
	data, next, lost := r.ReadFrom(0, 0)
	if string(data) != "abcde" || next != 5 || lost != 0 {
		t.Fatalf("got %q next=%d lost=%d", data, next, lost)
	}
	data, next, _ = r.ReadFrom(2, 2)
	if string(data) != "cd" || next != 4 {
		t.Fatalf("partial read got %q next=%d", data, next)
	}
}

func TestRingWrapAndLost(t *testing.T) {
	r := NewRing(8)
	r.Write([]byte("0123456789")) // longer than the ring
	start, end := r.Bounds()
	if start != 2 || end != 10 {
		t.Fatalf("bounds = %d,%d, want 2,10", start, end)
	}
	data, next, lost := r.ReadFrom(0, 0)
	if string(data) != "23456789" || next != 10 || lost != 2 {
		t.Fatalf("got %q next=%d lost=%d", data, next, lost)
	}
	r.Write([]byte("abc"))
	data, _, lost = r.ReadFrom(8, 0)
	if string(data) != "89abc" || lost != 0 {
		t.Fatalf("after wrap got %q lost=%d", data, lost)
	}
	data, next, _ = r.ReadFrom(100, 0)
	if len(data) != 0 || next != 13 {
		t.Fatalf("read past end got %q next=%d", data, next)
	}
}

func TestRingWaitBeyond(t *testing.T) {
	r := NewRing(16)
	done := make(chan error, 1)
	go func() { done <- r.WaitBeyond(context.Background(), 0) }()
	time.Sleep(10 * time.Millisecond)
	r.Write([]byte("x"))
	select {
	case err := <-done:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(time.Second):
		t.Fatal("WaitBeyond did not wake up")
	}
}

func TestStripANSI(t *testing.T) {
	in := "\x1b[1;32mroot@OpenWrt\x1b[0m:~# \x1b]0;title\x07ls\r\n\x1b(Bok\tdone\x08\r\n"
	if got, want := StripANSI([]byte(in)), "root@OpenWrt:~# ls\nok\tdone\n"; got != want {
		t.Fatalf("got %q want %q", got, want)
	}
}

func TestStripperAcrossChunks(t *testing.T) {
	var s Stripper
	var text []byte
	text, _ = s.Feed([]byte("a\x1b["), 0, text, nil)
	text, _ = s.Feed([]byte("31mb"), 3, text, nil)
	if string(text) != "ab" {
		t.Fatalf("got %q", text)
	}
}

func TestDecodeEscapes(t *testing.T) {
	got, err := DecodeEscapes(`a\r\n\x03\\\e`)
	if err != nil {
		t.Fatal(err)
	}
	if want := []byte("a\r\n\x03\\\x1b"); !bytes.Equal(got, want) {
		t.Fatalf("got %q want %q", got, want)
	}
	for _, bad := range []string{`\`, `\x0`, `\xzz`, `\q`} {
		if _, err := DecodeEscapes(bad); err == nil {
			t.Errorf("%q: expected error", bad)
		}
	}
}

func TestExpectAcrossChunks(t *testing.T) {
	r := NewRing(1024)
	r.Write([]byte("boot\r\nHit any k"))
	res := make(chan Match, 1)
	go func() {
		m, err := Expect(context.Background(), r, 0, regexp.MustCompile(`Hit any key`))
		if err != nil {
			t.Error(err)
		}
		res <- m
	}()
	time.Sleep(20 * time.Millisecond)
	r.Write([]byte("ey to stop autoboot: 2"))
	select {
	case m := <-res:
		if m.Text != "Hit any key" || m.Before != "boot\n" || m.Start != 6 || m.End != 17 {
			t.Fatalf("unexpected match %+v", m)
		}
	case <-time.After(time.Second):
		t.Fatal("no match")
	}
}

func TestExpectIgnoresEscapesInsideMatch(t *testing.T) {
	r := NewRing(1024)
	r.Write([]byte("\x1b[32mroot@OpenWrt\x1b[0m:/# "))
	m, err := Expect(context.Background(), r, 0, regexp.MustCompile(`root@\S+:/# $`))
	if err != nil {
		t.Fatal(err)
	}
	if m.Text != "root@OpenWrt:/# " || m.End != r.ringEnd() {
		t.Fatalf("unexpected match %+v", m)
	}
}

func (r *Ring) ringEnd() int64 { _, e := r.Bounds(); return e }

func TestExpectTimeoutReturnsPartial(t *testing.T) {
	r := NewRing(1024)
	r.Write([]byte("something else"))
	ctx, cancel := context.WithTimeout(context.Background(), 50*time.Millisecond)
	defer cancel()
	m, err := Expect(ctx, r, 0, regexp.MustCompile(`never`))
	if !errors.Is(err, ErrTimeout) {
		t.Fatalf("err = %v, want ErrTimeout", err)
	}
	if m.Before != "something else" {
		t.Fatalf("partial = %q", m.Before)
	}
}

func TestExpectCancelCause(t *testing.T) {
	r := NewRing(64)
	cause := errors.New("control revoked")
	ctx, cancel := context.WithCancelCause(context.Background())
	go func() { time.Sleep(20 * time.Millisecond); cancel(cause) }()
	_, err := Expect(ctx, r, 0, regexp.MustCompile(`x`))
	if !errors.Is(err, cause) {
		t.Fatalf("err = %v, want cause", err)
	}
}

func TestExpectLongOutputTrims(t *testing.T) {
	r := NewRing(4 << 20)
	r.Write(bytes.Repeat([]byte("0123456789abcdef\n"), 40000))
	r.Write([]byte("END# "))
	m, err := Expect(context.Background(), r, 0, regexp.MustCompile(`END# `))
	if err != nil {
		t.Fatal(err)
	}
	if !m.Truncated || len(m.Before) > maxWindow {
		t.Fatalf("expected a truncated window, got truncated=%v len=%d", m.Truncated, len(m.Before))
	}
}

// fakeShell echoes input and answers commands, like a shell on a serial line.
type fakeShell struct {
	r      *Ring
	prompt string
	line   []byte
	writes [][]byte
	mu     sync.Mutex
	// cols is the terminal width; when the echo reaches it, wrap is
	// printed, as line editors do. Zero means no wrapping.
	cols int
	wrap string
	x    int  // the cursor column
	mute bool // no echo
	// maxLine is the longest line the shell takes; later characters are
	// neither echoed nor kept, as busybox does at about 510. Zero means no
	// limit.
	maxLine int
	// busy is set while a "sleep" runs: input is echoed by the terminal but
	// nothing is read until finish or Ctrl-C.
	busy bool
}

// finish ends the running "sleep".
func (f *fakeShell) finish() {
	f.busy = false
	f.r.Write([]byte("slept\r\n" + f.prompt))
	f.x = len(f.prompt)
}

func (f *fakeShell) write(p []byte) error {
	f.mu.Lock()
	f.writes = append(f.writes, append([]byte(nil), p...))
	f.mu.Unlock()
	for _, b := range p {
		if b == 0x03 {
			f.busy, f.line = false, f.line[:0]
			f.r.Write([]byte("^C\r\n" + f.prompt))
			f.x = len(f.prompt)
			continue
		}
		if f.busy {
			f.r.Write([]byte{b}) // the terminal echoes; the shell is not reading
			continue
		}
		if b == '\r' {
			if !f.mute {
				f.r.Write([]byte("\r\n"))
			}
			cmd := string(f.line)
			f.line = f.line[:0]
			if strings.Count(cmd, "'")%2 == 1 {
				f.r.Write([]byte("> ")) // an open quote: the shell asks for more
				f.x = 2
				continue
			}
			if strings.HasPrefix(cmd, "sleep") {
				f.busy = true
				continue
			}
			switch {
			case cmd == "uname":
				f.r.Write([]byte("Linux\r\n"))
			case strings.HasPrefix(cmd, "ubus "):
				f.r.Write([]byte("true\r\n"))
			}
			f.r.Write([]byte(f.prompt))
			f.x = len(f.prompt)
			continue
		}
		if f.maxLine > 0 && len(f.line) >= f.maxLine {
			continue
		}
		f.line = append(f.line, b)
		if f.mute {
			continue
		}
		f.r.Write([]byte{b})
		if f.x++; f.cols > 0 && f.x == f.cols {
			f.r.Write([]byte(f.wrap))
			f.x = 0
		}
	}
	return nil
}

func TestExecFindsAWrappedEcho(t *testing.T) {
	cmd := `ubus call nodes device-set '{"dev_eui":"0011223344556677","name":"bench node","class":"A",` +
		`"activation":"otaa","join_eui":"0000000000000000","app_key":"00112233445566778899aabbccddeeff"}' | head -1`
	for _, tc := range []struct {
		name, wrap string
		cols       int
	}{
		{"zephyr", "\n", 80},
		{"crlf", "\r\n", 80},
		{"space", " \r", 80},
		{"wide", "\r\n", 160},
		{"fills the last line", "\r\n", (len("uart:~$ ") + len(cmd)) / 2},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := NewRing(4096)
			sh := &fakeShell{r: r, prompt: "uart:~$ ", cols: tc.cols, wrap: tc.wrap}
			r.Write([]byte(sh.prompt))
			sh.x = len(sh.prompt)
			ctx, cancel := context.WithTimeout(context.Background(), time.Second)
			defer cancel()
			res, err := Exec(ctx, r, cmd, "\r", regexp.MustCompile(`uart:~\$ $`), "", sh.write)
			if err != nil {
				t.Fatal(err)
			}
			if res.Output != "true" || res.Warning != "" {
				t.Fatalf("output = %q, warning %q; want %q and no warning", res.Output, res.Warning, "true")
			}
		})
	}
}

func TestExecWarnsWhenTheDeviceCutsTheLine(t *testing.T) {
	prompt := regexp.MustCompile(`root@\S+:\S*# $`)
	run := func(t *testing.T, cmd string) (ExecResult, error) {
		r := NewRing(8192)
		sh := &fakeShell{r: r, prompt: "root@OpenWrt:~# ", cols: 80, wrap: "\r\n", maxLine: 100}
		r.Write([]byte(sh.prompt))
		sh.x = len(sh.prompt)
		ctx, cancel := context.WithTimeout(context.Background(), 500*time.Millisecond)
		defer cancel()
		return Exec(ctx, r, cmd, "\r", prompt, "", sh.write)
	}

	t.Run("cut outside quotes", func(t *testing.T) {
		res, err := run(t, "ubus call nodes device-set"+strings.Repeat(" abcdefgh", 20))
		if err != nil {
			t.Fatal(err)
		}
		if res.Output != "true" {
			t.Fatalf("the echoed part leaked into the output: %q", res.Output)
		}
		if !strings.Contains(res.Warning, "echoed only") {
			t.Fatalf("no warning: %+v", res)
		}
	})
	t.Run("cut inside a quote", func(t *testing.T) {
		cmd := `ubus call nodes device-set '{"dev_eui":"0011223344556677","name":"` + strings.Repeat("n", 120) + `"}'`
		res, err := run(t, cmd)
		if !errors.Is(err, ErrTimeout) {
			t.Fatalf("err = %v, want a timeout at the > prompt", err)
		}
		if !strings.Contains(res.Warning, "echoed only") || !strings.Contains(res.Output, ">") {
			t.Fatalf("unexpected result %+v", res)
		}
	})
}

// TestExecWarnsOnARealBusyboxCut replays what an OpenWrt gateway's busybox
// ash sent over SSH (160 columns) for a 542-character command: it kept and
// echoed 510 characters, wrapping with "\r\r\n", and ran what it kept.
func TestExecWarnsOnARealBusyboxCut(t *testing.T) {
	const prompt = "root@gateway:~# "
	cmd := "echo B6TEST " + strings.Repeat("abcdefghij", 53)
	kept := cmd[:510]
	echo := kept[:144] + "\r\r\n" + kept[144:304] + "\r\r\n" + kept[304:464] + "\r\r\n" + kept[464:]
	reply := echo + "\r\n" + kept[len("echo "):] + "\r\n\x1b]0;root@gateway: ~\x07" + prompt
	r := NewRing(8192)
	r.Write([]byte(prompt))
	write := func(p []byte) error {
		r.Write([]byte(reply))
		return nil
	}
	ctx, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()
	res, err := Exec(ctx, r, cmd, "\r", regexp.MustCompile(`root@\S+:\S*# $`), "", write)
	if err != nil {
		t.Fatal(err)
	}
	if res.Output != kept[len("echo "):] {
		t.Fatalf("output = %q", res.Output)
	}
	if !strings.Contains(res.Warning, "echoed only 508 of the 540 characters") {
		t.Fatalf("warning = %q", res.Warning)
	}
}

func TestExecWithoutEchoTakesTheFirstLine(t *testing.T) {
	// A device that does not echo loses its first output line, as before;
	// what matters is that Exec does not wait for an echo that never comes.
	r := NewRing(1024)
	sh := &fakeShell{r: r, prompt: "root@OpenWrt:/# ", mute: true}
	r.Write([]byte(sh.prompt))
	ctx, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()
	res, err := Exec(ctx, r, "uname", "\r", regexp.MustCompile(`root@\S+:\S*# $`), "", sh.write)
	if err != nil {
		t.Fatal(err)
	}
	if res.Output != "" || res.Prompt != sh.prompt {
		t.Fatalf("unexpected result %+v", res)
	}
}

func TestExecStripsEchoAndPrompt(t *testing.T) {
	r := NewRing(1024)
	sh := &fakeShell{r: r, prompt: "root@OpenWrt:/# "}
	r.Write([]byte(sh.prompt))
	ctx, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()
	res, err := Exec(ctx, r, "uname", "\r", regexp.MustCompile(`root@\S+:\S*# $`), "", sh.write)
	if err != nil {
		t.Fatal(err)
	}
	if res.Output != "Linux" || res.Prompt != sh.prompt {
		t.Fatalf("unexpected result %+v", res)
	}
	if res.Next != r.ringEnd() {
		t.Fatalf("next = %d, end = %d", res.Next, r.ringEnd())
	}
}

func TestExpectSendRepliesOnMatch(t *testing.T) {
	r := NewRing(1024)
	var sent []byte
	done := make(chan error, 1)
	go func() {
		_, err := ExpectSend(context.Background(), r, 0, regexp.MustCompile(`autoboot`), []byte("4"),
			func(p []byte) error { sent = append(sent, p...); return nil })
		done <- err
	}()
	time.Sleep(10 * time.Millisecond)
	r.Write([]byte("Hit any key to stop autoboot: 2"))
	if err := <-done; err != nil {
		t.Fatal(err)
	}
	if string(sent) != "4" {
		t.Fatalf("sent %q", sent)
	}
}

// pipePort is an in-memory Port for console tests.
type pipePort struct {
	in      *io.PipeReader
	out     bytes.Buffer
	mu      sync.Mutex
	breaks  int
	dtr     bool
	closeCh chan struct{}
	once    sync.Once
}

func (p *pipePort) Read(b []byte) (int, error) { return p.in.Read(b) }
func (p *pipePort) Write(b []byte) (int, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.out.Write(b)
}
func (p *pipePort) Close() error {
	p.once.Do(func() { close(p.closeCh) })
	return p.in.Close()
}
func (p *pipePort) Break(time.Duration) error { p.breaks++; return nil }
func (p *pipePort) SetDTR(on bool) error      { p.dtr = on; return nil }
func (p *pipePort) SetRTS(bool) error         { return nil }

func TestConsoleRunReadsWritesAndReopens(t *testing.T) {
	var (
		mu    sync.Mutex
		ports []*pipePort
		feeds []*io.PipeWriter
	)
	open := func() (Port, error) {
		pr, pw := io.Pipe()
		p := &pipePort{in: pr, closeCh: make(chan struct{})}
		mu.Lock()
		ports = append(ports, p)
		feeds = append(feeds, pw)
		mu.Unlock()
		return p, nil
	}
	c := NewConsole(ConsoleOptions{Name: "uart0", Open: open, RetryInterval: 10 * time.Millisecond})
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	go c.Run(ctx)

	waitFor(t, func() bool { return c.Status().Connected })
	mu.Lock()
	feed := feeds[0]
	mu.Unlock()
	_, _ = feed.Write([]byte("hello"))
	waitFor(t, func() bool { return c.Status().End == 5 })

	if err := c.Write([]byte("ls\r")); err != nil {
		t.Fatal(err)
	}
	dtr := true
	if err := c.SetLines(&dtr, nil); err != nil {
		t.Fatal(err)
	}
	if err := c.Break(100 * time.Millisecond); err != nil {
		t.Fatal(err)
	}
	if err := c.SetBaud(115200); !errors.Is(err, ErrUnsupported) {
		t.Fatalf("SetBaud err = %v", err)
	}
	// A serial line has no channel of its own to run a command on.
	if err := c.Command(ctx, "true", nil, io.Discard); !errors.Is(err, ErrUnsupported) {
		t.Fatalf("Command err = %v", err)
	}
	mu.Lock()
	first := ports[0]
	mu.Unlock()
	if first.out.String() != "ls\r" || !first.dtr || first.breaks != 1 {
		t.Fatalf("port saw out=%q dtr=%v breaks=%d", first.out.String(), first.dtr, first.breaks)
	}

	// Unplug: the reader sees an error and the console reopens.
	_ = feed.CloseWithError(errors.New("unplugged"))
	waitFor(t, func() bool {
		mu.Lock()
		defer mu.Unlock()
		return len(ports) >= 2
	})
	waitFor(t, func() bool { return c.Status().Connected })
	if st := c.Status(); st.RXBytes != 5 || st.TXBytes != 3 {
		t.Fatalf("counters %+v", st)
	}
}

func TestConsoleWriteWhileDisconnected(t *testing.T) {
	c := NewConsole(ConsoleOptions{Open: func() (Port, error) { return nil, errors.New("no such port") }})
	if err := c.Write([]byte("x")); !errors.Is(err, ErrNotConnected) {
		t.Fatalf("err = %v", err)
	}
	if err := c.Command(context.Background(), "true", nil, io.Discard); !errors.Is(err, ErrNotConnected) {
		t.Fatalf("Command err = %v", err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	go c.Run(ctx)
	waitFor(t, func() bool { return strings.Contains(c.Status().LastError, "no such port") })
	cancel()
}

func waitFor(t *testing.T, cond func() bool) {
	t.Helper()
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		if cond() {
			return
		}
		time.Sleep(5 * time.Millisecond)
	}
	t.Fatal("condition not met in time")
}

// TestExecSplitsOutputRunIntoPrompt covers output without a trailing newline:
// the prompt follows it on the same line and a loose prompt pattern would
// otherwise claim the output as part of the prompt.
func TestExecSplitsOutputRunIntoPrompt(t *testing.T) {
	r := NewRing(1024)
	prompt := "root@OpenWrt:~# "
	r.Write([]byte("\r\n" + prompt))
	write := func(p []byte) error {
		// Echo the command, then print "abc" with no newline and the prompt.
		r.Write([]byte(strings.TrimRight(string(p), "\r") + "\r\nabc" + prompt))
		return nil
	}
	re := regexp.MustCompile(`(\S+@[^:\s]+:[^#$]*[#$] )$`)
	res, err := Exec(context.Background(), r, "printf abc", "\r", re, "", write)
	if err != nil {
		t.Fatal(err)
	}
	if res.Output != "abc" || res.Prompt != prompt {
		t.Fatalf("output %q prompt %q", res.Output, res.Prompt)
	}
	// After a cd the prompt changes; the pattern's own match is kept.
	write = func(p []byte) error {
		r.Write([]byte(strings.TrimRight(string(p), "\r") + "\r\nroot@OpenWrt:/tmp# "))
		return nil
	}
	res, err = Exec(context.Background(), r, "cd /tmp", "\r", re, "", write)
	if err != nil || res.Output != "" || res.Prompt != "root@OpenWrt:/tmp# " {
		t.Fatalf("cd: output %q prompt %q err %v", res.Output, res.Prompt, err)
	}
}

// TestExecWithLineAnchoredPrompt: a pattern that insists on the start of a
// line still finishes when the output runs into the prompt, because the
// prompt seen before the command is accepted at the end of the output.
func TestExecWithLineAnchoredPrompt(t *testing.T) {
	r := NewRing(1024)
	prompt := "root@OpenWrt:~# "
	r.Write([]byte("\r\n" + prompt))
	write := func(p []byte) error {
		r.Write([]byte(strings.TrimRight(string(p), "\r") + "\r\nabc" + prompt))
		return nil
	}
	re := regexp.MustCompile(`(?m)^(\S+@[^:\s]+:[^#$]*[#$] )$`)
	ctx, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()
	res, err := Exec(ctx, r, "printf abc", "\r", re, "", write)
	if err != nil || res.Output != "abc" || res.Prompt != prompt {
		t.Fatalf("output %q prompt %q err %v", res.Output, res.Prompt, err)
	}
}

// TestExecWithAutoPresetAfterRestart runs one command per kind of shell the
// web UI's "auto" prompt preset covers, on an empty buffer: nothing is known
// about the prompt, so the pattern alone must find it. The Zephyr case is
// the bytes a Zephyr shell sends, colours included.
func TestExecWithAutoPresetAfterRestart(t *testing.T) {
	re := regexp.MustCompile(`(\S+@[^:\s]+:[^#$]*[#$] |[\w.-]+:[^\s#$]*\$ |[\w.-]+ # |=> )$`)
	for _, tc := range []struct{ name, reply, prompt string }{
		{"zephyr", "\x1b[1;31mfoo: command not found\r\n\x1b[m\x1b[1;32muart:~$ \x1b[m", "uart:~$ "},
		{"linux", "foo: not found\r\nroot@OpenWrt:~# ", "root@OpenWrt:~# "},
		{"u-boot", "Unknown command 'foo'\r\nMT7628 # ", "MT7628 # "},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := NewRing(4096)
			write := func(p []byte) error {
				r.Write([]byte("foo\r\n" + tc.reply))
				return nil
			}
			ctx, cancel := context.WithTimeout(context.Background(), time.Second)
			defer cancel()
			res, err := Exec(ctx, r, "foo", "\r", re, "", write)
			if err != nil {
				t.Fatalf("%v (output so far %q)", err, res.Output)
			}
			if res.Prompt != tc.prompt || !strings.Contains(res.Output, "foo") {
				t.Fatalf("unexpected result %+v", res)
			}
		})
	}
}

// TestExecAfterRestartWithGluedOutput replays what a real board did right
// after benchhub restarted (empty buffer, no prompt seen yet) with a
// line-anchored prompt pattern: printf, then a command whose output has no
// newline, then printf again. Nothing may time out, and once a clean prompt
// has been seen, glued output is split off it.
func TestExecAfterRestartWithGluedOutput(t *testing.T) {
	r := NewRing(4096)
	prompt := "root@router:~# "
	re := regexp.MustCompile(`(?m)^(\S+@[^:\s]+:[^#$]*[#$] |[\w.-]+ # |=> )$`)
	run := func(known, cmd, output string) ExecResult {
		t.Helper()
		write := func(p []byte) error {
			r.Write([]byte(strings.TrimRight(string(p), "\r") + "\r\n" + output + prompt))
			return nil
		}
		ctx, cancel := context.WithTimeout(context.Background(), time.Second)
		defer cancel()
		res, err := Exec(ctx, r, cmd, "\r", re, known, write)
		if err != nil {
			t.Fatalf("%s: %v (output so far %q)", cmd, err, res.Output)
		}
		return res
	}
	// No prompt known yet: "abc" cannot be told apart from a user name.
	res := run("", "printf abc", "abc")
	if res.Prompt != "abc"+prompt {
		t.Fatalf("first printf: %+v", res)
	}
	// Output with spaces runs into the prompt: found at a word boundary.
	res = run(res.Prompt, `ls | tr "\n" " "`, "dhcp dropbear network ")
	if res.Output != "dhcp dropbear network" || res.Prompt != prompt {
		t.Fatalf("ls|tr: %+v", res)
	}
	// Now the clean prompt is known and splits glued output.
	res = run(res.Prompt, "printf xyz", "xyz")
	if res.Output != "xyz" || res.Prompt != prompt {
		t.Fatalf("second printf: %+v", res)
	}
	res = run(res.Prompt, "hostname", "router\r\n")
	if res.Output != "router" || res.Prompt != prompt {
		t.Fatalf("hostname: %+v", res)
	}
}

// A command that outlives its wait must not get the next command typed into
// it: that one would run later and its result would start with the first
// command's output.
func TestExecRefusesWhileAnEarlierCommandRuns(t *testing.T) {
	prompt := regexp.MustCompile(`root@\S+:\S*# $`)
	r := NewRing(8192)
	sh := &fakeShell{r: r, prompt: "root@OpenWrt:~# "}
	r.Write([]byte(sh.prompt))
	var st ExecState
	run := func(cmd string, interrupt bool) (ExecResult, error) {
		ctx, cancel := context.WithTimeout(context.Background(), 200*time.Millisecond)
		defer cancel()
		return ExecWith(ctx, r, cmd, "\r", prompt, &st, interrupt, sh.write)
	}

	if _, err := run("sleep 150; echo slept", false); !errors.Is(err, ErrTimeout) {
		t.Fatalf("err = %v, want a timeout", err)
	}
	res, err := run("uname", false)
	if !errors.Is(err, ErrBusy) {
		t.Fatalf("err = %v, want ErrBusy", err)
	}
	if len(sh.writes) != 1 {
		t.Fatalf("wrote %q to a busy console", sh.writes[1:])
	}
	if !strings.Contains(res.Output, "sleep 150") {
		t.Fatalf("output = %q, want what the console shows", res.Output)
	}

	sh.finish()
	res, err = run("uname", false)
	if err != nil || res.Output != "Linux" {
		t.Fatalf("after the command ended: %q, %v; want Linux", res.Output, err)
	}

	// interrupt stops the running command first.
	if _, err := run("sleep 150", false); !errors.Is(err, ErrTimeout) {
		t.Fatalf("err = %v, want a timeout", err)
	}
	res, err = run("uname", true)
	if err != nil || res.Output != "Linux" {
		t.Fatalf("with interrupt: %q, %v; want Linux", res.Output, err)
	}
}

// A shell left at its continuation prompt takes the next line as the rest of
// the unfinished one. Exec says so at once instead of waiting out the
// timeout, and writes nothing more until the line is dropped.
func TestExecStopsAtAContinuationPrompt(t *testing.T) {
	old := contIdle
	contIdle = 50 * time.Millisecond
	defer func() { contIdle = old }()
	prompt := regexp.MustCompile(`root@\S+:\S*# $`)
	r := NewRing(8192)
	sh := &fakeShell{r: r, prompt: "root@OpenWrt:~# ", cols: 80, wrap: "\r\n"}
	r.Write([]byte(sh.prompt))
	sh.x = len(sh.prompt)
	var st ExecState
	run := func(cmd string, interrupt bool) (ExecResult, error) {
		ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		return ExecWith(ctx, r, cmd, "\r", prompt, &st, interrupt, sh.write)
	}

	t0 := time.Now()
	_, err := run("ubus call nodes enqueue '{\"data\":\""+strings.Repeat("ab", 100), false)
	if !errors.Is(err, ErrContinuation) {
		t.Fatalf("err = %v, want ErrContinuation", err)
	}
	// Nothing came between the echo and ">": the line is unfinished, and
	// nothing ran.
	if !strings.Contains(err.Error(), "Nothing ran") || strings.Contains(err.Error(), "printed output") {
		t.Fatalf("an unclosed quote: %v", err)
	}
	if d := time.Since(t0); d > 2*time.Second {
		t.Fatalf("took %v, want an answer soon after the output stops at \">\"", d)
	}
	n := len(sh.writes)
	if _, err := run("uname", false); !errors.Is(err, ErrContinuation) {
		t.Fatalf("err = %v, want ErrContinuation", err)
	}
	if len(sh.writes) != n {
		t.Fatalf("wrote %q into the unfinished line", sh.writes[n:])
	}
	res, err := run("uname", true)
	if err != nil || res.Output != "Linux" {
		t.Fatalf("with interrupt: %q, %v; want Linux", res.Output, err)
	}
}

// A command that times out before the device has echoed anything leaves the
// prompt from before it as the last line. That prompt is not the shell
// coming back: the next command must still be refused (#13).
func TestExecRefusesWhenTheEchoComesLate(t *testing.T) {
	const prompt = "root@OpenWrt:~# "
	re := regexp.MustCompile(`root@\S+:\S*# $`)
	r := NewRing(8192)
	r.Write([]byte(prompt))
	var writes []string
	write := func(p []byte) error { writes = append(writes, string(p)); return nil }
	var st ExecState
	run := func(cmd string) (ExecResult, error) {
		ctx, cancel := context.WithTimeout(context.Background(), 200*time.Millisecond)
		defer cancel()
		return ExecWith(ctx, r, cmd, "\r", re, &st, false, write)
	}

	if _, err := run("sleep 12; echo T1-DONE"); !errors.Is(err, ErrTimeout) {
		t.Fatalf("err = %v, want a timeout", err)
	}
	if _, err := run("echo T2-MARK"); !errors.Is(err, ErrBusy) {
		t.Fatalf("err = %v, want ErrBusy while nothing has come back", err)
	}
	r.Write([]byte("sleep 12; echo T1-DONE\r\n"))
	if _, err := run("echo T2-MARK"); !errors.Is(err, ErrBusy) {
		t.Fatalf("err = %v, want ErrBusy after only the echo", err)
	}
	if len(writes) != 1 {
		t.Fatalf("wrote %q to a busy console", writes[1:])
	}

	r.Write([]byte("T1-DONE\r\n" + prompt))
	write = func(p []byte) error {
		writes = append(writes, string(p))
		r.Write([]byte("echo T2-MARK\r\nT2-MARK\r\n" + prompt))
		return nil
	}
	res, err := run("echo T2-MARK")
	if err != nil || res.Output != "T2-MARK" {
		t.Fatalf("after the prompt came back: %q, %v; want T2-MARK", res.Output, err)
	}
}

// replayShell answers the first write with the given pieces of output, the
// later ones after a short pause each, as a device does when it reads typed
// lines one at a time.
func replayShell(r *Ring, pieces ...string) WriteFunc {
	return func([]byte) error {
		r.Write([]byte(pieces[0]))
		go func() {
			for _, p := range pieces[1:] {
				time.Sleep(30 * time.Millisecond)
				r.Write([]byte(p))
			}
		}()
		return nil
	}
}

// Multi-line commands, such as here-documents, come back line by line: the
// later lines after the continuation prompt "> " or after a new prompt. All
// of that is echo, not output, and none of it is a cut line (#14). Output of
// earlier lines is kept.
func TestExecMultiLineCommand(t *testing.T) {
	const prompt = "root@OpenWrt:~# "
	re := regexp.MustCompile(`root@\S+:\S*# $`)
	for _, tc := range []struct {
		name, cmd string
		pieces    []string
		want      string
	}{
		{
			name: "here-document, long first line",
			cmd:  "mkdir -p /tmp/hdtest && cat > /tmp/hdtest/a.txt <<'EOF'\nline-two\nEOF\nwc -l /tmp/hdtest/a.txt; rm -rf /tmp/hdtest",
			pieces: []string{
				"mkdir -p /tmp/hdtest && cat > /tmp/hdtest/a.txt <<'EOF'\r\n> line-two\r\n> EOF\r\n" + prompt,
				"wc -l /tmp/hdtest/a.txt; rm -rf /tmp/hdtest\r\n1 /tmp/hdtest/a.txt\r\n" + prompt,
			},
			want: "1 /tmp/hdtest/a.txt",
		},
		{
			name: "here-document, short first line",
			cmd:  "cat > /tmp/hd.txt <<'EOF'\nline-two\nEOF\nwc -l /tmp/hd.txt",
			pieces: []string{
				"cat > /tmp/hd.txt <<'EOF'\r\n> line-two\r\n> EOF\r\n" + prompt,
				"wc -l /tmp/hd.txt\r\n1 /tmp/hd.txt\r\n" + prompt,
			},
			want: "1 /tmp/hd.txt",
		},
		{
			name: "two commands with output",
			cmd:  "echo one\necho two",
			pieces: []string{
				"echo one\r\none\r\n" + prompt,
				"echo two\r\ntwo\r\n" + prompt,
			},
			want: "one\ntwo",
		},
		{
			name: "output without a trailing newline",
			cmd:  "printf one\necho two",
			pieces: []string{
				"printf one\r\none" + prompt,
				"echo two\r\ntwo\r\n" + prompt,
			},
			// What the two commands printed, as one line would have.
			want: "onetwo",
		},
		{
			name: "blank line in a here-document",
			cmd:  "cat <<'EOF'\na\n\nb\nEOF",
			pieces: []string{
				"cat <<'EOF'\r\n> a\r\n> \r\n> b\r\n> EOF\r\na\r\n\r\nb\r\n" + prompt,
			},
			want: "a\n\nb",
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := NewRing(8192)
			r.Write([]byte(prompt))
			ctx, cancel := context.WithTimeout(context.Background(), time.Second)
			defer cancel()
			res, err := Exec(ctx, r, tc.cmd, "\r", re, "", replayShell(r, tc.pieces...))
			if err != nil {
				t.Fatal(err)
			}
			if res.Output != tc.want || res.Warning != "" {
				t.Fatalf("output = %q, warning %q; want %q and no warning", res.Output, res.Warning, tc.want)
			}
		})
	}
}

// A later line of a multi-line command that the shell cuts is still
// reported.
func TestExecWarnsWhenALaterLineIsCut(t *testing.T) {
	const prompt = "root@OpenWrt:~# "
	long := "echo " + strings.Repeat("abcdefghij", 53)
	kept := long[:510]
	r := NewRing(8192)
	r.Write([]byte(prompt))
	ctx, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()
	res, err := Exec(ctx, r, "true\n"+long, "\r", regexp.MustCompile(`root@\S+:\S*# $`), "",
		replayShell(r, "true\r\n"+prompt, kept+"\r\n"+kept[len("echo "):]+"\r\n"+prompt))
	if err != nil {
		t.Fatal(err)
	}
	if res.Output != kept[len("echo "):] {
		t.Fatalf("output = %q", res.Output)
	}
	if !strings.Contains(res.Warning, "echoed only 513 of the 538 characters") {
		t.Fatalf("warning = %q", res.Warning)
	}
}

// A flashing tool needs the serial port to itself: Suspend must close the
// port, keep it closed, and Run must open it again right after resume.
func TestConsoleSuspendLendsThePort(t *testing.T) {
	var (
		mu    sync.Mutex
		ports []*pipePort
	)
	opened := func() int {
		mu.Lock()
		defer mu.Unlock()
		return len(ports)
	}
	open := func() (Port, error) {
		pr, _ := io.Pipe()
		p := &pipePort{in: pr, closeCh: make(chan struct{})}
		mu.Lock()
		ports = append(ports, p)
		mu.Unlock()
		return p, nil
	}
	// A long retry interval: resuming must not wait for it.
	c := NewConsole(ConsoleOptions{Name: "uart0", Open: open, RetryInterval: time.Hour})
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	go c.Run(ctx)
	waitFor(t, func() bool { return c.Status().Connected })

	resume, err := c.Suspend(ctx, "the port is with the flashing tool")
	if err != nil {
		t.Fatal(err)
	}
	select {
	case <-ports[0].closeCh:
	default:
		t.Fatal("Suspend returned before the port was closed")
	}
	if st := c.Status(); st.Connected || st.LastError != "the port is with the flashing tool" {
		t.Fatalf("status while lent: %+v", st)
	}
	if err := c.Write([]byte("x")); !errors.Is(err, ErrNotConnected) {
		t.Fatalf("write while lent: %v", err)
	}
	if _, err := c.Suspend(ctx, "again"); err == nil {
		t.Fatal("the port was lent twice")
	}
	time.Sleep(50 * time.Millisecond)
	if n := opened(); n != 1 {
		t.Fatalf("the port was opened %d times while lent", n)
	}
	resume()
	resume() // harmless
	waitFor(t, func() bool { return c.Status().Connected })
	if st := c.Status(); st.LastError != "" || opened() != 2 {
		t.Fatalf("after resume: %+v, opened %d", st, opened())
	}

	// A console that is not running cannot let go of anything.
	idle := NewConsole(ConsoleOptions{Open: open})
	short, stop := context.WithTimeout(ctx, 50*time.Millisecond)
	defer stop()
	if _, err := idle.Suspend(short, "x"); err == nil {
		t.Fatal("Suspend on a console that does not run returned no error")
	}
	again, stop2 := context.WithTimeout(ctx, 50*time.Millisecond)
	defer stop2()
	if _, err := idle.Suspend(again, "x"); err == nil || strings.Contains(err.Error(), "already lent") {
		t.Fatalf("a failed Suspend left the console lent: %v", err)
	}
}

// TestConsoleStates covers what Status.State tells a person watching:
// opening the port is "connecting", not a failure, until ConnectTimeout
// has passed without success; a lost port is "reconnecting" for as long.
func TestConsoleStates(t *testing.T) {
	var (
		mu    sync.Mutex
		fail  error            // what the next opens return
		gate  chan struct{}    // when set, opens wait for it
		feeds []*io.PipeWriter // one per opened port
	)
	open := func() (Port, error) {
		mu.Lock()
		g, err := gate, fail
		mu.Unlock()
		if g != nil {
			<-g
		}
		if err != nil {
			return nil, err
		}
		pr, pw := io.Pipe()
		mu.Lock()
		feeds = append(feeds, pw)
		mu.Unlock()
		return &pipePort{in: pr, closeCh: make(chan struct{})}, nil
	}
	set := func(err error, g chan struct{}) {
		mu.Lock()
		fail, gate = err, g
		mu.Unlock()
	}
	state := func() string { return NewConsole(ConsoleOptions{}).Status().State }
	if s := state(); s != StateClosed {
		t.Fatalf("a console that does not run: %q", s)
	}
	early := NewConsole(ConsoleOptions{})
	early.Starting()
	if s := early.Status().State; s != StateConnecting {
		t.Fatalf("a console about to run: %q", s)
	}

	const timeout = 300 * time.Millisecond
	c := NewConsole(ConsoleOptions{Name: "uart0", Open: open, RetryInterval: 10 * time.Millisecond, ConnectTimeout: timeout})
	is := func(want string) func() bool { return func() bool { return c.Status().State == want } }

	// A slow open is "connecting", then "open".
	g := make(chan struct{})
	set(nil, g)
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() { c.Run(ctx); close(done) }()
	waitFor(t, is(StateConnecting))
	close(g)
	set(nil, nil)
	waitFor(t, is(StateOpen))
	if !c.Status().Connected {
		t.Fatal("open but not connected")
	}

	// Losing the port is "reconnecting" while the opens fail, with the
	// reason, and "failed" once the timeout has passed.
	set(errors.New("no such port"), nil)
	mu.Lock()
	_ = feeds[0].CloseWithError(errors.New("unplugged"))
	mu.Unlock()
	waitFor(t, func() bool { st := c.Status(); return st.State == StateReconnecting && st.LastError == "no such port" })
	start := time.Now()
	waitFor(t, is(StateFailed))
	if d := time.Since(start); d < timeout/2 {
		t.Fatalf("failed after %v, before the timeout of %v", d, timeout)
	}
	// It keeps trying, and recovers.
	set(nil, nil)
	waitFor(t, is(StateOpen))
	if st := c.Status(); st.LastError != "" {
		t.Fatalf("open with an error: %+v", st)
	}

	// Lent to a flashing tool: "paused"; afterwards "open" again.
	resume, err := c.Suspend(ctx, "the port is with esptool")
	if err != nil {
		t.Fatal(err)
	}
	if st := c.Status(); st.State != StatePaused || st.LastError != "the port is with esptool" {
		t.Fatalf("lent: %+v", st)
	}
	resume()
	waitFor(t, is(StateOpen))

	cancel()
	<-done
	if s := c.Status().State; s != StateClosed {
		t.Fatalf("after Run: %q", s)
	}

	// A port that never opens: "connecting" first, "failed" after the
	// timeout, never "reconnecting".
	c2 := NewConsole(ConsoleOptions{Open: func() (Port, error) { return nil, errors.New("access denied") },
		RetryInterval: 10 * time.Millisecond, ConnectTimeout: timeout})
	ctx2, cancel2 := context.WithCancel(context.Background())
	defer cancel2()
	go c2.Run(ctx2)
	waitFor(t, func() bool { st := c2.Status(); return st.State == StateConnecting && st.LastError == "access denied" })
	waitFor(t, func() bool { return c2.Status().State == StateFailed })
}

// Some devices' own prompt is ">", which looks like a shell's continuation
// prompt when the console's prompt pattern does not match it. A command that
// printed output before the ">" ran: the error must not say that nothing
// ran, and must say how to make ">" the prompt.
func TestExecWhenTheDevicesOwnPromptIsAngleBracket(t *testing.T) {
	old := contIdle
	contIdle = 50 * time.Millisecond
	defer func() { contIdle = old }()
	r := NewRing(8192)
	r.Write([]byte("boot done\r\n")) // the first call runs, the second finds ">"
	write := func(p []byte) error {
		cmd := strings.TrimRight(string(p), "\r\n")
		r.Write([]byte(cmd + "\r\nboard 0.1.0\r\n> "))
		return nil
	}
	var st ExecState
	run := func() error {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		_, err := ExecWith(ctx, r, "version", "\r", regexp.MustCompile(`root@\S+# $`), &st, false, write)
		return err
	}
	for i := range 2 {
		err := run()
		if !errors.Is(err, ErrContinuation) {
			t.Fatalf("call %d: err = %v, want ErrContinuation", i, err)
		}
		if strings.Contains(err.Error(), "Nothing ran") || !strings.Contains(err.Error(), "own prompt") {
			t.Errorf("call %d: %v", i, err)
		}
	}
}

// stuckPort takes no input, like a USB serial device whose firmware never
// reads: a write waits until the output is purged or the port is closed.
type stuckPort struct {
	pipePort
	wmu     sync.Mutex
	purge   chan struct{}
	purges  int
	written int
}

func (p *stuckPort) Write(b []byte) (int, error) {
	p.wmu.Lock()
	purge := p.purge
	p.wmu.Unlock()
	select {
	case <-purge:
		return 0, errors.New("the write was aborted")
	case <-p.closeCh:
		return 0, errors.New("port closed")
	}
}

func (p *stuckPort) ResetOutputBuffer() error {
	p.wmu.Lock()
	defer p.wmu.Unlock()
	p.purges++
	close(p.purge)
	p.purge = make(chan struct{})
	return nil
}

// A device that takes no input must not hang the console: the write gives
// up, aborts what is pending, and the next caller gets the same answer
// instead of waiting behind it.
func TestAWriteTheDeviceNeverTakesGivesUp(t *testing.T) {
	old := writeStall
	writeStall = 100 * time.Millisecond
	defer func() { writeStall = old }()
	pr, _ := io.Pipe()
	p := &stuckPort{pipePort: pipePort{in: pr, closeCh: make(chan struct{})}, purge: make(chan struct{})}
	c := NewConsole(ConsoleOptions{Name: "usb", Open: func() (Port, error) { return p, nil }, RetryInterval: 10 * time.Millisecond})
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	go c.Run(ctx)
	waitFor(t, func() bool { return c.Status().Connected })

	for i := 0; i < 2; i++ {
		done := make(chan error, 1)
		go func() { done <- c.Write([]byte("version\r")) }()
		select {
		case err := <-done:
			if !errors.Is(err, ErrNotTakingInput) || !strings.Contains(err.Error(), "not taking input") {
				t.Fatalf("write %d: %v", i, err)
			}
		case <-time.After(2 * time.Second):
			t.Fatalf("write %d still waits for the device", i)
		}
	}
	p.wmu.Lock()
	purges := p.purges
	p.wmu.Unlock()
	if purges != 2 {
		t.Errorf("pending output was aborted %d times, want 2", purges)
	}
}

// timeoutPort's driver gives up a write itself, as a Windows serial port
// with a write timeout does: the write returns, having sent nothing.
type timeoutPort struct {
	pipePort
	writes atomic.Int32
}

func (p *timeoutPort) Write([]byte) (int, error) { p.writes.Add(1); return 0, nil }

func TestAWriteThatSendsNothingIsNotRetried(t *testing.T) {
	pr, _ := io.Pipe()
	p := &timeoutPort{pipePort: pipePort{in: pr, closeCh: make(chan struct{})}}
	c := NewConsole(ConsoleOptions{Name: "usb", Open: func() (Port, error) { return p, nil }, RetryInterval: 10 * time.Millisecond})
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	go c.Run(ctx)
	waitFor(t, func() bool { return c.Status().Connected })
	start := time.Now()
	if err := c.Write([]byte("version\r")); !errors.Is(err, ErrNotTakingInput) {
		t.Fatalf("err = %v", err)
	}
	if d := time.Since(start); d > time.Second {
		t.Errorf("the write took %v", d)
	}
	if n := p.writes.Load(); n != 1 {
		t.Errorf("the port was written %d times", n)
	}
}
