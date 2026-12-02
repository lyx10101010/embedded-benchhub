//go:build !windows

package serial

// A write to a serial port elsewhere waits only for the line, not for the
// device to read it.
func limitWrites(any) error { return nil }
func cancelPending(any)     {}
