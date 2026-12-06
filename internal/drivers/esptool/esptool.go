// Package esptool flashes Espressif chips over their serial port with
// Espressif's esptool, which the user installs. benchhub only finds the
// program, hands it the port and collects what it prints.
package esptool

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/lyx10101010/embedded-benchhub/internal/drivers/proc"
)

// DefaultBaud is the speed esptool writes at. The ROM loader of every
// supported chip takes it, and it is several times faster than 115200.
const DefaultBaud = 460800

// ErrNotFound means esptool is not installed where benchhub looks.
var ErrNotFound = errors.New("esptool not found: install it (pip install esptool) or set its path in the device's settings")

// Config says how to run esptool for one serial port.
type Config struct {
	// Program is the esptool executable or script; empty searches PATH.
	Program string
	// Port is the serial port, as the operating system names it.
	Port string
	// Chip is esptool's --chip value; empty lets esptool detect it.
	Chip string
	// Baud is the speed while writing (default DefaultBaud).
	Baud int

	// major is the installed esptool's major version, 0 when unknown.
	major int
}

// versions remembers the major version of each esptool command line, so
// that it is asked once and not before every flash.
var versions sync.Map

var versionRE = regexp.MustCompile(`(?m)^esptool(?:\.py)? v(\d+)\.`)

// majorVersion reads the major version from what "esptool version"
// prints, or 0.
func majorVersion(out string) int {
	m := versionRE.FindStringSubmatch(out)
	if m == nil {
		return 0
	}
	n, _ := strconv.Atoi(m[1])
	return n
}

// majorOf asks esptool for its version. A failure means 0, and the old
// names, which esptool 5 still takes.
func majorOf(ctx context.Context, argv []string) int {
	key := strings.Join(argv, "\x00")
	if v, ok := versions.Load(key); ok {
		return v.(int)
	}
	ctx, cancel := context.WithTimeout(ctx, 20*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, argv[0], append(argv[1:len(argv):len(argv)], "version")...)
	proc.HideWindow(cmd)
	out := &proc.Tail{Max: 4 << 10}
	cmd.Stdout, cmd.Stderr = out, out
	if err := proc.Run(cmd); err != nil {
		return 0
	}
	n := majorVersion(out.String())
	versions.Store(key, n)
	return n
}

// Part is one file and the flash offset it goes to.
type Part struct {
	File    string
	Address uint64
}

// lookPath is exec.LookPath, replaced in tests.
var lookPath = proc.LookPath

// Find returns the command line that starts esptool: the configured
// program, or esptool from PATH, or the Python module.
func Find(program string) ([]string, error) {
	if program != "" {
		if _, err := os.Stat(program); err != nil {
			return nil, fmt.Errorf("esptool at %s: %w", program, err)
		}
		if strings.EqualFold(filepath.Ext(program), ".py") {
			py, err := python()
			if err != nil {
				return nil, fmt.Errorf("%s needs Python: %w", program, err)
			}
			return []string{py, program}, nil
		}
		return []string{program}, nil
	}
	for _, name := range []string{"esptool", "esptool.py"} {
		if p, err := lookPath(name); err == nil {
			return []string{p}, nil
		}
	}
	// Installed with pip but its script folder is not on PATH.
	if py, err := python(); err == nil {
		probe := exec.Command(py, "-m", "esptool", "version")
		proc.HideWindow(probe)
		if proc.Run(probe) == nil {
			return []string{py, "-m", "esptool"}, nil
		}
	}
	return nil, ErrNotFound
}

func python() (string, error) {
	for _, name := range []string{"python3", "python"} {
		if p, err := lookPath(name); err == nil {
			return p, nil
		}
	}
	return "", errors.New("python not found")
}

// Args builds esptool's arguments. With parts it writes them (after
// erasing the whole flash when eraseAll is set); without parts and with
// eraseAll it only erases. The chip is left in the bootloader: benchhub
// resets it itself once the console is open again, so that the start of
// the boot log is not lost.
func (c Config) Args(parts []Part, eraseAll bool) ([]string, error) {
	if c.Port == "" {
		return nil, errors.New("no serial port")
	}
	if len(parts) == 0 && !eraseAll {
		return nil, errors.New("nothing to flash: give at least one file")
	}
	baud := c.Baud
	if baud <= 0 {
		baud = DefaultBaud
	}
	chip := c.Chip
	if chip == "" {
		chip = "auto"
	}
	// esptool 5 spells its commands and choices with hyphens, and warns
	// about the old names on every run.
	sep := "_"
	if c.major >= 5 {
		sep = "-"
	}
	args := []string{"--chip", chip, "--port", c.Port, "--baud", fmt.Sprint(baud),
		"--before", "default" + sep + "reset", "--after", "no" + sep + "reset"}
	if len(parts) == 0 {
		return append(args, "erase"+sep+"flash"), nil
	}
	args = append(args, "write"+sep+"flash")
	if eraseAll {
		args = append(args, "--erase-all")
	}
	for _, p := range parts {
		if p.File == "" {
			return nil, errors.New("a file to flash has no path")
		}
		args = append(args, fmt.Sprintf("0x%x", p.Address), p.File)
	}
	return args, nil
}

// Flash runs esptool and returns what it printed. The serial port must
// be closed by everyone else while it runs.
func (c Config) Flash(ctx context.Context, parts []Part, eraseAll bool) (string, error) {
	if _, err := c.Args(parts, eraseAll); err != nil {
		return "", err
	}
	argv, err := Find(c.Program)
	if err != nil {
		return "", err
	}
	c.major = majorOf(ctx, argv)
	args, err := c.Args(parts, eraseAll)
	if err != nil {
		return "", err
	}
	argv = append(argv, args...)
	cmd := exec.CommandContext(ctx, argv[0], argv[1:]...)
	proc.HideWindow(cmd)
	// esptool redraws its progress line with carriage returns.
	out := &proc.Tail{Max: 256 << 10}
	cmd.Stdout, cmd.Stderr = out, out
	cmd.WaitDelay = 2 * time.Second
	err = proc.Run(cmd)
	log := clean(out.String())
	if ctx.Err() != nil {
		return log, context.Cause(ctx)
	}
	if err != nil {
		return log, fmt.Errorf("esptool failed (%v): %s", err, proc.LastLines(log, 3))
	}
	return log, nil
}

// clean keeps the last state of each line esptool redrew in place, and
// of each run of progress lines: without a terminal, esptool 5 prints
// every step of its progress bar on a line of its own, dozens per file,
// which would crowd the result an agent reads.
func clean(s string) string {
	s = strings.ReplaceAll(s, "\r\n", "\n")
	var out []string
	for _, l := range strings.Split(s, "\n") {
		if j := strings.LastIndex(strings.TrimRight(l, "\r"), "\r"); j >= 0 {
			l = l[j+1:]
		}
		l = strings.TrimRight(l, "\r \t")
		if n := len(out); n > 0 && progress(l) && progress(out[n-1]) {
			out[n-1] = l
			continue
		}
		out = append(out, l)
	}
	return strings.TrimSpace(strings.Join(out, "\n"))
}

// progress says whether a line is a step of esptool's progress bar.
func progress(l string) bool {
	for _, p := range []string{"Writing at 0x", "Reading at 0x", "Erasing at 0x"} {
		if strings.HasPrefix(l, p) {
			return true
		}
	}
	return false
}

// Reset restarts the chip into its firmware the way esptool's "hard
// reset" does: a pulse on RTS, which the usual auto-reset circuit (and
// the USB port built into newer chips) turns into a pulse on the chip's
// enable pin. DTR stays released so the chip does not enter the
// bootloader. set changes the lines of the open port; nil leaves a line
// alone.
func Reset(set func(dtr, rts *bool) error) error {
	on, off := true, false
	if err := set(&off, &on); err != nil {
		return err
	}
	time.Sleep(100 * time.Millisecond)
	return set(&off, &off)
}
