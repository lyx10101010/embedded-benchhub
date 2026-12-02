package serial

import (
	"time"

	"golang.org/x/sys/windows"
)

// writeTimeout is how long Windows lets one write wait for a device that
// does not take it. Without it the write waits forever, and neither
// PurgeComm nor closing the handle ends it on every driver: the port stays
// open in the system until the device is unplugged.
const writeTimeout = 3 * time.Second

// writeTimeoutErr is how a write that ran into writeTimeout fails.
var writeTimeoutErr error = windows.ERROR_SEM_TIMEOUT

// limitWrites makes the driver end a write the device has not taken within
// writeTimeout; the write then returns having sent less, or nothing.
func limitWrites(p any) error {
	h, ok := handleOf(p)
	if !ok {
		return nil
	}
	var t windows.CommTimeouts
	if err := windows.GetCommTimeouts(windows.Handle(h), &t); err != nil {
		return err
	}
	t.WriteTotalTimeoutConstant = uint32(writeTimeout.Milliseconds())
	t.WriteTotalTimeoutMultiplier = 1 // a millisecond a byte: 9600 baud
	return windows.SetCommTimeouts(windows.Handle(h), &t)
}

// cancelPending cancels every read and write still under way on the port.
func cancelPending(p any) {
	if h, ok := handleOf(p); ok {
		_ = windows.CancelIoEx(windows.Handle(h), nil)
	}
}
