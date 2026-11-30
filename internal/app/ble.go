package app

import (
	"github.com/lyx10101010/embedded-benchhub/internal/audit"
	"github.com/lyx10101010/embedded-benchhub/internal/bluetooth"
	"github.com/lyx10101010/embedded-benchhub/internal/drivers/ble"
)

// BLEAdapter returns the bench's Bluetooth adapter; tests replace it.
var BLEAdapter = ble.System

// bleSupported says whether the bench's system has Bluetooth LE; tests
// replace it.
var bleSupported = ble.Supported

// bleLogName is the folder of the Bluetooth activity log among the
// devices' session logs. Device names start with a letter or digit, so it
// is never one of theirs.
const bleLogName = "_bluetooth"

// newBluetooth starts the bench's Bluetooth hub and writes its activity to
// the session logs.
func (a *App) newBluetooth() (*bluetooth.Hub, *audit.Log) {
	hub := bluetooth.New(BLEAdapter())
	lg, err := audit.Open(a.cfg.ResolvedLogDir(), bleLogName)
	if err != nil {
		a.logger.Warn("no Bluetooth activity log", "error", err)
		return hub, nil
	}
	lg.Follow(hub.Events())
	return hub, lg
}
