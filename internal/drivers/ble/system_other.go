//go:build !windows && !linux

package ble

import (
	"context"
	"time"
)

// Supported says whether this system has Bluetooth LE support.
const Supported = false

// System returns the PC's Bluetooth adapter. This system has no support.
func System() Adapter { return unsupported{} }

type unsupported struct{}

func (unsupported) Scan(context.Context, time.Duration) ([]Advert, error) {
	return nil, ErrUnsupported
}

func (unsupported) Connect(context.Context, string) (Conn, error) { return nil, ErrUnsupported }
