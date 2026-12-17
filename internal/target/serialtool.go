package target

import (
	"context"
	"fmt"
	"slices"
	"strings"
)

// ToolFile is a file a serial tool finds in its folder under Name.
type ToolFile struct {
	Name string
	// File is where the file is on this machine.
	File string
}

// ToolOutput is a file a serial tool wrote, or changed, in its folder.
type ToolOutput struct {
	Name string
	Size int64
	// Data is the content; nil when it was too large to keep.
	Data []byte
}

// ToolRunner is a Flasher whose programs also run with arguments the
// caller gives, such as esptool and espefuse for an Espressif chip.
// Each run has a folder of its own that holds the caller's files.
type ToolRunner interface {
	Flasher
	// Programs lists the programs RunTool starts, the default first.
	Programs() []string
	// CheckTool refuses arguments and file names that the runner does not
	// pass on, before anything is touched.
	CheckTool(program string, args []string, files []ToolFile) error
	// ToolReady fails when program cannot run, for example when it is
	// not installed. It is asked before the port is given up.
	ToolReady(program string) error
	// RunTool runs program with args and returns what it printed and the
	// files it left in its folder.
	RunTool(ctx context.Context, program string, args []string, files []ToolFile) (string, []ToolOutput, error)
}

// ToolRequest is a run of a console's serial tool.
type ToolRequest struct {
	// Program is one of the runner's Programs; empty means the first.
	Program string
	Args    []string
	Files   []ToolFile
	// Reset restarts the chip once the tool succeeded and the console's
	// port is open again, so its boot log is there from the first line.
	Reset bool
}

// ToolResult says how a run went.
type ToolResult struct {
	Program string `json:"program"`
	// Log is what the program printed.
	Log     string       `json:"log"`
	Outputs []ToolOutput `json:"-"`
	// Reset says benchhub restarted the chip; ResetNote says why not,
	// when it was asked to.
	Reset     bool   `json:"reset"`
	ResetNote string `json:"reset_note,omitempty"`
	// Next is the console offset where the chip's output after the run
	// starts.
	Next int64 `json:"next"`
}

// ToolFailedError means the program ran and failed: what it printed is
// in the result's Log.
type ToolFailedError struct{ Err error }

func (e *ToolFailedError) Error() string { return e.Err.Error() }
func (e *ToolFailedError) Unwrap() error { return e.Err }

// maxWhat bounds how much of a run's arguments the timeline and the
// console show.
const maxWhat = 200

// SerialTool runs a program of a serial console's flashing tool with the
// caller's arguments, on the console's port: for an Espressif chip,
// esptool or espefuse as the caller likes, for what serial_flash does not
// do (eFuses, encrypted writes, reading the flash). The caller needs the
// whole board. The port is lent as for SerialFlash: the console is closed
// meanwhile, the run goes on to the end when control is taken back or the
// caller goes away, and the port is opened again afterwards. Who may run
// it is checked first, then the arguments, then whether the program can
// run; none of them touches the port.
func (t *Target) SerialTool(ctx context.Context, a Actor, console string, req ToolRequest) (ToolResult, error) {
	spec, err := t.liveSpec(console)
	if err != nil {
		return ToolResult{}, err
	}
	runner, ok := spec.Flasher.(ToolRunner)
	if !ok {
		return ToolResult{}, ErrNoFlasher
	}
	if err := t.mayStartSession(a, a.Kind == KindHuman); err != nil {
		return ToolResult{}, err
	}
	programs := runner.Programs()
	program := req.Program
	if program == "" {
		program = programs[0]
	}
	if !slices.Contains(programs, program) {
		return ToolResult{}, fmt.Errorf("unknown program %q: use %s", program, strings.Join(programs, " or "))
	}
	if err := runner.CheckTool(program, req.Args, req.Files); err != nil {
		return ToolResult{}, err
	}
	if err := runner.ToolReady(program); err != nil {
		return ToolResult{}, &ToolMissingError{Err: err}
	}
	what := strings.Join(req.Args, " ")
	if len(what) > maxWhat {
		what = what[:maxWhat] + "..."
	}
	res := ToolResult{Program: program}
	var runErr error
	l, err := t.lendPort(ctx, a, spec, portUse{
		tool:  program,
		what:  what,
		reset: req.Reset,
		run: func(ctx context.Context) error {
			res.Log, res.Outputs, runErr = runner.RunTool(ctx, program, req.Args, req.Files)
			return runErr
		},
	})
	res.Next, res.Reset, res.ResetNote = l.next, l.reset, l.resetNote
	if err != nil && err == runErr {
		// It ran: what it printed says why it failed.
		err = &ToolFailedError{Err: err}
	}
	return res, err
}
