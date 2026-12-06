package app

import (
	"context"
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

// espFlasher is a console's esptool, as the target sees it.
type espFlasher struct {
	cfg       esptool.Config
	port      string
	usbSerial string
	// find looks for esptool; nil means esptool.Find. Tests replace it.
	find func(program string) ([]string, error)

	mu sync.Mutex
	// missing is the error of the last look that found nothing, until
	// missingUntil.
	missing      error
	missingUntil time.Time
}

// Tool implements target.Flasher.
func (f *espFlasher) Tool() string { return config.FlashEsptool }

// Ready implements target.Flasher: esptool must be found before the
// port is closed for it. That it was not found is remembered for
// missingFor.
func (f *espFlasher) Ready() error {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.missing != nil && time.Now().Before(f.missingUntil) {
		return f.missing
	}
	find := f.find
	if find == nil {
		find = esptool.Find
	}
	_, err := find(f.cfg.Program)
	f.missing, f.missingUntil = err, time.Now().Add(missingFor)
	return err
}

// Flash implements target.Flasher. The port is looked up now: an adapter
// that is found by its USB serial number may have moved.
func (f *espFlasher) Flash(ctx context.Context, parts []target.FlashPart, eraseAll bool) (string, error) {
	cfg := f.cfg
	cfg.Port = f.port
	if f.usbSerial != "" {
		ports, err := listPorts()
		if err != nil {
			return "", err
		}
		if cfg.Port, err = serial.Resolve(ports, f.port, f.usbSerial); err != nil {
			return "", err
		}
	}
	files := make([]esptool.Part, len(parts))
	for i, p := range parts {
		files[i] = esptool.Part{File: p.File, Address: p.Address}
	}
	return cfg.Flash(ctx, files, eraseAll)
}

// Reset implements target.Flasher.
func (f *espFlasher) Reset(set func(dtr, rts *bool) error) error { return esptool.Reset(set) }
