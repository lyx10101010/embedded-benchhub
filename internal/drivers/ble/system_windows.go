package ble

import "tinygo.org/x/bluetooth"

// properties returns what a characteristic allows. The bits are those of
// the Bluetooth specification.
func properties(c bluetooth.DeviceCharacteristic) []string {
	bits := c.Properties()
	out := []string{}
	for _, p := range []struct {
		bit  uint32
		name string
	}{{0x02, PropRead}, {0x08, PropWrite}, {0x04, PropWriteNoResponse}, {0x10, PropNotify}, {0x20, PropIndicate}} {
		if bits&p.bit != 0 {
			out = append(out, p.name)
		}
	}
	return out
}
