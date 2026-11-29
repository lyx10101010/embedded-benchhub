package ble

import "tinygo.org/x/bluetooth"

// properties returns nil: the library does not pass on what BlueZ knows
// about a characteristic, so the board answers for itself.
func properties(bluetooth.DeviceCharacteristic) []string { return nil }
