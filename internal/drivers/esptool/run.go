package esptool

import (
	"bytes"
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/lyx10101010/embedded-benchhub/internal/drivers/proc"
)

// The programs Run starts. Both come with Espressif's esptool package.
const (
	ProgramEsptool  = "esptool"
	ProgramEspefuse = "espefuse"
)

// Programs lists what Run starts, the default first.
var Programs = []string{ProgramEsptool, ProgramEspefuse}

// Limits on what Run takes and gives back.
const (
	// MaxArgs caps the arguments of one run.
	MaxArgs = 256
	// MaxOutputs caps the files one run gives back.
	MaxOutputs = 32
	// MaxOutputBytes caps what the files of one run hold together; a file
	// past it is named but its content is not kept.
	MaxOutputBytes = 64 << 20
	maxArgLen      = 4 << 10
	maxNameLen     = 255
)

// ErrEspefuseNotFound means espefuse is not installed where benchhub
// looks.
var ErrEspefuseNotFound = errors.New("espefuse not found: it comes with esptool (pip install esptool); put it on PATH or next to the esptool set in the device's settings")

// Input is a file Run puts in the tool's folder under Name.
type Input struct {
	Name string
	// File is where the file is now.
	File string
}

// Output is a file the tool wrote, or changed, in its folder.
type Output struct {
	Name string
	Size int64
	// Data is the content; nil when the file did not fit MaxOutputBytes.
	Data []byte
}

var (
	// driveRE is a Windows drive at the start of a value: "C:x" is a file
	// in the current folder of drive C, wherever that is.
	driveRE = regexp.MustCompile(`^[A-Za-z]:`)
	// deviceRE is a name that Windows opens as a device in every folder,
	// with any extension: "COM3.bin" is the serial port.
	deviceRE = regexp.MustCompile(`^(CON|PRN|AUX|NUL|CONIN\$|CONOUT\$|CLOCK\$|(COM|LPT)[0-9¹²³]+)$`)
)

// loadable are the extensions of files a program may load or start from
// its current folder: Python modules and path files, libraries and
// programs. A run's folder holds files of the agent's choosing, so none
// of them may be one of these.
var loadable = map[string]bool{
	"py": true, "pyc": true, "pyo": true, "pyd": true, "pyw": true, "pyz": true, "pth": true,
	"so": true, "dll": true, "dylib": true,
	"exe": true, "com": true, "bat": true, "cmd": true, "ps1": true, "sh": true,
}

// CheckArgs refuses arguments that reach beyond the console's port and
// the run's own folder. benchhub gives the port, so the agent's may not
// name another (a board someone else holds). Files are named by their
// name alone and live in the run's folder, so no argument is a path, a
// drive, a Windows device, or a file a program would load or run; and no
// arguments come from a file (@file). espefuse's execute_scripts runs
// Python on the bench PC and is refused too. Everything else reaches the
// tool unchanged: the agent drives esptool and espefuse as it likes.
func CheckArgs(args []string) error {
	if len(args) > MaxArgs {
		return fmt.Errorf("more than %d arguments", MaxArgs)
	}
	for _, a := range args {
		if err := checkArg(a); err != nil {
			return fmt.Errorf("argument %q: %w", shorten(a), err)
		}
	}
	return nil
}

func checkArg(a string) error {
	switch {
	case len(a) > maxArgLen:
		return fmt.Errorf("longer than %d bytes", maxArgLen)
	case strings.ContainsRune(a, 0):
		return errors.New("holds a NUL byte")
	case portOption(a):
		return errors.New("benchhub gives the console's own serial port: leave --port out")
	case shortCluster(a, 'p'):
		return errors.New("-p sets the serial port, which benchhub gives itself; write each short option apart, or use its long name (write_flash's -p is --no-progress)")
	case strings.HasPrefix(a, "@"):
		return errors.New("arguments from a file (@file) are not taken: give them in args")
	case strings.ContainsAny(a, `/\`):
		return errors.New("paths are not taken: name a file by its name alone; the run's files are in its own folder")
	case a == "execute_scripts" || a == "execute-scripts":
		return errors.New("execute_scripts runs Python scripts on the bench PC and is not taken: give the commands in args")
	}
	for _, v := range values(a) {
		if err := checkValue(v); err != nil {
			return err
		}
	}
	return nil
}

func checkValue(v string) error {
	if driveRE.MatchString(v) {
		return errors.New("drives are not taken: name a file by its name alone")
	}
	base := strings.ToUpper(v)
	if i := strings.IndexAny(base, ".:"); i >= 0 {
		base = base[:i]
	}
	if deviceRE.MatchString(strings.TrimRight(base, " ")) {
		return errors.New("this name is a device of Windows, not a file")
	}
	if i := strings.LastIndexByte(v, '.'); i >= 0 && loadable[strings.ToLower(v[i+1:])] {
		return fmt.Errorf("a file named *%s could be loaded or run on the bench PC: give it another name", v[i:])
	}
	return nil
}

// values are what an argument may name a file with: itself, what follows
// "=" in a long option, and what follows a short option it is attached
// to ("-oout.bin").
func values(a string) []string {
	out := []string{a}
	switch {
	case strings.HasPrefix(a, "--"):
		if _, v, ok := strings.Cut(a, "="); ok {
			out = append(out, v)
		}
	case strings.HasPrefix(a, "-") && len(a) > 2:
		out = append(out, a[2:])
	}
	return out
}

// portOption says whether a is esptool's or espefuse's --port: Python's
// argparse takes any prefix of a long option that names only it, and
// "--p" did in esptool before --port-filter came.
func portOption(a string) bool {
	return longOption(a, "--port", len("--p"))
}

// longOption says whether a is the long option name, or a prefix of it
// at least min long, alone or with "=value".
func longOption(a, name string, min int) bool {
	if !strings.HasPrefix(a, "--") {
		return false
	}
	n, _, _ := strings.Cut(a, "=")
	return len(n) >= min && strings.HasPrefix(name, n)
}

// shortCluster says whether a is a group of short options that holds
// letter: argparse reads "-tp COM3" as "-t -p COM3", and "-pCOM3" as
// "-p COM3".
func shortCluster(a string, letter byte) bool {
	if len(a) < 2 || a[0] != '-' || a[1] == '-' {
		return false
	}
	for i := 1; i < len(a); i++ {
		c := a[i]
		if !(c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z') {
			return false
		}
		if c == letter {
			return true
		}
	}
	return false
}

// hasOption says whether args give the option name (long, or its
// argparse prefix of at least min) or its short form.
func hasOption(args []string, long string, min int, short byte) bool {
	for _, a := range args {
		if longOption(a, long, min) || len(a) >= 2 && a[0] == '-' && a[1] == short {
			return true
		}
	}
	return false
}

// CheckName refuses a file name that is not a plain name in the run's
// folder, for the same reasons as CheckArgs.
func CheckName(name string) error {
	switch {
	case name == "" || name == "." || name == "..":
		return fmt.Errorf("invalid file name %q", name)
	case len(name) > maxNameLen:
		return fmt.Errorf("file name longer than %d bytes", maxNameLen)
	case strings.ContainsAny(name, "/\\\x00"):
		return fmt.Errorf("file name %q: give a name, not a path", name)
	case strings.HasPrefix(name, "-") || strings.HasPrefix(name, "@"):
		return fmt.Errorf("file name %q would read as an option", name)
	case strings.HasSuffix(name, ".") || strings.HasSuffix(name, " "):
		// Windows drops them, so two names would be one file.
		return fmt.Errorf("file name %q ends in a dot or a space", name)
	}
	if err := checkValue(name); err != nil {
		return fmt.Errorf("file name %q: %w", name, err)
	}
	return nil
}

func shorten(a string) string {
	if len(a) > 80 {
		return a[:80] + "..."
	}
	return a
}

// FindProgram returns the command line that starts program: esptool as
// Find finds it, espefuse as FindEspefuse does. esptool is the configured
// program, if any.
func FindProgram(program, esptool string) ([]string, error) {
	switch program {
	case ProgramEsptool, "":
		return Find(esptool)
	case ProgramEspefuse:
		return FindEspefuse(esptool)
	}
	return nil, fmt.Errorf("unknown program %q: use %s", program, strings.Join(Programs, " or "))
}

// FindEspefuse returns the command line that starts espefuse: the one
// next to the configured esptool, as pip and Espressif's release
// archives install them, or espefuse from PATH, or the Python module.
func FindEspefuse(esptool string) ([]string, error) {
	if esptool != "" {
		ext := filepath.Ext(esptool)
		p := filepath.Join(filepath.Dir(esptool), "espefuse"+ext)
		if st, err := os.Stat(p); err == nil && st.Mode().IsRegular() {
			if strings.EqualFold(ext, ".py") {
				py, err := python()
				if err != nil {
					return nil, fmt.Errorf("%s needs Python: %w", p, err)
				}
				return []string{py, p}, nil
			}
			return []string{p}, nil
		}
	}
	for _, name := range []string{"espefuse", "espefuse.py"} {
		if p, err := lookPath(name); err == nil {
			return []string{p}, nil
		}
	}
	if py, err := python(); err == nil {
		probe := exec.Command(py, "-m", "espefuse", "--help")
		proc.HideWindow(probe)
		if proc.Run(probe) == nil {
			return []string{py, "-m", "espefuse"}, nil
		}
	}
	return nil, ErrEspefuseNotFound
}

// runArgs puts benchhub's arguments before the agent's: the port always,
// and the device's chip and (for esptool) speed unless args give their
// own. Global options come before the command in both programs.
func (c Config) runArgs(program string, args []string) []string {
	out := []string{"--port", c.Port}
	if c.Chip != "" && !hasOption(args, "--chip", len("--ch"), 'c') {
		out = append(out, "--chip", c.Chip)
	}
	if program == ProgramEsptool && !hasOption(args, "--baud", len("--ba"), 'b') {
		baud := c.Baud
		if baud <= 0 {
			baud = DefaultBaud
		}
		out = append(out, "--baud", strconv.Itoa(baud))
	}
	return append(out, args...)
}

// Run starts program (esptool or espefuse) on the port with args, in a
// folder of its own that holds the inputs, and returns what it printed
// and the files it wrote or changed there. The folder is removed
// afterwards. The serial port must be closed by everyone else while it
// runs.
func (c Config) Run(ctx context.Context, program string, args []string, inputs []Input) (string, []Output, error) {
	if c.Port == "" {
		return "", nil, errors.New("no serial port")
	}
	if program == "" {
		program = ProgramEsptool
	}
	if err := CheckArgs(args); err != nil {
		return "", nil, err
	}
	seen := map[string]bool{}
	for _, in := range inputs {
		if err := CheckName(in.Name); err != nil {
			return "", nil, err
		}
		key := strings.ToLower(in.Name)
		if seen[key] {
			return "", nil, fmt.Errorf("two files are named %s", in.Name)
		}
		seen[key] = true
	}
	argv, err := FindProgram(program, c.Program)
	if err != nil {
		return "", nil, err
	}
	dir, err := os.MkdirTemp("", "benchhub-"+program+"-")
	if err != nil {
		return "", nil, err
	}
	defer os.RemoveAll(dir)
	before := map[string][sha256.Size]byte{}
	for _, in := range inputs {
		sum, err := place(filepath.Join(dir, in.Name), in.File)
		if err != nil {
			return "", nil, fmt.Errorf("%s: %w", in.Name, err)
		}
		before[in.Name] = sum
	}

	argv = append(argv, c.runArgs(program, args)...)
	cmd := exec.CommandContext(ctx, argv[0], argv[1:]...)
	cmd.Dir = dir
	// A Python that runs esptool as a module would import from its
	// current folder first; 3.11 and later leave it out with this.
	cmd.Env = append(os.Environ(), "PYTHONSAFEPATH=1")
	proc.HideWindow(cmd)
	out := &proc.Tail{Max: 256 << 10}
	cmd.Stdout, cmd.Stderr = out, out
	cmd.WaitDelay = 2 * time.Second
	err = proc.Run(cmd)
	log := clean(out.String())
	outputs := collect(dir, before)
	if ctx.Err() != nil {
		return log, outputs, context.Cause(ctx)
	}
	if err != nil {
		return log, outputs, fmt.Errorf("%s failed (%v): %s", program, err, proc.LastLines(log, 3))
	}
	return log, outputs, nil
}

// place copies the file at src to dst, which must not exist, and returns
// its hash.
func place(dst, src string) ([sha256.Size]byte, error) {
	var sum [sha256.Size]byte
	in, err := os.Open(src)
	if err != nil {
		return sum, err
	}
	defer in.Close()
	out, err := os.OpenFile(dst, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o644)
	if err != nil {
		return sum, err
	}
	h := sha256.New()
	_, err = io.Copy(io.MultiWriter(out, h), in)
	if cerr := out.Close(); err == nil {
		err = cerr
	}
	copy(sum[:], h.Sum(nil))
	return sum, err
}

// collect reads the files of dir that are not an input as it was put
// there, in name order, up to MaxOutputs files and MaxOutputBytes.
func collect(dir string, inputs map[string][sha256.Size]byte) []Output {
	entries, err := os.ReadDir(dir)
	if err != nil {
		return nil
	}
	sort.Slice(entries, func(i, j int) bool { return entries[i].Name() < entries[j].Name() })
	var out []Output
	budget := int64(MaxOutputBytes)
	for _, e := range entries {
		if len(out) == MaxOutputs {
			break
		}
		info, err := e.Info()
		if err != nil || !info.Mode().IsRegular() {
			continue
		}
		o := Output{Name: e.Name(), Size: info.Size()}
		if o.Size <= budget {
			data, err := os.ReadFile(filepath.Join(dir, o.Name))
			if err != nil {
				continue
			}
			if sum, ok := inputs[o.Name]; ok && sha256.Sum256(data) == sum {
				continue
			}
			o.Data, o.Size = data, int64(len(data))
			budget -= o.Size
		} else if _, ok := inputs[o.Name]; ok && !changedLarge(filepath.Join(dir, o.Name), inputs[o.Name]) {
			continue
		}
		out = append(out, o)
	}
	return out
}

// changedLarge says whether a file too large to keep differs from the
// input it was, hashing it without reading it whole.
func changedLarge(path string, sum [sha256.Size]byte) bool {
	f, err := os.Open(path)
	if err != nil {
		return true
	}
	defer f.Close()
	h := sha256.New()
	if _, err := io.Copy(h, f); err != nil {
		return true
	}
	return !bytes.Equal(h.Sum(nil), sum[:])
}
