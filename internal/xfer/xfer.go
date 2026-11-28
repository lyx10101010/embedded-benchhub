// Package xfer sends a file to a board over its serial console, the way a
// terminal program does for a bootloader that has no network: Kermit for
// U-Boot's loadb, YMODEM for loady. It also has the receiving side, as
// those bootloaders implement it, for the simulated board and for tests.
//
// The package knows nothing about consoles or control; a Link is all it
// needs.
package xfer

import (
	"context"
	"errors"
	"fmt"
	"time"
)

// Link is the serial line to the other side.
type Link interface {
	// Write sends bytes.
	Write(p []byte) (int, error)
	// Next returns the next byte received. It fails with ErrTimeout
	// when none arrives within d, and with the context's error when ctx
	// ends.
	Next(ctx context.Context, d time.Duration) (byte, error)
}

// Protocols.
const (
	Kermit = "kermit"
	Ymodem = "ymodem"
)

var (
	// ErrTimeout means nothing arrived in time.
	ErrTimeout = errors.New("timed out")
	// ErrNoReceiver means the other side never answered: the receive
	// command is not running.
	ErrNoReceiver = errors.New("the device does not answer; start its receive command first (U-Boot: loadb for Kermit, loady for YMODEM)")
	// ErrRefused means the other side stopped the transfer.
	ErrRefused = errors.New("the device stopped the transfer")
	// ErrTooManyRetries means the line is too noisy, or the other side
	// went away during the transfer.
	ErrTooManyRetries = errors.New("the transfer failed after repeated retries")
)

// Progress is told how many bytes of the file the other side has
// confirmed.
type Progress func(sent, total int64)

// StartTimeout is how long a sender waits for the receiver to show up
// before it fails with ErrNoReceiver.
var StartTimeout = 20 * time.Second

// Tuning; tests shorten the timeouts.
var (
	// replyTimeout is how long to wait for the answer to a packet.
	replyTimeout = 3 * time.Second
	// byteTimeout is how long a receiver waits for the next byte of a
	// packet before it asks again. It is shorter than replyTimeout, so the
	// sender hears the request instead of sending on its own.
	byteTimeout = time.Second
	// maxRetries is how often one packet is sent again.
	maxRetries = 10
)

// Send sends a file of size bytes with the given protocol. name is the
// file name told to the receiver.
func Send(ctx context.Context, protocol string, l Link, name string, data []byte, progress Progress) error {
	if progress == nil {
		progress = func(int64, int64) {}
	}
	switch protocol {
	case Kermit:
		return sendKermit(ctx, l, name, data, progress)
	case Ymodem:
		return sendYmodem(ctx, l, name, data, progress)
	}
	return fmt.Errorf("unknown protocol %q: use %s or %s", protocol, Kermit, Ymodem)
}

// crc16 is the CRC of XMODEM-CRC and YMODEM (CCITT polynomial, start 0).
func crc16(p []byte) uint16 {
	var crc uint16
	for _, b := range p {
		crc ^= uint16(b) << 8
		for i := 0; i < 8; i++ {
			if crc&0x8000 != 0 {
				crc = crc<<1 ^ 0x1021
			} else {
				crc <<= 1
			}
		}
	}
	return crc
}
