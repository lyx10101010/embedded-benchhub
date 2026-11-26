package app

import (
	"testing"

	"github.com/lyx10101010/embedded-benchhub/internal/config"
)

func TestWhichDevicesShareAPort(t *testing.T) {
	serial := func(port string) config.Target {
		return config.Target{Consoles: []config.Console{{Driver: config.DriverSerial, Port: port}}}
	}
	ssh := config.Target{Consoles: []config.Console{{Driver: config.DriverSSH, Address: "10.0.0.1:22"}}}
	jlink := func(sn string) config.Target {
		return config.Target{Probe: &config.Probe{Driver: config.ProbeJLink, Serial: sn}}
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
		{"SSH sessions", ssh, ssh, false},
		{"same J-Link", jlink("123"), jlink("123"), true},
		{"two J-Links", jlink("123"), jlink("456"), false},
		{"J-Link without serial number", jlink(""), jlink("456"), true},
		{"serial port and J-Link", serial("/dev/ttyUSB0"), jlink(""), false},
	} {
		if got := clash(c.x, c.y); got != c.want {
			t.Errorf("%s: clash = %v, want %v", c.name, got, c.want)
		}
	}
}
