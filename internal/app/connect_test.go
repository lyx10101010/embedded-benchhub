package app

import (
	"testing"

	"github.com/lyx10101010/embedded-benchhub/internal/config"
)

func TestWhichDevicesShareAPort(t *testing.T) {
	serial := func(port string) config.Target {
		return config.Target{Consoles: []config.Console{{Driver: config.DriverSerial, Port: port}}}
	}
	usb := func(port, sn string) config.Target {
		return config.Target{Consoles: []config.Console{{Driver: config.DriverSerial, Port: port, USBSerial: sn}}}
	}
	ssh := config.Target{Consoles: []config.Console{{Driver: config.DriverSSH, Address: "10.0.0.1:22"}}}
	jlink := func(sn string) config.Target {
		return config.Target{Probe: &config.Probe{Driver: config.ProbeJLink, Serial: sn}}
	}
	ocd := func(adapter, target, sn string) config.Target {
		return config.Target{Probe: &config.Probe{Driver: config.ProbeOpenOCD, Adapter: adapter, Target: target, Serial: sn}}
	}
	clash := func(x, y config.Target) bool {
		for _, u := range usesOf(x) {
			for _, v := range usesOf(y) {
				if u.clashes(v) {
					return true
				}
			}
		}
		return false
	}
	for _, c := range []struct {
		name string
		x, y config.Target
		want bool
	}{
		{"same serial port", serial("/dev/ttyUSB0"), serial("/dev/ttyUSB0"), true},
		{"other serial port", serial("/dev/ttyUSB0"), serial("/dev/ttyUSB1"), false},
		{"same adapter, same port", usb("/dev/ttyUSB0", "A1"), usb("/dev/ttyUSB0", "a1"), true},
		{"two ports of one adapter", usb("/dev/ttyUSB0", "A1"), usb("/dev/ttyUSB1", "A1"), false},
		{"two adapters whose last port names are the same", usb("/dev/ttyUSB0", "A1"), usb("/dev/ttyUSB0", "B2"), false},
		{"an adapter and its port by name", usb("/dev/ttyUSB0", "A1"), serial("/dev/ttyUSB0"), true},
		{"same adapter, never connected", usb("", "A1"), usb("", "A1"), true},
		{"SSH sessions", ssh, ssh, false},
		{"same J-Link", jlink("123"), jlink("123"), true},
		{"two J-Links", jlink("123"), jlink("456"), false},
		{"J-Link without serial number", jlink(""), jlink("456"), true},
		{"serial port and J-Link", serial("/dev/ttyUSB0"), jlink(""), false},
		{"same OpenOCD adapter without serial number", ocd("interface/cmsis-dap.cfg", "target/rp2350.cfg", ""), ocd("interface/cmsis-dap.cfg", "target/stm32f4x.cfg", ""), true},
		{"same OpenOCD adapter, one serial number", ocd("interface/cmsis-dap.cfg", "target/rp2350.cfg", "E1"), ocd("interface/cmsis-dap.cfg", "target/rp2350.cfg", ""), true},
		{"two probes of one kind", ocd("interface/cmsis-dap.cfg", "target/rp2350.cfg", "E1"), ocd("interface/cmsis-dap.cfg", "target/rp2350.cfg", "E2"), false},
		{"CMSIS-DAP and an ESP32's own JTAG", ocd("interface/cmsis-dap.cfg", "target/rp2350.cfg", ""), ocd("", "board/esp32s3-builtin.cfg", ""), false},
		{"CMSIS-DAP and ST-Link", ocd("interface/cmsis-dap.cfg", "target/rp2350.cfg", ""), ocd("interface/stlink.cfg", "target/stm32f4x.cfg", ""), false},
		{"one board script, written two ways", ocd("", "board/esp32s3-builtin.cfg", ""), ocd("", `board\ESP32S3-builtin.cfg`, ""), true},
	} {
		if got := clash(c.x, c.y); got != c.want {
			t.Errorf("%s: clash = %v, want %v", c.name, got, c.want)
		}
	}
}
