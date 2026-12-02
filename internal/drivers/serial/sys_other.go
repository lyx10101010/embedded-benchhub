//go:build !windows

package serial

// A write to a serial port elsewhere waits only for the line, not for the
// device to read it.
func limitWrites(any) error { return nil }

// writeTimeoutErr is nil: no write runs into a timeout here.
var writeTimeoutErr error

func cancelPending(any) {}
