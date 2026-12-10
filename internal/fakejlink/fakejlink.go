// Package fakejlink imitates the two SEGGER J-Link programs benchhub uses,
// so the J-Link driver can be tested without a probe:
//
//   - J-Link GDB Server: a GDB remote-protocol stub with 1 MiB of flash at
//     0x0, 256 KiB of RAM at 0x20000000 and Cortex-M registers, plus an RTT
//     telnet port that prints a tick line every 200 ms while the CPU runs and
//     echoes what it receives;
//   - J-Link Commander: runs a command file (loadfile, erase, r, h, g, sleep,
//     exit); loadfile and erase change a flash image file that the GDB
//     server serves, so "flash, then read memory" round-trips;
//   - Nordic's nrfutil: "device program" (Intel HEX only, like the real
//     one), "device erase" and "device reset", on the same flash image;
//     like the real one, it reports progress through a pipe only with
//     --json.
//
// The flash image and a command log live in the directory named by the
// environment variable BENCHHUB_FAKE_JLINK_STATE.
package fakejlink

import (
	"bufio"
	"bytes"
	"cmp"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"os"
	"os/signal"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/lyx10101010/embedded-benchhub/internal/firmware"
)

// Environment variables.
const (
	// EnvMode makes a test binary act as a fake tool (any non-empty value).
	EnvMode = "BENCHHUB_FAKE_JLINK"
	// EnvState names the directory holding the flash image and log.
	EnvState = "BENCHHUB_FAKE_JLINK_STATE"
)

const (
	flashSize = 1 << 20
	ramBase   = 0x20000000
	ramSize   = 256 << 10
	// netFlashBase is where the nRF5340's network core flash starts, and
	// netFlashSize its size.
	netFlashBase = 0x01000000
	netFlashSize = 256 << 10
)

// Serial is the serial number the fake J-Link reports, as "S/N: …" in
// the GDB server's output, until SetSerial changes it.
const Serial = "000000123"

func serialPath() string { return filepath.Join(stateDir(), "serial") }

// SetSerial makes the fake J-Link report sn from now on, as if another
// probe had been plugged in. A server told to select another probe
// (-select USB=…) then fails, as the real one does.
func SetSerial(sn string) error { return os.WriteFile(serialPath(), []byte(sn), 0o644) }

// serial is the serial number the fake J-Link reports now.
func serial() string {
	if b, err := os.ReadFile(serialPath()); err == nil {
		return string(b)
	}
	return Serial
}

func hangPath(core string) string { return filepath.Join(stateDir(), "hang-"+core) }

// HangConnecting makes the GDB servers of the core that device selects
// stop at "Connecting to target..." until they are interrupted, the way
// the real one hangs on a core that does not answer. off false ends that.
func HangConnecting(device string, on bool) error {
	p := hangPath(coreOf(device))
	if !on {
		if err := os.Remove(p); err != nil && !os.IsNotExist(err) {
			return err
		}
		return nil
	}
	return os.WriteFile(p, nil, 0o644)
}

// OverlapMark starts the log line the fake writes when a flasher finds a
// GDB server still using the probe, or a GDB server starts while another
// runs: flashing must stop every server first, and the cores of one
// J-Link take turns. The real J-Link lets two servers share it, but then
// RTT works in one of them only, and one connecting to a locked nRF5340
// core erases the whole chip.
const OverlapMark = "overlap:"

// ForceOffAddr is the nRF5340 application core's RESET.NETWORK.FORCEOFF
// register; the fake's main core reads 1 there while HoldOff holds the
// network core off.
const ForceOffAddr = 0x50005614

// coreOf names the core of an nRF5340 that a J-Link device name selects:
// "net" for the network core, "main" for any other device.
func coreOf(device string) string {
	if strings.HasSuffix(strings.ToUpper(device), "_NET") {
		return "net"
	}
	return "main"
}

// imagePathOf is the flash image of a core; the main core's is the one
// every other fake tool uses.
func imagePathOf(core string) string {
	if core == "net" {
		return filepath.Join(stateDir(), "flash-net.bin")
	}
	return imagePath()
}

// flashOf returns where a core's flash starts and how big it is.
func flashOf(core string) (base uint64, size int) {
	if core == "net" {
		return netFlashBase, netFlashSize
	}
	return 0, flashSize
}

func loadImageOf(core string) []byte {
	_, size := flashOf(core)
	img, err := os.ReadFile(imagePathOf(core))
	if err != nil || len(img) != size {
		img = make([]byte, size)
		for i := range img {
			img[i] = 0xff
		}
	}
	return img
}

func heldOffPath(core string) string { return filepath.Join(stateDir(), "held-off-"+core) }

// HoldOff makes the core that device selects unreachable, as the nRF5340's
// network core is while the application core holds it off: its GDB server
// cannot connect and exits. off false makes it reachable again.
func HoldOff(device string, off bool) error {
	p := heldOffPath(coreOf(device))
	if !off {
		if err := os.Remove(p); err != nil && !os.IsNotExist(err) {
			return err
		}
		return nil
	}
	return os.WriteFile(p, nil, 0o644)
}

func serversDir() string { return filepath.Join(stateDir(), "servers") }

// registerServer notes a running GDB server, for runningServer; the
// returned function removes the note.
func registerServer(device string) func() {
	_ = os.MkdirAll(serversDir(), 0o755)
	p := filepath.Join(serversDir(), strconv.Itoa(os.Getpid()))
	_ = os.WriteFile(p, []byte(device), 0o644)
	return func() { _ = os.Remove(p) }
}

// runningServer returns the device of a GDB server that is still running,
// if any. A server that was killed leaves its note behind, so the process
// is checked too.
func runningServer() (string, bool) {
	entries, _ := os.ReadDir(serversDir())
	for _, e := range entries {
		pid, err := strconv.Atoi(e.Name())
		if err != nil {
			continue
		}
		proc, err := os.FindProcess(pid)
		if err != nil || proc.Signal(syscall.Signal(0)) != nil {
			continue
		}
		device, _ := os.ReadFile(filepath.Join(serversDir(), e.Name()))
		return string(device), true
	}
	return "", false
}

// refuseOverlap fails a flasher, as the real J-Link software would, while a
// GDB server has the probe.
func refuseOverlap() bool {
	device, ok := runningServer()
	if !ok {
		return false
	}
	logf("%s %s", OverlapMark, device)
	fmt.Printf("ERROR: Cannot connect to J-Link: in use by J-Link GDB Server (%s)\n", device)
	return true
}

// Main dispatches on the program name: names containing "GDBServer" run the
// J-Link GDB server, "openocd" runs OpenOCD, "nrfutil" runs nrfutil, other
// names run the commander. It
// returns the exit code.
func Main(args []string) int {
	name := filepath.Base(args[0])
	switch {
	case strings.Contains(name, "GDBServer"):
		return gdbServer(args[1:])
	case strings.HasPrefix(strings.ToLower(name), "openocd"):
		return openocd(args[1:])
	case strings.HasPrefix(strings.ToLower(name), "nrfutil"):
		return nrfutil(args[1:])
	}
	return commander(args[1:])
}

func stateDir() string {
	if d := os.Getenv(EnvState); d != "" {
		return d
	}
	return os.TempDir()
}

func imagePath() string { return filepath.Join(stateDir(), "flash.bin") }

func blankPath() string { return filepath.Join(stateDir(), "blank") }

// BlankChip makes the simulated OpenOCD's chip start without firmware
// that has an RTT control block, as a new board. Programming an image
// that contains "SEGGER RTT" gives it one, at that string's place.
func BlankChip() error { return os.WriteFile(blankPath(), nil, 0o644) }

// rttID is what OpenOCD searches for to find the RTT control block.
var rttID = []byte("SEGGER RTT")

// LogPath is the file both fake tools append their actions to.
func LogPath() string { return filepath.Join(stateDir(), "jlink.log") }

func logf(format string, args ...any) {
	f, err := os.OpenFile(LogPath(), os.O_WRONLY|os.O_CREATE|os.O_APPEND, 0o644)
	if err != nil {
		return
	}
	defer f.Close()
	fmt.Fprintf(f, format+"\n", args...)
}

func loadImage() []byte {
	img, err := os.ReadFile(imagePath())
	if err != nil || len(img) != flashSize {
		img = make([]byte, flashSize)
		for i := range img {
			img[i] = 0xff
		}
	}
	return img
}

// flags parses "-name value" pairs (case-insensitive names).
func flags(args []string) map[string]string {
	m := map[string]string{}
	for i := 0; i < len(args); i++ {
		if strings.HasPrefix(args[i], "-") {
			key := strings.ToLower(strings.TrimLeft(args[i], "-"))
			if i+1 < len(args) && !strings.HasPrefix(args[i+1], "-") {
				m[key] = args[i+1]
				i++
			} else {
				m[key] = ""
			}
		}
	}
	return m
}

// ---- J-Link Commander ----------------------------------------------------

func commander(args []string) int {
	f := flags(args)
	fmt.Println("SEGGER J-Link Commander V8.00 (fake)")
	if f["device"] == "" {
		fmt.Println("ERROR: no device given")
		return 1
	}
	if f["device"] == "UNKNOWN_CHIP" {
		fmt.Println("ERROR: Unknown device")
		return 1
	}
	if refuseOverlap() {
		return 1
	}
	core := coreOf(f["device"])
	base, size := flashOf(core)
	logf("commander device=%s usb=%s", f["device"], f["usb"])
	fmt.Printf("Device \"%s\" selected.\nConnecting to target via %s\nConnected to target\n", strings.ToUpper(f["device"]), f["if"])
	script, err := os.ReadFile(f["commandfile"])
	if err != nil {
		fmt.Println("ERROR: cannot open command file")
		return 1
	}
	img := loadImageOf(core)
	for _, line := range strings.Split(string(script), "\n") {
		line = strings.TrimSpace(line)
		if line == "" {
			continue
		}
		fields := strings.Fields(line)
		cmd := strings.ToLower(fields[0])
		fmt.Printf("J-Link>%s\n", line)
		switch cmd {
		case "r", "h", "g", "sleep", "connect":
			logf("commander %s", line)
		case "erase":
			for i := range img {
				img[i] = 0xff
			}
			logf("commander erase")
			fmt.Println("Erasing device...\nErasing done.")
		case "loadfile":
			path := strings.Trim(strings.Join(fields[1:2], ""), "\"")
			if len(fields) > 1 && strings.HasPrefix(fields[1], "\"") {
				rest := strings.SplitN(line, "\"", 3)
				path = rest[1]
				fields = append([]string{"loadfile", path}, strings.Fields(rest[2])...)
			}
			data, err := os.ReadFile(path)
			if err != nil {
				fmt.Printf("ERROR: Could not open file %s\n", path)
				return 1
			}
			addr := base
			if strings.EqualFold(filepath.Ext(path), ".bin") && len(fields) > 2 {
				addr, _ = strconv.ParseUint(strings.TrimPrefix(fields[2], "0x"), 16, 32)
			}
			if addr < base || addr-base+uint64(len(data)) > uint64(size) {
				fmt.Println("ERROR: data does not fit into flash")
				return 1
			}
			copy(img[addr-base:], data)
			logf("commander loadfile %s at 0x%x (%d bytes)", filepath.Base(path), addr, len(data))
			fmt.Printf("Downloading file [%s]...\nO.K.\n", path)
		case "exit", "q":
			if err := os.WriteFile(imagePathOf(core), img, 0o644); err != nil {
				fmt.Println("ERROR:", err)
				return 1
			}
			fmt.Println("Script processing completed.")
			return 0
		default:
			fmt.Printf("ERROR: Unknown command %q\n", cmd)
			return 1
		}
	}
	_ = os.WriteFile(imagePathOf(core), img, 0o644)
	return 0
}

// ---- nrfutil ----------------------------------------------------------------

func nrfutil(args []string) int {
	if len(args) < 2 || args[0] != "device" {
		fmt.Fprintln(os.Stderr, "Error: unknown command")
		return 2
	}
	f := flags(args[2:])
	sn := f["serial-number"]
	_, asJSON := f["json"]
	// Like the real nrfutil: with --json each task prints task_begin,
	// task_progress and task_end lines; without it, progress shows only on
	// a terminal, so a successful run prints nothing through a pipe.
	emit := func(kind string, data map[string]any) {
		if asJSON {
			b, _ := json.Marshal(map[string]any{"type": kind, "data": data})
			fmt.Println(string(b))
		}
	}
	var task map[string]any
	// Like the real one, a task is described by the probe's serial number.
	begin := func(name string) {
		task = map[string]any{"id": "1", "name": name, "description": sn, "data": map[string]any{"serialNumber": sn}}
		emit("task_begin", map[string]any{"task": task})
		emit("task_progress", map[string]any{"task": task, "progress": map[string]any{"progressPercentage": 50}})
	}
	fail := func(msg string) int {
		if asJSON {
			emit("task_end", map[string]any{"task": task, "result": "fail",
				"error": map[string]any{"code": 1, "description": msg}})
		} else {
			fmt.Fprintln(os.Stderr, "Error:", msg)
		}
		return 1
	}
	// --core picks the core of a multi-core chip; the default is the
	// application core.
	core, coreNote := "Application", ""
	if c, ok := f["core"]; ok {
		core, coreNote = c, " core="+c
	}
	network := strings.EqualFold(core, "Network")
	image := "main"
	if network {
		image = "net"
	}
	base, size := flashOf(image)
	img := loadImageOf(image)
	if (args[1] == "program" || args[1] == "erase") && refuseOverlap() {
		return 1
	}
	if (args[1] == "program" || args[1] == "erase") && isProtected(image) {
		// What the real nrfutil prints for a core whose access port is
		// read-back protected (APPROTECT).
		begin(args[1])
		logf("nrfutil %s refused: core %s is protected", args[1], image)
		why := "Failed to attach to target: The " + core + " core access port is protected (All): NotAvailableBecauseProtection (error 24)"
		emit("task_end", map[string]any{"task": task, "result": "fail", "message": "Failed, " + why,
			"error": map[string]any{"code": 24, "description": why}})
		fmt.Fprintf(os.Stderr, "Error: One or more %s tasks failed:\n * %s: %s\n", args[1], sn, why)
		return 1
	}
	if args[1] == "program" || args[1] == "erase" {
		if takeUnknownFamily() {
			// What the real nrfutil prints when its first contact with the
			// chip fails.
			begin(args[1])
			logf("nrfutil %s could not recognize the device", args[1])
			const why = "Unable to recognize the device: Unknown device family "
			emit("task_end", map[string]any{"task": task, "result": "fail",
				"message": "Failed, Device error: " + why + ": Generic",
				"error":   map[string]any{"code": 1, "description": "Device error: " + why + ": Generic"}})
			fmt.Fprintf(os.Stderr, "Error: One or more %s tasks failed:\n * %s: Device error: %s (Generic)\n", args[1], sn, why)
			return 1
		}
	}
	switch args[1] {
	case "program":
		begin("program")
		path := f["firmware"]
		if !firmware.IsHex(path) {
			return fail("the firmware must be an Intel HEX file")
		}
		segs, err := firmware.Load(path, 0)
		if err != nil {
			return fail(err.Error())
		}
		for _, sg := range segs {
			end := sg.Addr + uint64(len(sg.Data))
			// Like the real one on an nRF5340: without --core it programs
			// through the application core, which does not reach the
			// network core's flash.
			if network != (sg.Addr >= netFlashBase) {
				return fail(fmt.Sprintf("Device error: Address range 0x%08x..0x%08x is outside the memory ranges defined for programming through the %s core", sg.Addr, end, core))
			}
			if end-base > uint64(size) {
				return fail("data does not fit into flash")
			}
			copy(img[sg.Addr-base:], sg.Data)
		}
		logf("nrfutil program %d segments options=%s sn=%s json=%v%s", len(segs), f["options"], sn, asJSON, coreNote)
		emit("task_end", map[string]any{"task": task, "result": "success", "message": "Programmed"})
	case "erase":
		begin("erase")
		for i := range img {
			img[i] = 0xff
		}
		if !network {
			// As on the bench: erasing an nRF5340's application core
			// with nrfutil erased its network core too.
			_ = os.Remove(imagePathOf("net"))
		}
		logf("nrfutil erase all=%v sn=%s json=%v%s", hasFlag(f, "all"), sn, asJSON, coreNote)
		emit("task_end", map[string]any{"task": task, "result": "success", "message": "Erased"})
	case "recover":
		// Recovering erases the core and opens its access port; on the
		// nRF5340, recovering the network core erases both cores.
		begin("recover")
		if refuseOverlap() {
			return 1
		}
		for i := range img {
			img[i] = 0xff
		}
		_ = os.Remove(protectedPath(image))
		if network {
			_ = os.Remove(imagePathOf("main"))
		}
		logf("nrfutil recover sn=%s json=%v%s", sn, asJSON, coreNote)
		emit("task_end", map[string]any{"task": task, "result": "success", "message": "Recovered"})
	case "reset":
		if refuseOverlap() {
			return 1
		}
		if err := os.Remove(failResetPath()); err == nil {
			begin("reset")
			return fail("Failed to reset the device")
		}
		logf("nrfutil reset sn=%s%s", sn, coreNote)
	default:
		fmt.Fprintln(os.Stderr, "Error: unknown subcommand", args[1])
		return 2
	}
	if err := os.WriteFile(imagePathOf(image), img, 0o644); err != nil {
		return fail(err.Error())
	}
	return 0
}

// Protect makes a core's access port read-back protected, or opens it: the
// fake nrfutil then refuses to program or erase the core until it is
// recovered.
func Protect(device string, on bool) error {
	p := protectedPath(coreOf(device))
	if !on {
		if err := os.Remove(p); err != nil && !os.IsNotExist(err) {
			return err
		}
		return nil
	}
	return os.WriteFile(p, nil, 0o644)
}

func protectedPath(core string) string { return filepath.Join(stateDir(), "protected-"+core) }

func isProtected(core string) bool {
	_, err := os.Stat(protectedPath(core))
	return err == nil
}

// FailReset makes the next "nrfutil device reset" fail.
func FailReset() error { return os.WriteFile(failResetPath(), nil, 0o644) }

func failResetPath() string { return filepath.Join(stateDir(), "fail-reset") }

// FailNrfutil makes the next n runs of the fake nrfutil fail the way the real
// one does when it cannot identify the chip.
func FailNrfutil(n int) error {
	return os.WriteFile(unknownFamilyPath(), []byte(strconv.Itoa(n)), 0o644)
}

func unknownFamilyPath() string { return filepath.Join(stateDir(), "nrfutil-unknown-family") }

// takeUnknownFamily tells whether this run should fail, and counts it.
func takeUnknownFamily() bool {
	b, err := os.ReadFile(unknownFamilyPath())
	n, _ := strconv.Atoi(strings.TrimSpace(string(b)))
	if err != nil || n <= 0 {
		return false
	}
	_ = FailNrfutil(n - 1)
	return true
}

func failServersPath() string { return filepath.Join(stateDir(), "fail-servers") }

// FailServers makes the next n GDB server starts fail the way the real one
// does when another program has the J-Link at that moment.
func FailServers(n int) error {
	return os.WriteFile(failServersPath(), []byte(strconv.Itoa(n)), 0o644)
}

// takeServerFailure tells whether this server start should fail, and
// counts it.
func takeServerFailure() bool {
	b, err := os.ReadFile(failServersPath())
	n, _ := strconv.Atoi(strings.TrimSpace(string(b)))
	if err != nil || n <= 0 {
		return false
	}
	_ = FailServers(n - 1)
	return true
}

// ---- J-Link GDB Server -----------------------------------------------------

type cpu struct {
	mu sync.Mutex
	// openocd makes the GDB server behave like OpenOCD's: it halts the
	// CPU when a debugger attaches and takes OpenOCD's commands.
	openocd bool
	// xtensa is an ESP32-S3 behind Espressif's OpenOCD: its target
	// description names no registers, and "reg" lists them.
	xtensa bool
	// reportAbort is "gdb report_data_abort enable": a failed memory read
	// is an error. Without it OpenOCD answers with zeros.
	reportAbort bool
	running     bool
	// regs are numbered as GDB numbers them: r0-r15, xpsr at 25, and for
	// OpenOCD the system registers after it (see sysRegs).
	regs  [26 + len(sysRegs)]uint32
	flash []byte
	// flashBase is where flash starts: 0, or the nRF5340 network core's.
	flashBase uint64
	ram       []byte
	ticks     int
	// tickName starts the RTT tick lines: "app", or the core's name.
	tickName string
	// core is the core the server works on: "main", or another's name.
	core string

	// OpenOCD's RTT: where the firmware keeps its control block (-1: it
	// has none), where OpenOCD last found it (-1: not searched or not
	// found), whether "rtt setup" asked for a new search, and whether
	// "rtt start" succeeded. Output flows only while the block found is
	// the firmware's.
	rttAt, rttFound int
	rttChanged      bool
	rttStarted      bool
	// workAreaBackup is OpenOCD's -work-area-backup of the target.
	workAreaBackup int
}

// rttStart acts as OpenOCD's rtt_start: it searches only when it has not
// found a block yet or "rtt setup" ran since.
func (c *cpu) rttStart() bool {
	if c.rttStarted {
		return true
	}
	if c.rttFound < 0 || c.rttChanged {
		c.rttFound, c.rttChanged = c.rttAt, false
		if c.rttFound < 0 {
			return false
		}
	}
	c.rttStarted = true
	return true
}

// rttFlows reports whether RTT data reaches the host. The caller holds c.mu.
func (c *cpu) rttFlows() bool {
	return !c.openocd || (c.rttStarted && c.rttFound == c.rttAt && c.rttAt >= 0)
}

func gdbServer(args []string) int {
	f := flags(args)
	fmt.Println("SEGGER J-Link GDB Server V8.00 Command Line Version (fake)")
	if f["device"] == "UNKNOWN_CHIP" {
		fmt.Println("ERROR: Unknown device")
		return 1
	}
	core := coreOf(f["device"])
	if takeServerFailure() {
		fmt.Println("Connecting to J-Link...\nConnecting to J-Link failed. Connected correctly?")
		return 1
	}
	if other, ok := runningServer(); ok {
		logf("%s server for %s started while the one for %s runs", OverlapMark, f["device"], other)
	}
	usb := strings.TrimPrefix(strings.ToUpper(f["select"]), "USB=")
	if usb != "" && usb != serial() {
		fmt.Printf("Connecting to J-Link via USB...FAILED: No J-Link with S/N %s found\n", usb)
		return 1
	}
	fmt.Printf("J-Link is connected.\nS/N: %s\n", serial())
	if _, err := os.Stat(hangPath(core)); err == nil {
		defer registerServer(f["device"])()
		logf("gdbserver hangs connecting device=%s usb=%s", f["device"], usb)
		fmt.Println("Connecting to target...")
		sig := make(chan os.Signal, 1)
		signal.Notify(sig, os.Interrupt)
		<-sig
		return 1
	}
	if _, err := os.Stat(heldOffPath(core)); f["device"] == "NO_TARGET" || err == nil {
		fmt.Println("Connecting to target...ERROR: Could not connect to target.")
		return 1
	}
	base, _ := flashOf(core)
	c := &cpu{running: !hasFlag(f, "halt"), flash: loadImageOf(core), flashBase: base, ram: make([]byte, ramSize), core: core}
	if core != "main" {
		c.tickName = core
	}
	for i := range c.regs {
		c.regs[i] = uint32(i)
	}
	c.regs[15] = 0x1000
	gdb, err := net.Listen("tcp", "127.0.0.1:"+f["port"])
	if err != nil {
		fmt.Println("ERROR: Failed to open listener port", err)
		return 1
	}
	rtt, err := net.Listen("tcp", "127.0.0.1:"+f["rtttelnetport"])
	if err != nil {
		fmt.Println("ERROR: Failed to open RTT port", err)
		return 1
	}
	if f["localhostonly"] != "1" {
		fmt.Println("ERROR: expected -LocalhostOnly 1")
		return 1
	}
	logf("gdbserver start device=%s if=%s speed=%s usb=%s", f["device"], f["if"], f["speed"], usb)
	defer registerServer(f["device"])()
	fmt.Printf("Connected to target\nWaiting for GDB connection...\n")
	go func() {
		for {
			conn, err := rtt.Accept()
			if err != nil {
				return
			}
			go c.serveRTT(conn)
		}
	}()
	go func() {
		for {
			conn, err := gdb.Accept()
			if err != nil {
				return
			}
			go c.serveGDB(conn)
		}
	}()
	sig := make(chan os.Signal, 1)
	signal.Notify(sig, os.Interrupt)
	<-sig
	return 0
}

func hasFlag(f map[string]string, name string) bool { _, ok := f[name]; return ok }

// rttSearch is how long the fake J-Link takes to find the RTT control block
// after a connection to its RTT port. The real one took up to about 0.3 s
// for an nRF54L10; what the host sent before it was lost.
const rttSearch = 250 * time.Millisecond

func (c *cpu) serveRTT(conn net.Conn) {
	defer conn.Close()
	connected := time.Now()
	done := make(chan struct{})
	// The firmware's RTT down buffer is 16 bytes, of which 15 can be used,
	// and the firmware empties it every 10 ms. What the host sends while
	// it is full is lost, as with the real J-Link software; so is what it
	// sends before the J-Link has found the control block.
	var (
		mu   sync.Mutex
		down []byte
	)
	go func() {
		buf := make([]byte, 256)
		for {
			n, err := conn.Read(buf)
			mu.Lock()
			if c.openocd || time.Since(connected) >= rttSearch {
				down = append(down, buf[:min(n, 15-len(down))]...)
			}
			mu.Unlock()
			if err != nil {
				return
			}
		}
	}()
	// The real banner can arrive in pieces: the process line came on its
	// own, after the first read, on a J-Link V9 with V9.96a.
	if !c.openocd {
		fmt.Fprintf(conn, "SEGGER J-Link V8.00 - Real time terminal output\r\nJ-Link (fake), SN=000000123\r\n")
		time.Sleep(700 * time.Millisecond)
		fmt.Fprintf(conn, "Process: JLinkGDBServerCL.exe\r\n\r\n")
	}
	go func() {
		defer close(done)
		var line []byte
		for {
			time.Sleep(10 * time.Millisecond)
			mu.Lock()
			got := down
			down = nil
			mu.Unlock()
			c.mu.Lock()
			flows := c.rttFlows()
			c.mu.Unlock()
			if !flows {
				got = nil
			}
			for _, b := range got {
				if b != '\r' {
					line = append(line, b)
					continue
				}
				if _, err := fmt.Fprintf(conn, "rtt echo: %s\n", strings.TrimSpace(string(line))); err != nil {
					return
				}
				line = line[:0]
			}
			if _, err := conn.Write(nil); err != nil {
				return
			}
		}
	}()
	t := time.NewTicker(200 * time.Millisecond)
	defer t.Stop()
	for {
		select {
		case <-done:
			return
		case <-t.C:
			c.mu.Lock()
			running := c.running && c.rttFlows()
			if running {
				c.ticks++
			}
			n := c.ticks
			c.mu.Unlock()
			if running {
				if _, err := fmt.Fprintf(conn, "%s: tick %d\r\n", cmp.Or(c.tickName, "app"), n); err != nil {
					return
				}
			}
		}
	}
}

const targetXML = `<?xml version="1.0"?>
<!DOCTYPE target SYSTEM "gdb-target.dtd">
<target><architecture>arm</architecture><xi:include href="arm-m-profile.xml"/></target>`

const profileXML = `<?xml version="1.0"?>
<feature name="org.gnu.gdb.arm.m-profile">
<reg name="r0" bitsize="32"/><reg name="r1" bitsize="32"/><reg name="r2" bitsize="32"/><reg name="r3" bitsize="32"/>
<reg name="r4" bitsize="32"/><reg name="r5" bitsize="32"/><reg name="r6" bitsize="32"/><reg name="r7" bitsize="32"/>
<reg name="r8" bitsize="32"/><reg name="r9" bitsize="32"/><reg name="r10" bitsize="32"/><reg name="r11" bitsize="32"/>
<reg name="r12" bitsize="32"/><reg name="sp" bitsize="32" type="data_ptr"/><reg name="lr" bitsize="32"/>
<reg name="pc" bitsize="32" type="code_ptr"/><reg name="xpsr" bitsize="32" regnum="25"/>
</feature>`

// openocdTargetXML is how OpenOCD describes a Cortex-M: the core registers
// and the system registers, some of them narrower than a byte.
const openocdTargetXML = `<?xml version="1.0"?>
<!DOCTYPE target SYSTEM "gdb-target.dtd">
<target><architecture>arm</architecture><xi:include href="arm-m-profile.xml"/><xi:include href="arm-m-system.xml"/></target>`

const systemXML = `<?xml version="1.0"?>
<feature name="org.gnu.gdb.arm.m-system">
<reg name="msp" bitsize="32" regnum="26"/><reg name="psp" bitsize="32"/><reg name="primask" bitsize="1"/>
<reg name="basepri" bitsize="8"/><reg name="faultmask" bitsize="1"/><reg name="control" bitsize="3"/>
</feature>`

// sysRegs are the registers of systemXML, numbered from 26, with their
// width in bits.
var sysRegs = [...]struct {
	name string
	bits int
}{{"msp", 32}, {"psp", 32}, {"primask", 1}, {"basepri", 8}, {"faultmask", 1}, {"control", 3}}

// regWidth is the width in bits of register n, and its name.
func regWidth(n uint64) (int, string) {
	if n >= 26 && n < 26+uint64(len(sysRegs)) {
		r := sysRegs[n-26]
		return r.bits, r.name
	}
	return 32, fmt.Sprintf("r%d", n)
}

// memoryMapXML is OpenOCD's memory map: the flash bank and the RAM.
var memoryMapXML = fmt.Sprintf(`<?xml version="1.0"?>
<!DOCTYPE memory-map PUBLIC "+//IDN gnu.org//DTD GDB Memory Map V1.0//EN" "http://sourceware.org/gdb/gdb-memory-map.dtd">
<memory-map><memory type="flash" start="0x0" length="0x%x"><property name="blocksize">0x4000</property></memory>
<memory type="ram" start="0x%x" length="0x%x"/></memory-map>`, flashSize, ramBase, ramSize)

const xtensaXML = `<?xml version="1.0"?>
<!DOCTYPE target SYSTEM "gdb-target.dtd">
<target version="1.0">
<architecture>xtensa</architecture>
</target>`

// xtensaRegs are the registers "reg" lists for the Xtensa core, with the
// index in regs of each value. A 128-bit vector register (index -1) reads
// as zero.
var xtensaRegs = []struct {
	name string
	bits int
	n    int
}{{"pc", 32, 15}, {"a0", 32, 0}, {"a1", 32, 1}, {"a2", 32, 2}, {"a3", 32, 3}, {"ps", 32, 25}, {"q0", 128, -1}}

func (c *cpu) serveGDB(conn net.Conn) {
	defer conn.Close()
	if c.openocd {
		c.mu.Lock()
		c.running = false
		c.mu.Unlock()
		fmt.Println("Info : accepting 'gdb' connection")
		fmt.Println("target halted due to debug-request, current mode: Thread")
	}
	r := bufio.NewReader(conn)
	noAck := false
	reply := func(s string) {
		var sum byte
		for i := 0; i < len(s); i++ {
			sum += s[i]
		}
		fmt.Fprintf(conn, "$%s#%02x", s, sum)
	}
	for {
		b, err := r.ReadByte()
		if err != nil {
			return
		}
		if b != '$' {
			continue
		}
		data, err := r.ReadBytes('#')
		if err != nil {
			return
		}
		if _, err := io.ReadFull(r, make([]byte, 2)); err != nil {
			return
		}
		if !noAck {
			_, _ = conn.Write([]byte("+"))
		}
		pkt := string(data[:len(data)-1])
		switch {
		case strings.HasPrefix(pkt, "qSupported"):
			if c.openocd && !c.xtensa {
				reply("PacketSize=4000;qXfer:features:read+;qXfer:memory-map:read+;QStartNoAckMode+")
				continue
			}
			reply("PacketSize=4000;qXfer:features:read+;QStartNoAckMode+")
		case pkt == "QStartNoAckMode":
			reply("OK")
			noAck = true
		case pkt == "?":
			reply("S05")
		case strings.HasPrefix(pkt, "qXfer:features:read:"):
			parts := strings.Split(strings.TrimPrefix(pkt, "qXfer:features:read:"), ":")
			doc := map[string]string{"target.xml": targetXML, "arm-m-profile.xml": profileXML}[parts[0]]
			if c.openocd {
				doc = map[string]string{"target.xml": openocdTargetXML, "arm-m-profile.xml": profileXML, "arm-m-system.xml": systemXML}[parts[0]]
			}
			if c.xtensa {
				doc = map[string]string{"target.xml": xtensaXML}[parts[0]]
			}
			if doc == "" {
				reply("E00")
				continue
			}
			var off, n int
			fmt.Sscanf(parts[1], "%x,%x", &off, &n)
			if off >= len(doc) {
				reply("l")
				continue
			}
			end := min(off+n, len(doc))
			prefix := "m"
			if end == len(doc) {
				prefix = "l"
			}
			reply(prefix + doc[off:end])
		case c.openocd && strings.HasPrefix(pkt, "qXfer:memory-map:read::"):
			var off, n int
			fmt.Sscanf(strings.TrimPrefix(pkt, "qXfer:memory-map:read::"), "%x,%x", &off, &n)
			if off >= len(memoryMapXML) {
				reply("l")
				continue
			}
			end := min(off+n, len(memoryMapXML))
			if end == len(memoryMapXML) {
				reply("l" + memoryMapXML[off:end])
			} else {
				reply("m" + memoryMapXML[off:end])
			}
		case strings.HasPrefix(pkt, "qRcmd,"):
			cmdb, _ := hex.DecodeString(strings.TrimPrefix(pkt, "qRcmd,"))
			if c.openocd && strings.TrimSpace(string(cmdb)) == "fake_drop_gdb" {
				// OpenOCD gives up a GDB connection after some errors.
				fmt.Println("Info : dropped 'gdb' connection")
				return
			}
			reply(c.monitor(string(cmdb), reply))
		case strings.HasPrefix(pkt, "m"):
			var addr, n uint64
			fmt.Sscanf(pkt[1:], "%x,%x", &addr, &n)
			mem, ok := c.mem(addr, int(n))
			c.mu.Lock()
			if c.xtensa && c.running {
				ok = false // an Xtensa core's memory is read through the halted CPU
			}
			if !ok && c.openocd && !c.reportAbort {
				mem, ok = make([]byte, n), true
			}
			c.mu.Unlock()
			if !ok {
				if c.openocd {
					fmt.Printf("Error: Failed to read memory at 0x%08x\n", addr)
					reply("E0E")
					continue
				}
				reply("E01")
				continue
			}
			reply(hex.EncodeToString(mem))
		case strings.HasPrefix(pkt, "M"):
			var addr, n uint64
			head, body, _ := strings.Cut(pkt[1:], ":")
			fmt.Sscanf(head, "%x,%x", &addr, &n)
			b, _ := hex.DecodeString(body)
			if c.openocd && addr+n <= flashSize {
				// OpenOCD passes it on; locked flash ignores the write.
				logf("gdbserver write to flash 0x%x", addr)
				reply("OK")
				continue
			}
			if !c.write(addr, b) {
				reply("E01")
				continue
			}
			reply("OK")
		case pkt == "g":
			// The described registers in number order: r0-r15, then xpsr (25).
			c.mu.Lock()
			running := c.running
			var b strings.Builder
			for _, n := range append([]int{0, 1, 2, 3, 4, 5, 6, 7, 8, 9, 10, 11, 12, 13, 14, 15}, 25) {
				v := c.regs[n]
				fmt.Fprintf(&b, "%02x%02x%02x%02x", byte(v), byte(v>>8), byte(v>>16), byte(v>>24))
			}
			c.mu.Unlock()
			if running {
				reply("E05")
				continue
			}
			logf("gdbserver g")
			reply(b.String())
		case strings.HasPrefix(pkt, "p"):
			n, _ := strconv.ParseUint(pkt[1:], 16, 32)
			c.mu.Lock()
			running := c.running
			var v uint32
			if n < uint64(len(c.regs)) {
				v = c.regs[n]
			}
			c.mu.Unlock()
			if running {
				reply("E05") // registers need a halted CPU
				continue
			}
			if c.openocd && n >= 26 && n < uint64(len(c.regs)) {
				bits, _ := regWidth(n)
				var b []byte
				for i := 0; i < (bits+7)/8; i++ {
					b = append(b, byte(v>>(8*i)))
				}
				reply(hex.EncodeToString(b))
				continue
			}
			if (n > 15 && n != 25) || n >= uint64(len(c.regs)) {
				reply("xxxxxxxx")
				continue
			}
			reply(fmt.Sprintf("%02x%02x%02x%02x", byte(v), byte(v>>8), byte(v>>16), byte(v>>24)))
		case strings.HasPrefix(pkt, "P"):
			head, val, _ := strings.Cut(pkt[1:], "=")
			n, _ := strconv.ParseUint(head, 16, 32)
			b, _ := hex.DecodeString(val)
			if bits, name := regWidth(n); c.openocd && len(b) != (bits+7)/8 {
				fmt.Printf("Error: gdb sent %d bits for a %d-bit register (%s)\n", len(b)*8, bits, name)
				fmt.Println("Info : dropped 'gdb' connection")
				return
			}
			if c.openocd && n >= 26 && n < uint64(len(c.regs)) {
				c.mu.Lock()
				var v uint32
				for i := len(b) - 1; i >= 0; i-- {
					v = v<<8 | uint32(b[i])
				}
				c.regs[n] = v
				c.mu.Unlock()
				reply("OK")
				continue
			}
			c.mu.Lock()
			if c.running || n >= uint64(len(c.regs)) || len(b) < 4 {
				c.mu.Unlock()
				reply("E05")
				continue
			}
			c.regs[n] = uint32(b[0]) | uint32(b[1])<<8 | uint32(b[2])<<16 | uint32(b[3])<<24
			c.mu.Unlock()
			reply("OK")
		case pkt == "k" || strings.HasPrefix(pkt, "D"):
			if pkt != "k" {
				logf("gdbserver detach")
			}
			reply("OK")
			return
		default:
			reply("")
		}
	}
}

func (c *cpu) monitor(cmd string, reply func(string)) string {
	c.mu.Lock()
	defer c.mu.Unlock()
	out := func(s string) { reply("O" + hex.EncodeToString([]byte(s))) }
	if c.openocd {
		return c.openocdCommand(strings.TrimSpace(cmd), out)
	}
	switch strings.ToLower(strings.TrimSpace(cmd)) {
	case "halt":
		c.running = false
		logf("gdbserver halt")
		out("Halting target CPU...\n...Target halted (PC = 0x00001000)\n")
	case "go":
		c.running = true
		logf("gdbserver go")
	case "reset":
		c.running = false
		c.regs[15] = 0x1000
		c.ticks = 0
		logf("gdbserver reset")
		out("Resetting target\n")
	default:
		if strings.HasPrefix(strings.ToLower(cmd), "exec ") {
			logf("gdbserver exec %s", strings.TrimSpace(cmd[5:]))
			return "OK"
		}
		return ""
	}
	return "OK"
}

func (c *cpu) mem(addr uint64, n int) ([]byte, bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	switch {
	case c.core == "main" && addr == ForceOffAddr && n == 4:
		b := []byte{0, 0, 0, 0}
		if _, err := os.Stat(heldOffPath("net")); err == nil {
			b[0] = 1
		}
		return b, true
	case addr >= c.flashBase && addr-c.flashBase+uint64(n) <= uint64(len(c.flash)):
		o := addr - c.flashBase
		return append([]byte(nil), c.flash[o:o+uint64(n)]...), true
	case addr >= ramBase && addr+uint64(n) <= ramBase+ramSize:
		o := addr - ramBase
		return append([]byte(nil), c.ram[o:o+uint64(n)]...), true
	}
	return nil, false
}

func (c *cpu) write(addr uint64, b []byte) bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	if addr >= ramBase && addr+uint64(len(b)) <= ramBase+ramSize {
		copy(c.ram[addr-ramBase:], b)
		return true
	}
	return false // flash is written by the commander only
}

// ---- OpenOCD -----------------------------------------------------------------

// openocd acts as OpenOCD started the way benchhub starts it: scripts with
// -f, then one command per -c.
func openocd(args []string) int {
	var scripts, cmds []string
	for i := 0; i+1 < len(args); i += 2 {
		switch args[i] {
		case "-f":
			scripts = append(scripts, args[i+1])
		case "-c":
			cmds = append(cmds, args[i+1])
		}
	}
	fmt.Println("Open On-Chip Debugger 0.12.0 (fake)")
	c := &cpu{openocd: true, running: true, flash: loadImage(), ram: make([]byte, ramSize), rttFound: -1, workAreaBackup: 1}
	if _, err := os.Stat(blankPath()); err == nil {
		c.rttAt = -1
	}
	for i := range c.regs {
		c.regs[i] = uint32(i)
	}
	c.regs[26] = ramBase + ramSize // msp
	for i := 27; i < len(c.regs); i++ {
		c.regs[i] = 0 // psp, primask, basepri, faultmask, control
	}
	c.regs[15] = 0x1000
	for _, f := range scripts {
		switch {
		case strings.Contains(f, "no_such"):
			fmt.Printf("Error: Can't find %s\n", f)
			return 1
		case strings.Contains(f, "unplugged"):
			fmt.Println("Error: open failed")
			return 1
		case strings.Contains(f, "esp32s3"):
			c.xtensa = true
		}
	}
	var gdbPort, rttPort string
	for _, cmd := range cmds {
		f := strings.Fields(cmd)
		switch {
		case len(f) == 2 && f[0] == "gdb_port":
			gdbPort = f[1]
		case cmd == "gdb_report_data_abort enable", cmd == "gdb report_data_abort enable":
			c.reportAbort = true
		case len(f) == 5 && f[0] == "rtt" && f[1] == "server" && f[2] == "start":
			rttPort = f[3]
		case len(f) == 2 && f[0] == "bindto" && f[1] != "127.0.0.1":
			fmt.Println("Error: expected bindto 127.0.0.1")
			return 1
		case cmd == "rtt start" && !c.rttStart():
			// A failed command at start-up ends OpenOCD.
			fmt.Println("Error: rtt: No control block found")
			return 1
		}
	}
	logf("openocd start scripts=%s commands=%s", strings.Join(scripts, ","), strings.Join(cmds, ";"))
	if gdbPort == "" {
		fmt.Println("Error: no gdb_port given")
		return 1
	}
	gdb, err := net.Listen("tcp", "127.0.0.1:"+gdbPort)
	if err != nil {
		fmt.Println("Error: couldn't bind gdb to socket:", err)
		return 1
	}
	if rttPort != "" {
		rtt, err := net.Listen("tcp", "127.0.0.1:"+rttPort)
		if err != nil {
			fmt.Println("Error: couldn't bind rtt to socket:", err)
			return 1
		}
		go func() {
			for {
				conn, err := rtt.Accept()
				if err != nil {
					return
				}
				go c.serveRTT(conn)
			}
		}()
	}
	fmt.Printf("Info : Listening on port %s for gdb connections\n", gdbPort)
	go func() {
		for {
			conn, err := gdb.Accept()
			if err != nil {
				return
			}
			go c.serveGDB(conn)
		}
	}()
	sig := make(chan os.Signal, 1)
	signal.Notify(sig, os.Interrupt)
	<-sig
	return 0
}

// openocdCommand runs one "monitor" command as OpenOCD would. The caller
// holds c.mu.
func (c *cpu) openocdCommand(cmd string, out func(string)) string {
	f := strings.Fields(cmd)
	fail := func(msg string) string {
		out(msg + "\n")
		fmt.Println("Error:", msg)
		return "E0E"
	}
	switch {
	case cmd == "halt":
		c.running = false
		logf("openocd halt")
	case cmd == "resume":
		c.running = true
		logf("openocd resume")
	case cmd == "reset run", cmd == "reset halt", cmd == "reset init":
		c.running = cmd == "reset run"
		c.regs[15] = 0x1000
		c.ticks = 0
		logf("openocd %s", cmd)
	case cmd == "rtt start":
		if !c.rttStart() {
			return fail("rtt: No control block found")
		}
		out(fmt.Sprintf("rtt: Control block found at 0x%x\n", ramBase+c.rttFound))
	case cmd == "rtt stop":
		c.rttStarted = false
		logf("openocd rtt stop")
	case len(f) >= 2 && f[0] == "rtt" && f[1] == "setup":
		c.rttChanged = true
	case cmd == "[target current] curstate":
		if c.running {
			out("running")
		} else {
			out("halted")
		}
	case cmd == "[target current] cget -work-area-backup":
		out(strconv.Itoa(c.workAreaBackup))
	case len(f) == 5 && cmd == "[target current] configure -work-area-backup "+f[4]:
		n, err := strconv.Atoi(f[4])
		if err != nil {
			return fail("expected 0 or 1")
		}
		c.workAreaBackup = n
		logf("openocd work-area-backup %d", n)
	case c.xtensa && len(f) >= 1 && f[0] == "reg":
		if c.running {
			return fail("Target not halted")
		}
		if len(f) == 1 {
			out("===== Xtensa registers\n")
			for i, r := range xtensaRegs {
				if r.n < 0 {
					out(fmt.Sprintf("(%d) %s (/%d): 0x%0*x\n", i, r.name, r.bits, r.bits/4, 0))
					continue
				}
				out(fmt.Sprintf("(%d) %s (/%d): 0x%08x\n", i, r.name, r.bits, c.regs[r.n]))
			}
			break
		}
		for _, r := range xtensaRegs {
			if r.name != f[1] {
				continue
			}
			if len(f) == 3 && r.n >= 0 {
				v, err := strconv.ParseUint(strings.TrimPrefix(f[2], "0x"), 16, 32)
				if err != nil {
					return fail("bad value")
				}
				c.regs[r.n] = uint32(v)
				logf("openocd reg %s 0x%x", r.name, v)
			}
			out(fmt.Sprintf("%s (/%d): 0x%08x\n", r.name, r.bits, c.regs[max(r.n, 0)]))
			return "OK"
		}
		return fail("register " + f[1] + " not found in current target")
	case cmd == "fake_halt_by_itself":
		// The firmware hits a breakpoint instruction or a watchpoint.
		c.running = false
	case len(f) >= 2 && f[0] == "program":
		// program {file} verify reset [address]
		// The file is a braced Tcl word and may contain spaces.
		path := f[1]
		if a, b := strings.Index(cmd, "{"), strings.LastIndex(cmd, "}"); a >= 0 && b > a {
			path = cmd[a+1 : b]
		}
		data, err := os.ReadFile(path)
		if err != nil {
			return fail("couldn't open " + path)
		}
		addr := uint64(0)
		if last := f[len(f)-1]; strings.HasPrefix(last, "0x") {
			addr, _ = strconv.ParseUint(last[2:], 16, 32)
		}
		if strings.EqualFold(filepath.Ext(path), ".hex") {
			return fail("the fake OpenOCD takes .bin files only")
		}
		if addr+uint64(len(data)) > flashSize {
			return fail("no flash bank found for address")
		}
		copy(c.flash[addr:], data)
		_ = os.WriteFile(imagePath(), c.flash, 0o644)
		c.running = true
		// The new firmware's control block is wherever its image says.
		// OpenOCD goes on reading where it found the old one.
		c.rttAt = bytes.Index(c.flash, rttID)
		logf("openocd program %s at 0x%x (%d bytes) backup=%d rtt=%v", filepath.Base(path), addr, len(data), c.workAreaBackup, c.rttStarted)
		out("** Programming Started **\n** Programming Finished **\n** Verified OK **\n** Resetting Target **\n")
	case cmd == "flash erase_sector 0 0 last":
		if c.running {
			return fail("Target not halted")
		}
		for i := range c.flash {
			c.flash[i] = 0xff
		}
		_ = os.WriteFile(imagePath(), c.flash, 0o644)
		c.rttAt = -1
		logf("openocd erase")
		out("erased sectors 0 through 63 on flash bank 0\n")
	default:
		return fail("invalid command name \"" + f[0] + "\"")
	}
	return "OK"
}
