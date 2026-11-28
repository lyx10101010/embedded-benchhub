//go:build !linux && !windows

package relay

import (
	"errors"
	"runtime"
)

// openHID is not written for this system yet.
func openHID() ([]hidDevice, error) {
	return nil, errors.New("USB HID relays are not supported on " + runtime.GOOS + " yet; use an LCUS serial relay")
}
