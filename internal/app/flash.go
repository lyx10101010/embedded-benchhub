package app

import (
	"context"

	"github.com/lyx10101010/embedded-benchhub/internal/config"
	"github.com/lyx10101010/embedded-benchhub/internal/drivers/esptool"
	"github.com/lyx10101010/embedded-benchhub/internal/drivers/serial"
	"github.com/lyx10101010/embedded-benchhub/internal/target"
)

// espFlasher is a console's esptool, as the target sees it.
type espFlasher struct {
	cfg       esptool.Config
	port      string
	usbSerial string
}

// Tool implements target.Flasher.
func (f *espFlasher) Tool() string { return config.FlashEsptool }

// Ready implements target.Flasher: esptool must be found before the
// port is closed for it.
func (f *espFlasher) Ready() error {
	_, err := esptool.Find(f.cfg.Program)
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
