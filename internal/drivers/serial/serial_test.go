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

// An adapter without a unique USB serial number is named by Windows after
// the USB socket it is in: plugged into another socket, it is another port.
// The message for the missing port says where the same kind of adapter is
// now, as seen when the port last opened, or which USB ports there are.
func TestAMissingPortSaysWhereTheAdapterIs(t *testing.T) {
	master, slave, err := pty.Open()
	if err != nil {
		t.Skipf("no pty available: %v", err)
	}
	name := slave.Name()
	_ = slave.Close()
	ports := []PortInfo{
		{Name: name, IsUSB: true, VID: "10C4", PID: "EA60", Product: "Silicon Labs CP210x USB to UART Bridge (COM15)"},
		{Name: "COM8", IsUSB: true, VID: "10C4", PID: "EA60", SerialNumber: "0001"},
		{Name: "COM18", IsUSB: true, VID: "1A86", PID: "7523", Product: "USB-SERIAL CH340 (COM18)"},
	}
	open, err := Opener(Config{Port: name, Baud: 115200, ListPorts: func() ([]PortInfo, error) { return ports, nil }})
	if err != nil {
		t.Fatal(err)
	}
	p, err := open()
	if err != nil {
		t.Fatal(err)
	}
	_ = p.Close()
	// Unplugged, and back in another socket.
	_ = master.Close()
	ports = append(ports[1:], PortInfo{Name: "COM19", IsUSB: true, VID: "10C4", PID: "EA60", Product: "Silicon Labs CP210x USB to UART Bridge (COM19)"})
	_, err = open()
	if err == nil || !strings.Contains(err.Error(), "The same kind of adapter (Silicon Labs CP210x USB to UART Bridge, 10C4:EA60) is at COM8, COM19 now") {
		t.Fatalf("missing port: %v", err)
	}

	// A port never opened since benchhub started: the USB ports there are.
	open, _ = Opener(Config{Port: "/dev/ttyUSB-gone", Baud: 115200, ListPorts: func() ([]PortInfo, error) { return ports, nil }})
	if _, err := open(); err == nil || !strings.Contains(err.Error(), "USB serial ports now: COM8, COM18 (USB-SERIAL CH340), COM19 (Silicon Labs CP210x USB to UART Bridge)") {
		t.Fatalf("missing port never seen: %v", err)
	}
}

// Windows lists an adapter whose driver it could not start, but such a port
// has no name that opens: it is marked, and the message for it does not
// send anyone looking for another socket.
func TestAPortWithoutARunningDriver(t *testing.T) {
	ports := []PortInfo{{Name: "COM28", IsUSB: true}, {Name: "COM9"}, {Name: "/dev/ttyUSB10"}, {Name: "COM33", IsUSB: true}, {Name: "/dev/ttyUSB9"}, {Name: "COM10"}}
	arrange(ports, []string{"com9", "COM10", "COM33", "/dev/ttyUSB9", "/dev/ttyUSB10"})
	var got []string
	for _, p := range ports {
		name := p.Name
		if p.Failed {
			name += " failed"
		}
		got = append(got, name)
	}
	if want := "/dev/ttyUSB9, /dev/ttyUSB10, COM9, COM10, COM28 failed, COM33"; strings.Join(got, ", ") != want {
		t.Errorf("ports: %s\nwant   %s", strings.Join(got, ", "), want)
	}
	if out := WhereNow("COM28", nil, ports); !strings.Contains(out, "Windows has not started its driver") || strings.Contains(out, "Unplugged") {
		t.Errorf("a port without a driver: %s", out)
	}
	if out := WhereNow("COM5", nil, ports); !strings.Contains(out, "USB serial ports now: COM28 (not working), COM33") {
		t.Errorf("another port is missing: %s", out)
	}

	// When the running ports are not known, none is called failed.
	ports = []PortInfo{{Name: "COM28"}}
	if arrange(ports, nil); ports[0].Failed {
		t.Error("failed without knowing")
	}
}
