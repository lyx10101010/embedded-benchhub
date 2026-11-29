package ble

import (
	"strings"
	"testing"
)

func TestUUID(t *testing.T) {
	for in, want := range map[string]string{
		"2a19":                                 "2a19",
		" 0x2A19 ":                             "2a19",
		"00002A19-0000-1000-8000-00805F9B34FB": "2a19",
		"12345678":                             "12345678-0000-1000-8000-00805f9b34fb",
		"6E400001-B5A3-F393-E0A9-E50E24DCCA9E": "6e400001-b5a3-f393-e0a9-e50e24dcca9e",
	} {
		if got, err := UUID(in); err != nil || got != want {
			t.Errorf("UUID(%q) = %q, %v; want %q", in, got, err, want)
		}
	}
	for _, in := range []string{"", "2a1", "zzzz", "6e400001b5a3f393e0a9e50e24dcca9e", "6e400001-b5a3-f393-e0a9-e50e24dcca9z"} {
		if got, err := UUID(in); err == nil {
			t.Errorf("UUID(%q) = %q, want an error", in, got)
		}
	}
}

func TestAddress(t *testing.T) {
	if got, err := Address(" c0-11-22-33-44-5f "); err != nil || got != "C0:11:22:33:44:5F" {
		t.Errorf("got %q, %v", got, err)
	}
	for _, in := range []string{"", "C0:11:22:33:44", "C0:11:22:33:44:5G", "C011:22:33:44:55:66", "C0:11:22:33:44:555"} {
		if got, err := Address(in); err == nil {
			t.Errorf("Address(%q) = %q, want an error", in, got)
		}
	}
}

func TestFind(t *testing.T) {
	svcs := []Service{
		{UUID: "180f", Characteristics: []Characteristic{{UUID: "2a19"}, {UUID: "2a00"}}},
		{UUID: "6e400001-b5a3-f393-e0a9-e50e24dcca9e", Characteristics: []Characteristic{{UUID: "2a00"}}},
	}
	if si, ci, err := Find(svcs, "", "0x2A19"); err != nil || si != 0 || ci != 0 {
		t.Errorf("2a19: %d, %d, %v", si, ci, err)
	}
	if _, _, err := Find(svcs, "", "2a00"); err == nil || !strings.Contains(err.Error(), "name the service") {
		t.Errorf("a characteristic in two services: %v", err)
	}
	if si, ci, err := Find(svcs, "6E400001-B5A3-F393-E0A9-E50E24DCCA9E", "2a00"); err != nil || si != 1 || ci != 0 {
		t.Errorf("with the service: %d, %d, %v", si, ci, err)
	}
	if _, _, err := Find(svcs, "", "2a01"); err == nil || !strings.Contains(err.Error(), "it has: 2a19, 2a00, 2a00") {
		t.Errorf("a missing characteristic: %v", err)
	}
	if _, _, err := Find(svcs, "1800", "2a00"); err == nil || !strings.Contains(err.Error(), "no service 1800") {
		t.Errorf("a missing service: %v", err)
	}
	if _, _, err := Find(svcs, "", "nope"); err == nil {
		t.Error("a bad UUID was accepted")
	}
}

func TestAllows(t *testing.T) {
	if !(Characteristic{}).Allows(PropWrite) {
		t.Error("unknown properties must allow everything")
	}
	c := Characteristic{Properties: []string{PropRead}}
	if !c.Allows(PropRead) || c.Allows(PropWrite) {
		t.Error("read-only characteristic")
	}
}
