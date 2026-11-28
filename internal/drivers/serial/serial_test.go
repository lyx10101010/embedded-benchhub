//go:build linux || darwin

package serial

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/creack/pty"

	"github.com/lyx10101010/embedded-benchhub/internal/stream"
)

// TestPTYRoundTrip drives the real driver against a pseudo terminal, which
// stands in for a USB serial adapter.
func TestPTYRoundTrip(t *testing.T) {
	master, slave, err := pty.Open()
	if err != nil {
		t.Skipf("no pty available: %v", err)
	}
	defer master.Close()
	name := slave.Name()
	_ = slave.Close()

	open, err := Opener(Config{Port: name, Baud: 57600})
	if err != nil {
		t.Fatal(err)
	}
	c := stream.NewConsole(stream.ConsoleOptions{Name: "uart0", Open: open})
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	go c.Run(ctx)
	deadline := time.Now().Add(2 * time.Second)
	for !c.Status().Connected {
		if time.Now().After(deadline) {
			t.Fatalf("console never connected: %+v", c.Status())
		}
		time.Sleep(5 * time.Millisecond)
	}

	if _, err := master.Write([]byte("U-Boot 1.1.3\r\n")); err != nil {
		t.Fatal(err)
	}
	for c.Status().End < 14 {
		if time.Now().After(deadline) {
			t.Fatalf("data never arrived: %+v", c.Status())
		}
		time.Sleep(5 * time.Millisecond)
	}
	if err := c.Write([]byte("4")); err != nil {
		t.Fatal(err)
	}
	buf := make([]byte, 8)
	_ = master.SetReadDeadline(time.Now().Add(2 * time.Second))
	n, err := master.Read(buf)
	if err != nil || string(buf[:n]) != "4" {
		t.Fatalf("device read %q, %v", buf[:n], err)
	}
	if err := c.SetBaud(115200); err != nil {
		t.Fatalf("SetBaud: %v", err)
	}
}

func TestBadConfig(t *testing.T) {
	if _, err := Opener(Config{Port: "x", Parity: "weird"}); err == nil {
		t.Fatal("expected parity error")
	}
	if _, err := Opener(Config{Port: "x", StopBits: "3"}); err == nil {
		t.Fatal("expected stop bits error")
	}
	if _, err := Opener(Config{}); err == nil {
		t.Fatal("expected missing port error")
	}
}

func TestResolveFindsTheAdapterBySerialNumber(t *testing.T) {
	usb := func(name, sn string) PortInfo { return PortInfo{Name: name, IsUSB: true, SerialNumber: sn} }
	for _, c := range []struct {
		name    string
		ports   []PortInfo
		port    string
		want    string
		wantErr string
	}{
		{"moved to another port", []PortInfo{usb("/dev/ttyUSB3", "A50285BI"), usb("/dev/ttyUSB0", "OTHER")}, "/dev/ttyUSB0", "/dev/ttyUSB3", ""},
		{"serial numbers ignore case", []PortInfo{usb("COM9", "a50285bi")}, "COM5", "COM9", ""},
		{"not plugged in", []PortInfo{usb("/dev/ttyUSB0", "OTHER")}, "/dev/ttyUSB0", "", "not plugged in"},
		{"a port that is not USB never matches", []PortInfo{{Name: "/dev/ttyS0", SerialNumber: "A50285BI"}}, "/dev/ttyS0", "", "not plugged in"},
		{"two ports of one adapter: the last name decides", []PortInfo{usb("COM7", "A50285BI"), usb("COM8", "A50285BI")}, "com8", "COM8", ""},
		{"same number twice and the last name is gone", []PortInfo{usb("COM7", "A50285BI"), usb("COM8", "A50285BI")}, "COM3", "", "2 ports have the USB serial number A50285BI (COM7, COM8)"},
	} {
		got, err := Resolve(c.ports, c.port, "A50285BI")
		if c.wantErr != "" {
			if err == nil || !strings.Contains(err.Error(), c.wantErr) {
				t.Errorf("%s: err = %v, want %q", c.name, err, c.wantErr)
			}
			continue
		}
		if err != nil || got != c.want {
			t.Errorf("%s: got %q, %v; want %q", c.name, got, err, c.want)
		}
	}
}

// TestOpenerFollowsTheAdapter opens a port whose configured name is stale:
// the adapter is found by its serial number, and again after it moves.
func TestOpenerFollowsTheAdapter(t *testing.T) {
	openPTY := func() string {
		master, slave, err := pty.Open()
		if err != nil {
			t.Skipf("no pty available: %v", err)
		}
		t.Cleanup(func() { _ = master.Close() })
		name := slave.Name()
		_ = slave.Close()
		return name
	}
	first, second := openPTY(), openPTY()
	now := first
	var seen []string
	open, err := Opener(Config{
		Port: "/dev/ttyUSB-gone", USBSerial: "A50285BI",
		ListPorts: func() ([]PortInfo, error) {
			return []PortInfo{{Name: now, IsUSB: true, SerialNumber: "A50285BI"}}, nil
		},
		OnPort: func(name string) { seen = append(seen, name) },
	})
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{first, second} {
		now = want
		p, err := open()
		if err != nil {
			t.Fatalf("open: %v", err)
		}
		_ = p.Close()
	}
	if len(seen) != 2 || seen[0] != first || seen[1] != second {
		t.Fatalf("ports reported: %q, want %q then %q", seen, first, second)
	}
	now = "/dev/nothing"
	open2, _ := Opener(Config{USBSerial: "A50285BI", ListPorts: func() ([]PortInfo, error) { return nil, nil }})
	if _, err := open2(); err == nil || !strings.Contains(err.Error(), "not plugged in") {
		t.Fatalf("missing adapter: %v", err)
	}
}
