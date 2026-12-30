package app

import (
	"context"
	"fmt"
	"strings"
	"sync"
	"time"

	"github.com/lyx10101010/embedded-benchhub/internal/config"
	"github.com/lyx10101010/embedded-benchhub/internal/drivers/esptool"
	"github.com/lyx10101010/embedded-benchhub/internal/drivers/serial"
	"github.com/lyx10101010/embedded-benchhub/internal/target"
)

// missingFor is how long a console's flasher remembers that its tool was
// not found: looking may start Python, and a caller retrying should not
// start it each time. A tool installed meanwhile is found after it.
var missingFor = 5 * time.Second

// espFlasher is a console's esptool, as the target sees it: it flashes,
// and it runs esptool and espefuse with an agent's own arguments.
type espFlasher struct {
	cfg esptool.Config
	// find looks for a program (esptool or espefuse) given the configured
	// esptool; nil means esptool.FindProgram. Tests replace it.
	find func(program, esptool string) ([]string, error)

	mu sync.Mutex
	// port and usbSerial are the console's port (MovePort).
	port, usbSerial string
	// missing is, for each program, the error of the last look that found
	// nothing, until its time.
	missing map[string]missingTool
}

type missingTool struct {
	err   error
	until time.Time
}

// Tool implements target.Flasher.
func (f *espFlasher) Tool() string { return config.FlashEsptool }

// Ready implements target.Flasher: esptool must be found before the
// port is closed for it.
func (f *espFlasher) Ready() error { return f.ToolReady(esptool.ProgramEsptool) }

// ToolReady implements target.ToolRunner. That a program was not found is
// remembered for missingFor.
func (f *espFlasher) ToolReady(program string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	if m, ok := f.missing[program]; ok && m.err != nil && time.Now().Before(m.until) {
		return m.err
	}
	find := f.find
	if find == nil {
		find = esptool.FindProgram
	}
	_, err := find(program, f.cfg.Program)
	if f.missing == nil {
		f.missing = map[string]missingTool{}
	}
	f.missing[program] = missingTool{err: err, until: time.Now().Add(missingFor)}
	return err
}

// MovePort implements target.PortMover.
func (f *espFlasher) MovePort(port, usbSerial string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.port, f.usbSerial = port, usbSerial
}

// Programs implements target.ToolRunner.
func (f *espFlasher) Programs() []string { return esptool.Programs }

// CheckTool implements target.ToolRunner with the esptool driver's rules.
func (f *espFlasher) CheckTool(_ string, args []string, files []target.ToolFile) error {
	if err := esptool.CheckArgs(args); err != nil {
		return err
	}
	seen := map[string]bool{}
	for _, fl := range files {
		if err := esptool.CheckName(fl.Name); err != nil {
			return err
		}
		// Windows and macOS see one file in two names that differ in case.
		key := strings.ToLower(fl.Name)
		if seen[key] {
			return fmt.Errorf("two files are named %s", fl.Name)
		}
		seen[key] = true
	}
	return nil
}

// RunTool implements target.ToolRunner.
func (f *espFlasher) RunTool(ctx context.Context, program string, args []string, files []target.ToolFile) (string, []target.ToolOutput, error) {
	cfg, err := f.config()
	if err != nil {
		return "", nil, err
	}
	inputs := make([]esptool.Input, len(files))
	for i, fl := range files {
		inputs[i] = esptool.Input{Name: fl.Name, File: fl.File}
	}
	log, outs, err := cfg.Run(ctx, program, args, inputs)
	outputs := make([]target.ToolOutput, len(outs))
	for i, o := range outs {
		outputs[i] = target.ToolOutput{Name: o.Name, Size: o.Size, Data: o.Data}
	}
	return log, outputs, err
}

// config is the esptool settings with the port as it is named now: an
// adapter that is found by its USB serial number may have moved.
func (f *espFlasher) config() (esptool.Config, error) {
	cfg := f.cfg
	f.mu.Lock()
	port, usbSerial := f.port, f.usbSerial
	f.mu.Unlock()
	cfg.Port = port
	if usbSerial != "" {
		ports, err := listPorts()
		if err != nil {
			return cfg, err
		}
		if cfg.Port, err = serial.Resolve(ports, port, usbSerial); err != nil {
			return cfg, err
		}
	}
	return cfg, nil
}

// Flash implements target.Flasher.
func (f *espFlasher) Flash(ctx context.Context, parts []target.FlashPart, eraseAll bool) (string, error) {
	cfg, err := f.config()
	if err != nil {
		return "", err
	}
	files := make([]esptool.Part, len(parts))
	for i, p := range parts {
		files[i] = esptool.Part{File: p.File, Address: p.Address}
	}
	return cfg.Flash(ctx, files, eraseAll)
}

var (
	_ target.ToolRunner = (*espFlasher)(nil)
	_ target.PortMover  = (*espFlasher)(nil)
)

// Reset implements target.Flasher.
func (f *espFlasher) Reset(set func(dtr, rts *bool) error) error { return esptool.Reset(set) }
