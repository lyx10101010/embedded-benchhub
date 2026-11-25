//go:build linux || darwin

package serial

import (
	"context"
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
