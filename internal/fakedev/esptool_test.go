//go:build !windows

package fakedev

import (
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/lyx10101010/embedded-benchhub/internal/drivers/serial"
)

// The end-to-end tests rely on this: the simulated esptool fails while
// another program has the port open, as the real one does.
func TestEsptoolNeedsThePortToItself(t *testing.T) {
	dev, err := New(time.Second)
	if err != nil {
		t.Skipf("no pty: %v", err)
	}
	defer dev.Close()
	state := t.TempDir()
	t.Setenv(EnvEsptool, state)
	image := filepath.Join(t.TempDir(), "app.bin")
	if err := os.WriteFile(image, []byte("APP"), 0o644); err != nil {
		t.Fatal(err)
	}
	args := []string{"--chip", "auto", "--port", dev.Path, "--baud", "460800", "write_flash", "0x10000", image}

	open, err := serial.Opener(serial.Config{Port: dev.Path, Baud: 115200})
	if err != nil {
		t.Fatal(err)
	}
	port, err := open()
	if err != nil {
		t.Fatal(err)
	}
	if code := Esptool(args); code == 0 {
		t.Fatal("the simulated esptool ran while the port was open elsewhere")
	}
	if _, err := os.Stat(filepath.Join(state, "flash-0x10000.bin")); err == nil {
		t.Fatal("it wrote the file all the same")
	}
	_ = port.Close()
	if code := Esptool(args); code != 0 {
		t.Fatalf("exit code %d with the port free", code)
	}
	if got, _ := os.ReadFile(filepath.Join(state, "flash-0x10000.bin")); string(got) != "APP" {
		t.Fatalf("flashed %q", got)
	}
}
