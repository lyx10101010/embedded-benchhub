package mcpserver

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/hex"
	"fmt"
	"strings"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/lyx10101010/embedded-benchhub/internal/api"
	"github.com/lyx10101010/embedded-benchhub/internal/target"
)

// probeInstructions extend Instructions for boards with a debug probe.
const probeInstructions = `

Boards with a debug probe (list_targets shows "probe"):
- The probe needs control like a console write; reading memory, registers
  and probe_status does not, except on a core that does not have the
  J-Link now (see cores below).
- If the board has an "rtt" console, it is the firmware's RTT channel 0:
  read and write it like any console.
- probe_registers and probe_write_register need a halted CPU: call
  probe_halt first and probe_go afterwards.
- probe_status shows the probe's software ("driver": jlink or openocd) and,
  for a J-Link, which flasher programs the chip.
- When a probe operation fails, probe_log shows the probe software's own
  messages. probe_monitor runs a command of that software and needs
  control: J-Link GDB Server commands for a J-Link ("regs",
  "memU32 0x20000000", "reset 0"), OpenOCD commands for OpenOCD
  ("reset init", "flash info 0", "mdw 0x20000000 4").
- A person can attach their own debugger (GDB) to the probe. That takes
  control from you, and while it is attached every probe tool fails with
  code "debugger_attached" (probe_status shows who). Wait for the person;
  the consoles stay readable.
- A probe can reach several cores of one chip (list_targets shows
  "cores", for example main and net). Every probe tool takes "core";
  leave it out for the main core. The cores take turns on the J-Link:
  the main core has it, and a tool on another core takes it until that
  core has been idle for a while; meanwhile the main core shows "busy"
  and its RTT console pauses. Only the main core has RTT. Taking the
  J-Link needs control, reads included. A halted core keeps the J-Link
  until it runs again: another core then fails with code "core_halted";
  probe_go on the halted core first. Flashing or erasing a core needs no
  turn. On the nRF5340 the network core can be used only while the
  application's firmware runs it, and erasing the application core erases
  the network core too. A core benchhub erased is refused until it is
  flashed again.
- Addresses and values are strings like "0x20000000".`

// flashInstructions extend probeInstructions when agents may flash.
const flashInstructions = `
- To flash: either upload the file over HTTP first
  (POST /api/v1/targets/<target>/probe/files?name=app.hex with your token,
  body = file; it returns "id") and call probe_flash with file_id, or pass
  small files directly as content_base64 + file_name. Use .hex or .elf;
  a .bin needs "address". Flashing resets and starts the new firmware;
  flashing another core than the main one restarts the main core too,
  since its firmware talks to the other cores.
- A Nordic core that is read-back protected (APPROTECT) cannot be flashed;
  probe_erase on it recovers it. On the nRF5340, recovering the network
  core erases both cores: flash the network core first, then the main one.
- With OpenOCD, probe_erase erases the first flash bank and leaves the CPU
  halted. An ESP32 is flashed one .bin at a time, each with its address
  (bootloader, partition table, application).`

// noFlashInstructions say why the flash tools are missing.
const noFlashInstructions = `
- Flashing and erasing are turned off for agents on this bench (the REST
  API answers with code "tool_off"). When the task needs new firmware, ask
  the bench's owner to turn on "Flash through the debug probe" under
  Settings, AI tools.`

type probeIn struct {
	Target string `json:"target,omitempty" jsonschema:"board name, or hub/board for a board of another hub; may be omitted when this hub has only one board"`
	Core   string `json:"core,omitempty" jsonschema:"a core of the board's probe as list_targets names it, for example net; omit for the main core"`
}

// probeTarget finds the board and its probe, and refuses a core the probe
// does not reach before anything else happens.
func (t *tools) probeTarget(a target.Actor, name, core string) (*target.Target, target.Probe, error) {
	tg, err := t.lookup(a, name)
	if err != nil {
		return nil, nil, err
	}
	p, err := tg.Probe()
	if err != nil {
		return nil, nil, err
	}
	if err := tg.CheckProbeCore(core); err != nil {
		return nil, nil, err
	}
	return tg, p, nil
}

// probeStatusText is the status the probe tools show: the probe's, or the
// core's when the call named one.
func probeStatusText(tg *target.Target, p target.Probe, a target.Actor, core string) (string, error) {
	if core == "" {
		return asJSON(p.Status()), nil
	}
	st, err := tg.ProbeCoreStatus(a, core)
	if err != nil {
		return "", err
	}
	return asJSON(st), nil
}

// onCore names a core other than the main one in a tool's answer.
func onCore(core string) string {
	if core == "" || core == target.MainCore {
		return ""
	}
	return " on core " + core
}

func (t *tools) registerFlash(s *mcp.Server) {
	mcp.AddTool(s, &mcp.Tool{Name: "probe_flash", Annotations: rw(),
		Description: "Program firmware (.hex, .elf, .srec or .bin) through the debug probe, then reset and start it. Needs control. Give file_id from an HTTP upload, or content_base64 with file_name."}, t.probeFlash)
	mcp.AddTool(s, &mcp.Tool{Name: "probe_erase", Annotations: rw(),
		Description: "Erase the whole chip through the debug probe. Needs control."}, t.probeErase)
}

func (t *tools) registerProbe(s *mcp.Server) {
	mcp.AddTool(s, &mcp.Tool{Name: "probe_status", Annotations: ro(),
		Description: "Show the board's debug probe: connection state, whether the CPU runs or is halted, the last error."}, t.probeStatus)
	mcp.AddTool(s, &mcp.Tool{Name: "probe_reset", Annotations: rw(),
		Description: "Reset the CPU through the debug probe; it runs again unless halt is true. Needs control."}, t.probeReset)
	mcp.AddTool(s, &mcp.Tool{Name: "probe_halt", Annotations: rw(),
		Description: "Halt the CPU. Needs control."}, t.probeHalt)
	mcp.AddTool(s, &mcp.Tool{Name: "probe_go", Annotations: rw(),
		Description: "Resume the halted CPU. Needs control."}, t.probeGo)
	mcp.AddTool(s, &mcp.Tool{Name: "probe_read_memory", Annotations: ro(),
		Description: "Read target memory. Works while an Arm CPU runs; an ESP32 must be halted first. Returns a hex dump."}, t.probeReadMemory)
	mcp.AddTool(s, &mcp.Tool{Name: "probe_write_memory", Annotations: rw(),
		Description: "Write bytes to RAM or peripheral registers, not to flash. Needs control."}, t.probeWriteMemory)
	mcp.AddTool(s, &mcp.Tool{Name: "probe_registers", Annotations: ro(),
		Description: "Read the CPU registers, by the core's own names (Arm: r0-r12, sp, lr, pc, xpsr; ESP32 Xtensa: pc, a0-a15, ps, exccause, ...). The CPU must be halted."}, t.probeRegisters)
	mcp.AddTool(s, &mcp.Tool{Name: "probe_write_register", Annotations: rw(),
		Description: "Set a CPU register by a name probe_registers shows (Arm: r0-r12, sp, lr, pc, xpsr; ESP32 Xtensa: pc, a0-a15, ps, ...). The CPU must be halted. Needs control."}, t.probeWriteRegister)
	mcp.AddTool(s, &mcp.Tool{Name: "probe_monitor", Annotations: rw(),
		Description: "Run a command of the probe software (J-Link GDB Server: \"regs\", \"memU32 0x20000000\", \"reset 0\"; OpenOCD: \"reset init\", \"flash info 0\", ...) and return its output. Needs control."}, t.probeMonitor)
	mcp.AddTool(s, &mcp.Tool{Name: "probe_log", Annotations: ro(),
		Description: "Show the probe software's recent output (J-Link GDB Server or OpenOCD log what they do and why something failed; flash and erase runs are in it too). Use it when a probe operation fails."}, t.probeLog)
}

type monitorIn struct {
	probeIn
	Command string `json:"command" jsonschema:"the monitor command, like \"regs\" or \"memU32 0x20000000\""`
}

func (t *tools) probeMonitor(ctx context.Context, req *mcp.CallToolRequest, in monitorIn) (*mcp.CallToolResult, any, error) {
	who, err := principalFrom(req)
	if err != nil {
		return nil, nil, err
	}
	a := who.Actor
	if strings.TrimSpace(in.Command) == "" {
		return nil, nil, badArgs("command is required")
	}
	tg, _, err := t.probeTarget(a, in.Target, in.Core)
	if err != nil {
		return nil, nil, toolErr(err, "")
	}
	out, err := tg.ProbeMonitor(ctx, a, in.Core, in.Command)
	if err != nil {
		return nil, nil, toolErr(err, out)
	}
	if strings.TrimSpace(out) == "" {
		out = "OK (no output)"
	}
	return text(out), nil, nil
}

type probeLogIn struct {
	probeIn
	Lines int `json:"lines,omitempty" jsonschema:"how many of the last lines to show (default 60)"`
}

func (t *tools) probeLog(_ context.Context, req *mcp.CallToolRequest, in probeLogIn) (*mcp.CallToolResult, any, error) {
	who, err := principalFrom(req)
	if err != nil {
		return nil, nil, err
	}
	a := who.Actor
	tg, _, err := t.probeTarget(a, in.Target, in.Core)
	if err != nil {
		return nil, nil, toolErr(err, "")
	}
	log, err := tg.ProbeLog(a, in.Core)
	if err != nil {
		return nil, nil, toolErr(err, "")
	}
	n := in.Lines
	if n <= 0 {
		n = 60
	}
	log = tailLines(log, n)
	if strings.TrimSpace(log) == "" {
		log = "(no output yet)"
	}
	return text(log), nil, nil
}

func (t *tools) probeStatus(_ context.Context, req *mcp.CallToolRequest, in probeIn) (*mcp.CallToolResult, any, error) {
	who, err := principalFrom(req)
	if err != nil {
		return nil, nil, err
	}
	a := who.Actor
	tg, p, err := t.probeTarget(a, in.Target, in.Core)
	if err != nil {
		return nil, nil, toolErr(err, "")
	}
	if err := tg.MayRead(a, ""); err != nil {
		return nil, nil, toolErr(err, "")
	}
	out, err := probeStatusText(tg, p, a, in.Core)
	if err != nil {
		return nil, nil, toolErr(err, "")
	}
	return text(out), nil, nil
}

type flashIn struct {
	probeIn
	FileID        string `json:"file_id,omitempty" jsonschema:"id returned by the HTTP upload"`
	ContentBase64 string `json:"content_base64,omitempty" jsonschema:"the firmware file, base64-encoded (for small files)"`
	FileName      string `json:"file_name,omitempty" jsonschema:"file name with extension (.hex, .elf, .bin, .srec); required with content_base64"`
	Address       string `json:"address,omitempty" jsonschema:"load address for a .bin file, like \"0x0\""`
}

func (t *tools) probeFlash(ctx context.Context, req *mcp.CallToolRequest, in flashIn) (*mcp.CallToolResult, any, error) {
	who, err := principalFrom(req)
	if err != nil {
		return nil, nil, err
	}
	a := who.Actor
	tg, _, err := t.probeTarget(a, in.Target, in.Core)
	if err != nil {
		return nil, nil, toolErr(err, "")
	}
	if t.opts.Uploads == nil {
		return nil, nil, badArgs("uploads are not available on this server")
	}
	var addr *uint64
	if in.Address != "" {
		v, err := api.ParseAddr(in.Address)
		if err != nil {
			return nil, nil, toolErr(err, "")
		}
		addr = &v
	}
	id := in.FileID
	switch {
	case id != "" && in.ContentBase64 != "":
		return nil, nil, badArgs("give either file_id or content_base64, not both")
	case in.ContentBase64 != "":
		if in.FileName == "" {
			return nil, nil, badArgs("file_name is required with content_base64, for example app.hex")
		}
		data, err := base64.StdEncoding.DecodeString(strings.TrimSpace(in.ContentBase64))
		if err != nil {
			return nil, nil, badArgs("content_base64 is not valid base64: %v", err)
		}
		f, err := t.opts.Uploads.Save(in.FileName, bytes.NewReader(data))
		if err != nil {
			return nil, nil, toolErr(err, "")
		}
		id = f.ID
	case id == "":
		return nil, nil, badArgs("give file_id (from the HTTP upload) or content_base64 with file_name")
	}
	f, err := t.opts.Uploads.Get(id)
	if err != nil {
		return nil, nil, toolErr(err, "")
	}
	log, err := tg.ProbeFlash(ctx, a, in.Core, f.Path, addr, f.Name)
	if err != nil {
		return nil, nil, toolErr(err, log)
	}
	return text(fmt.Sprintf("flashed %s%s (%d bytes, file_id %s); the CPU was reset and runs the new firmware%s",
		f.Name, onCore(in.Core), f.Size, f.ID, flasherOutput(log, 30))), nil, nil
}

func (t *tools) probeErase(ctx context.Context, req *mcp.CallToolRequest, in probeIn) (*mcp.CallToolResult, any, error) {
	who, err := principalFrom(req)
	if err != nil {
		return nil, nil, err
	}
	a := who.Actor
	tg, _, err := t.probeTarget(a, in.Target, in.Core)
	if err != nil {
		return nil, nil, toolErr(err, "")
	}
	log, err := tg.ProbeErase(ctx, a, in.Core)
	if err != nil {
		return nil, nil, toolErr(err, log)
	}
	what := "chip erased"
	if c := onCore(in.Core); c != "" {
		what = "flash of core " + in.Core + " erased"
	}
	return text(what + flasherOutput(log, 15)), nil, nil
}

type resetIn struct {
	probeIn
	Halt bool `json:"halt,omitempty" jsonschema:"leave the CPU halted at the reset vector"`
}

func (t *tools) probeReset(ctx context.Context, req *mcp.CallToolRequest, in resetIn) (*mcp.CallToolResult, any, error) {
	return t.runControl(ctx, req, in.probeIn, func(tg *target.Target, a target.Actor) error {
		return tg.ProbeReset(ctx, a, in.Core, in.Halt)
	})
}

func (t *tools) probeHalt(ctx context.Context, req *mcp.CallToolRequest, in probeIn) (*mcp.CallToolResult, any, error) {
	return t.runControl(ctx, req, in, func(tg *target.Target, a target.Actor) error {
		return tg.ProbeHalt(ctx, a, in.Core)
	})
}

func (t *tools) probeGo(ctx context.Context, req *mcp.CallToolRequest, in probeIn) (*mcp.CallToolResult, any, error) {
	return t.runControl(ctx, req, in, func(tg *target.Target, a target.Actor) error {
		return tg.ProbeGo(ctx, a, in.Core)
	})
}

func (t *tools) runControl(_ context.Context, req *mcp.CallToolRequest, in probeIn, op func(*target.Target, target.Actor) error) (*mcp.CallToolResult, any, error) {
	who, err := principalFrom(req)
	if err != nil {
		return nil, nil, err
	}
	a := who.Actor
	tg, p, err := t.probeTarget(a, in.Target, in.Core)
	if err != nil {
		return nil, nil, toolErr(err, "")
	}
	if err := op(tg, a); err != nil {
		return nil, nil, toolErr(err, "")
	}
	out, err := probeStatusText(tg, p, a, in.Core)
	if err != nil {
		return nil, nil, toolErr(err, "")
	}
	return text(out), nil, nil
}

type readMemIn struct {
	probeIn
	Address string `json:"address" jsonschema:"start address, like \"0x20000000\""`
	Length  int    `json:"length" jsonschema:"number of bytes (1 to 65536)"`
}

func (t *tools) probeReadMemory(ctx context.Context, req *mcp.CallToolRequest, in readMemIn) (*mcp.CallToolResult, any, error) {
	who, err := principalFrom(req)
	if err != nil {
		return nil, nil, err
	}
	a := who.Actor
	tg, _, err := t.probeTarget(a, in.Target, in.Core)
	if err != nil {
		return nil, nil, toolErr(err, "")
	}
	addr, err := api.ParseAddr(in.Address)
	if err != nil {
		return nil, nil, toolErr(err, "")
	}
	b, err := tg.ProbeReadMemory(ctx, a, in.Core, addr, in.Length)
	if err != nil {
		return nil, nil, toolErr(err, "")
	}
	return text(api.HexDump(addr, b)), nil, nil
}

type writeMemIn struct {
	probeIn
	Address string `json:"address" jsonschema:"start address, like \"0x20000000\""`
	Data    string `json:"data" jsonschema:"bytes in hex, in memory order, like \"efbeadde\""`
}

func (t *tools) probeWriteMemory(ctx context.Context, req *mcp.CallToolRequest, in writeMemIn) (*mcp.CallToolResult, any, error) {
	who, err := principalFrom(req)
	if err != nil {
		return nil, nil, err
	}
	a := who.Actor
	tg, _, err := t.probeTarget(a, in.Target, in.Core)
	if err != nil {
		return nil, nil, toolErr(err, "")
	}
	addr, err := api.ParseAddr(in.Address)
	if err != nil {
		return nil, nil, toolErr(err, "")
	}
	data, err := hex.DecodeString(strings.ReplaceAll(strings.TrimPrefix(in.Data, "0x"), " ", ""))
	if err != nil {
		return nil, nil, badArgs("data must be hex bytes, for example \"efbeadde\"")
	}
	if err := tg.ProbeWriteMemory(ctx, a, in.Core, addr, data); err != nil {
		return nil, nil, toolErr(err, "")
	}
	return text(fmt.Sprintf("wrote %d bytes at 0x%08x", len(data), addr)), nil, nil
}

func (t *tools) probeRegisters(ctx context.Context, req *mcp.CallToolRequest, in probeIn) (*mcp.CallToolResult, any, error) {
	who, err := principalFrom(req)
	if err != nil {
		return nil, nil, err
	}
	a := who.Actor
	tg, _, err := t.probeTarget(a, in.Target, in.Core)
	if err != nil {
		return nil, nil, toolErr(err, "")
	}
	regs, err := tg.ProbeRegisters(ctx, a, in.Core)
	if err != nil {
		return nil, nil, toolErr(err, "")
	}
	var sb strings.Builder
	for _, r := range regs {
		digits := max((r.Bits+3)/4, 1)
		fmt.Fprintf(&sb, "%-8s 0x%0*x\n", r.Name, digits, r.Value)
	}
	return text(sb.String()), nil, nil
}

type writeRegIn struct {
	probeIn
	Name  string `json:"name" jsonschema:"register name, like r0, sp or pc"`
	Value string `json:"value" jsonschema:"new value, like \"0x20001000\""`
}

func (t *tools) probeWriteRegister(ctx context.Context, req *mcp.CallToolRequest, in writeRegIn) (*mcp.CallToolResult, any, error) {
	who, err := principalFrom(req)
	if err != nil {
		return nil, nil, err
	}
	a := who.Actor
	tg, _, err := t.probeTarget(a, in.Target, in.Core)
	if err != nil {
		return nil, nil, toolErr(err, "")
	}
	v, err := api.ParseAddr(in.Value)
	if err != nil {
		return nil, nil, badArgs("bad value %q: give a number, like \"0x20001000\"", in.Value)
	}
	if err := tg.ProbeWriteRegister(ctx, a, in.Core, in.Name, v); err != nil {
		return nil, nil, toolErr(err, "")
	}
	return text(fmt.Sprintf("%s = 0x%x", strings.ToLower(in.Name), v)), nil, nil
}

// flasherOutput shows the last n lines of the flasher's output, or says
// that it printed nothing.
func flasherOutput(log string, n int) string {
	if strings.TrimSpace(log) == "" {
		return "\n(the flasher printed nothing)"
	}
	return "\n--- flasher output ---\n" + tailLines(log, n)
}

// tailLines keeps the last n lines of tool output.
func tailLines(s string, n int) string {
	lines := strings.Split(strings.TrimRight(strings.ReplaceAll(s, "\r", ""), "\n"), "\n")
	if len(lines) <= n {
		return strings.Join(lines, "\n")
	}
	return fmt.Sprintf("... (%d lines omitted)\n%s", len(lines)-n, strings.Join(lines[len(lines)-n:], "\n"))
}
