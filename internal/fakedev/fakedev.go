//go:build !windows

// Package fakedev simulates a board on a pseudo terminal: a bootloader with a
// short autoboot countdown and a Linux shell behind it. Tests and demos use
// it instead of real hardware.
package fakedev

import (
	"bytes"
	"context"
	"fmt"
	"hash/crc32"
	"io"
	"os"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/creack/pty"
	"golang.org/x/term"

	"github.com/lyx10101010/embedded-benchhub/internal/xfer"
)

// Prompts printed by the simulated board.
const (
	BootPrompt  = "MT7628 # "
	ShellPrompt = "root@OpenWrt:/# "
	// CrashCommand makes Linux panic, and the board restart.
	CrashCommand = "echo c > /proc/sysrq-trigger"
	// coloredShellPrompt exercises escape-sequence stripping.
	coloredShellPrompt = "\x1b[1;32mroot@OpenWrt\x1b[0m:/# "
)

// Device is a simulated board.
type Device struct {
	master *os.File
	// Path is the serial device to open, for example /dev/pts/7.
	Path string
	// Countdown is the autoboot window.
	Countdown time.Duration

	mu    sync.Mutex
	mode  string // "boot", "uboot", "shell"
	line  []byte
	in    chan byte
	done  chan struct{}
	once  sync.Once
	boots int
	// off says the supply is cut. cut is closed when it is cut, back when
	// it returns.
	off  bool
	cut  chan struct{}
	back chan struct{}
	// loaded is the file the bootloader received last, and its name.
	loaded     []byte
	loadedName string
	// OldKermit makes loadb refuse long packets, as U-Boot 1.1.3 does.
	OldKermit bool
	// Login, if set, makes Linux ask for a login on the console after
	// every boot: Enter to activate it, then user name and password.
	Login *Credentials
	// user is the name typed at the login prompt.
	user string
}

// Credentials are a user name and password.
type Credentials struct {
	User, Password string
}

// LoginPrompt is what the board prints when it asks for the user name.
const LoginPrompt = "OpenWrt login: "

// Loaded returns the file the bootloader received last (loadb, loady).
func (d *Device) Loaded() (name string, data []byte) {
	d.mu.Lock()
	defer d.mu.Unlock()
	return d.loadedName, d.loaded
}

// Write sends bytes to the host; with Next it makes the board an
// xfer.Link for the bootloader's download commands.
func (d *Device) Write(p []byte) (int, error) { return d.master.Write(p) }

// Next returns the next byte from the host.
func (d *Device) Next(ctx context.Context, wait time.Duration) (byte, error) {
	select {
	case b := <-d.in:
		return b, nil
	default:
	}
	t := time.NewTimer(wait)
	defer t.Stop()
	select {
	case b := <-d.in:
		return b, nil
	case <-t.C:
		return 0, xfer.ErrTimeout
	case <-ctx.Done():
		return 0, ctx.Err()
	}
}

// deaf drops what the host sends for a while, as a bootloader that is busy
// printing does.
func (d *Device) deaf(t time.Duration) {
	for end := time.After(t); ; {
		select {
		case <-d.in:
		case <-end:
			return
		}
	}
}

// download runs loadb or loady until the file is in or the host gives up.
func (d *Device) download(cmd string) string {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Minute)
	defer cancel()
	go func() {
		select {
		case <-d.done:
		case <-d.supply():
		case <-ctx.Done():
		}
		cancel()
	}()
	var (
		name string
		data []byte
		err  error
	)
	if strings.HasPrefix(cmd, "loadb") {
		d.out("## Ready for binary (kermit) download to 0x80100000 at 57600 bps...\r\n")
		// While U-Boot prints that line it does not read its UART, and
		// what arrives meanwhile overruns the receive buffer.
		d.deaf(100 * time.Millisecond)
		name, data, err = xfer.ReceiveKermit(ctx, d, !d.OldKermit)
	} else {
		d.out("## Ready for binary (ymodem) download to 0x80100000 at 57600 bps...\r\n")
		name, data, err = xfer.ReceiveYmodem(ctx, d)
	}
	if err != nil {
		return "## Binary download aborted\r\n"
	}
	d.mu.Lock()
	d.loaded, d.loadedName = data, name
	d.mu.Unlock()
	// U-Boot is deaf again while it prints the result: a command typed
	// right after the last packet is lost.
	d.deaf(100 * time.Millisecond)
	return fmt.Sprintf("## Total Size      = 0x%08x = %d Bytes\r\n## Start Addr      = 0x80100000\r\n", len(data), len(data))
}

// New opens a pseudo terminal and returns the device. Call Start to power it
// on.
func New(countdown time.Duration) (*Device, error) {
	master, slave, err := pty.Open()
	if err != nil {
		return nil, err
	}
	// A real UART does not echo. Without this, what the board prints
	// before benchhub opens the port (devices start disconnected) would be
	// echoed back to it as typed input.
	if _, err := term.MakeRaw(int(slave.Fd())); err != nil {
		_ = master.Close()
		_ = slave.Close()
		return nil, err
	}
	if err := pollable(master); err != nil {
		_ = master.Close()
		_ = slave.Close()
		return nil, err
	}
	path := slave.Name()
	// The driver opens the slave by path; keeping our handle open as well
	// avoids an EIO on the master when the driver reconnects.
	d := &Device{
		master:    master,
		Path:      path,
		Countdown: countdown,
		in:        make(chan byte, 4096),
		done:      make(chan struct{}),
		cut:       make(chan struct{}),
	}
	go d.reader(slave)
	return d, nil
}

// pollable makes f's reads wait in the runtime's poller again. pty.Open
// calls f.Fd() on the master, which puts it into blocking mode, and a read
// blocked in the kernel is not woken by Close: the reader goroutine would
// sit in it for good, holding the master and the slave open, because our
// own slave handle keeps the master from ever reporting a hang-up.
func pollable(f *os.File) error {
	sc, err := f.SyscallConn()
	if err != nil {
		return err
	}
	var serr error
	if err := sc.Control(func(fd uintptr) { serr = syscall.SetNonblock(int(fd), true) }); err != nil {
		return err
	}
	return serr
}

// reader moves bytes typed by the host into the input channel.
func (d *Device) reader(slave *os.File) {
	defer slave.Close()
	buf := make([]byte, 256)
	for {
		n, err := d.master.Read(buf)
		for _, b := range buf[:n] {
			select {
			case d.in <- b:
			case <-d.done:
				return
			}
		}
		if err != nil {
			if err == io.EOF {
				time.Sleep(20 * time.Millisecond)
				continue
			}
			select {
			case <-d.done:
				return
			default:
				time.Sleep(20 * time.Millisecond)
			}
		}
	}
}

// Boots reports how many times the board has booted.
func (d *Device) Boots() int {
	d.mu.Lock()
	defer d.mu.Unlock()
	return d.boots
}

// Start powers the board on.
func (d *Device) Start() { go d.run() }

// Close powers the board off.
func (d *Device) Close() error {
	d.once.Do(func() { close(d.done) })
	return d.master.Close()
}

func (d *Device) out(s string) { _, _ = d.master.Write([]byte(s)) }

// SetPower cuts or restores the board's supply. A board without power
// prints nothing and forgets what was typed; it boots when power returns.
func (d *Device) SetPower(on bool) {
	d.mu.Lock()
	defer d.mu.Unlock()
	if on != d.off {
		return
	}
	d.off = !on
	if on {
		d.cut = make(chan struct{})
		close(d.back)
	} else {
		d.back = make(chan struct{})
		close(d.cut)
	}
}

// supply returns the channel that closes when the power is cut.
func (d *Device) supply() <-chan struct{} {
	d.mu.Lock()
	defer d.mu.Unlock()
	return d.cut
}

// waitPower blocks while the power is off. It returns false when the
// device is closed.
func (d *Device) waitPower() bool {
	d.mu.Lock()
	off, back := d.off, d.back
	d.mu.Unlock()
	if !off {
		return true
	}
	select {
	case <-back:
	case <-d.done:
		return false
	}
	for {
		select {
		case <-d.in:
		default:
			return true
		}
	}
}

func (d *Device) run() {
	for {
		if !d.waitPower() {
			return
		}
		if !d.boot() {
			return
		}
		if !d.interact() {
			return
		}
	}
}

// boot prints the bootloader banner and runs the countdown. It returns false
// when the device is closed.
func (d *Device) boot() bool {
	d.mu.Lock()
	d.boots++
	d.mode = "boot"
	d.mu.Unlock()
	d.out("\r\n\r\nU-Boot 1.1.3 (fake)\r\nBoard: Ralink APSoC DRAM:  128 MB\r\n")
	d.out("Please choose the operation: \r\n   1: Load system code to SDRAM via TFTP. \r\n   4: Entr boot command line interface.\r\n")
	d.out("\r\nHit any key to stop autoboot:  2 ")
	timer := time.NewTimer(d.Countdown)
	defer timer.Stop()
	cut := d.supply()
	for {
		select {
		case <-cut:
			return true
		case b := <-d.in:
			if b == '4' {
				d.out("\r\n\r\nYou choosed 4\r\n\r\n4: System Enter Boot Command Line Interface.\r\n\r\n" + BootPrompt)
				d.setMode("uboot")
				return true
			}
			if b >= '0' && b <= '9' {
				continue
			}
		case <-timer.C:
			d.out("\r\n\r\nStarting kernel ...\r\n\r\n")
			if d.Login != nil {
				d.out("[    9.100000] random: crng init done\r\nPlease press Enter to activate this console.\r\n")
				d.setMode("wake")
				return true
			}
			d.out("BusyBox v1.33.2 (fake) built-in shell (ash)\r\n\r\n" + coloredShellPrompt)
			d.setMode("shell")
			return true
		case <-d.done:
			return false
		}
	}
}

func (d *Device) setMode(m string) {
	d.mu.Lock()
	d.mode = m
	d.line = d.line[:0]
	d.mu.Unlock()
}

// interact echoes input and answers commands until a reboot.
func (d *Device) interact() bool {
	cut := d.supply()
	for {
		select {
		case <-d.done:
			return false
		case <-cut:
			return true
		case b := <-d.in:
			d.mu.Lock()
			mode := d.mode
			d.mu.Unlock()
			if mode == "wake" || mode == "user" || mode == "pass" {
				d.login(mode, b)
				continue
			}
			switch b {
			case '\r', '\n':
				cmd := strings.TrimSpace(string(d.line))
				d.line = d.line[:0]
				d.out("\r\n")
				if reboot := d.answer(mode, cmd); reboot {
					return true
				}
			case 0x03:
				d.line = d.line[:0]
				d.out("^C\r\n" + d.prompt(mode))
			case 0x7f, 0x08:
				if len(d.line) > 0 {
					d.line = d.line[:len(d.line)-1]
					d.out("\b \b")
				}
			case 0x17: // Ctrl-W deletes the word before the cursor, as in a shell
				n := len(d.line)
				for n > 0 && d.line[n-1] == ' ' {
					n--
				}
				for n > 0 && d.line[n-1] != ' ' {
					n--
				}
				d.out(strings.Repeat("\b \b", len(d.line)-n))
				d.line = d.line[:n]
			default:
				d.line = append(d.line, b)
				d.out(string([]byte{b}))
			}
		}
	}
}

// login handles one byte typed while the console asks for a login.
func (d *Device) login(mode string, b byte) {
	enter := b == '\r' || b == '\n'
	switch {
	case mode == "wake":
		if enter {
			d.out("\r\n" + LoginPrompt)
			d.setMode("user")
		}
	case !enter:
		d.line = append(d.line, b)
		if mode == "user" {
			d.out(string([]byte{b}))
		}
	case mode == "user":
		d.user = string(d.line)
		d.out("\r\nPassword: ")
		d.setMode("pass")
	default:
		if d.user == d.Login.User && string(d.line) == d.Login.Password {
			d.out("\r\n\r\nBusyBox v1.33.2 (fake) built-in shell (ash)\r\n\r\n" + coloredShellPrompt)
			d.setMode("shell")
			return
		}
		d.out("\r\nLogin incorrect\r\n" + LoginPrompt)
		d.setMode("user")
	}
}

func (d *Device) prompt(mode string) string {
	if mode == "uboot" {
		return BootPrompt
	}
	return coloredShellPrompt
}

// answer prints the reply to cmd. It returns true when the board reboots.
func (d *Device) answer(mode, cmd string) bool {
	var reply bytes.Buffer
	switch {
	case cmd == "":
	case cmd == "reset" && mode == "uboot", cmd == "reboot" && mode == "shell":
		if mode == "shell" {
			d.out("[   42.000000] reboot: Restarting system\r\n")
		}
		return true
	case mode == "shell" && cmd == CrashCommand:
		d.out("[   42.000000] sysrq: Trigger a crash\r\n[   42.000000] Kernel panic - not syncing: sysrq triggered crash\r\n" +
			"[   42.000000] CPU: 0 PID: 812 Comm: ash Not tainted 5.4.238 #0\r\n[   42.000000] Rebooting in 1 seconds..\r\n")
		return true
	case mode == "uboot" && cmd == "printenv":
		reply.WriteString("bootcmd=tftp\r\nbootdelay=2\r\nbaudrate=57600\r\nipaddr=10.0.0.1\r\n\r\nEnvironment size: 64/4092 bytes\r\n")
	case mode == "uboot" && (cmd == "loadb" || cmd == "loady" || strings.HasPrefix(cmd, "loadb ") || strings.HasPrefix(cmd, "loady ")):
		reply.WriteString(d.download(cmd))
	case mode == "uboot" && strings.HasPrefix(cmd, "crc32"):
		_, data := d.Loaded()
		fmt.Fprintf(&reply, "CRC32 for 80100000 ... %08x ==> %08x\r\n", 0x80100000+max(len(data), 1)-1, crc32.ChecksumIEEE(data))
	case mode == "uboot" && cmd == "version":
		reply.WriteString("U-Boot 1.1.3 (fake)\r\n")
	case mode == "shell" && cmd == "uname -a":
		reply.WriteString("Linux OpenWrt 5.4.238 #0 Tue Jan 1 00:00:00 2026 mips GNU/Linux\r\n")
	case mode == "shell" && strings.HasPrefix(cmd, "printf "):
		reply.WriteString(strings.TrimPrefix(cmd, "printf ")) // no newline, like printf
	case mode == "shell" && strings.HasPrefix(cmd, "echo "):
		reply.WriteString(strings.TrimPrefix(cmd, "echo ") + "\r\n")
	case mode == "shell" && strings.HasPrefix(cmd, "sleep "):
		// "sleep <seconds>; echo <text>": a command that takes a while, so
		// tests can act on the board meanwhile.
		secs, then, _ := strings.Cut(strings.TrimPrefix(cmd, "sleep "), ";")
		if n, err := strconv.ParseFloat(strings.TrimSpace(secs), 64); err == nil {
			select {
			case <-time.After(time.Duration(n * float64(time.Second))):
			case <-d.done:
				return false
			}
		}
		if text, ok := strings.CutPrefix(strings.TrimSpace(then), "echo "); ok {
			reply.WriteString(text + "\r\n")
		}
	case mode == "shell" && cmd == "seq":
		for i := 1; i <= 200; i++ {
			reply.WriteString(strings.Repeat("x", 70) + "\r\n")
		}
	default:
		if mode == "uboot" {
			reply.WriteString("Unknown command '" + cmd + "' - try 'help'\r\n")
		} else {
			reply.WriteString("-ash: " + cmd + ": not found\r\n")
		}
	}
	d.out(reply.String() + d.prompt(mode))
	return false
}
