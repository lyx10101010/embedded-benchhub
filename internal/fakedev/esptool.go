//go:build !windows

package fakedev

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/lyx10101010/embedded-benchhub/internal/drivers/serial"
)

// Environment of the simulated esptool. A test binary that finds
// EnvEsptool set and was started under the name "esptool" runs Esptool
// instead of its tests.
const (
	// EnvEsptool is the folder where the simulated esptool records what
	// it was asked to do: "calls" (one line of arguments per run) and a
	// copy of every file as flash-<offset>.bin.
	EnvEsptool = "BENCHHUB_FAKE_ESPTOOL"
	// EnvEsptoolFail makes the simulated esptool fail with this message.
	EnvEsptoolFail = "BENCHHUB_FAKE_ESPTOOL_FAIL"
	// EnvEsptoolWait makes the simulated esptool take this long (a Go
	// duration) once it has the port, like a large image does.
	EnvEsptoolWait = "BENCHHUB_FAKE_ESPTOOL_WAIT"
)

// Esptool stands in for Espressif's esptool: it opens the serial port the
// way the real one does, which fails while anyone else has it open, and
// records the files it would have written. It returns the exit code.
func Esptool(args []string) int {
	state := os.Getenv(EnvEsptool)
	fmt.Println("esptool.py v4.8.1")
	var port string
	cmd := -1
	for i := 0; i < len(args); i++ {
		switch a := args[i]; {
		case a == "--port" && i+1 < len(args):
			port = args[i+1]
			i++
		case strings.HasPrefix(a, "--"):
			i++ // every global option of interest takes a value
		default:
			cmd = i
		}
		if cmd >= 0 {
			break
		}
	}
	if cmd < 0 || port == "" {
		fmt.Println("usage: esptool [--port PORT] {write_flash,erase_flash} ...")
		return 2
	}
	fmt.Printf("Serial port %s\n", port)
	open, err := serial.Opener(serial.Config{Port: port, Baud: 115200})
	if err == nil {
		var p interface{ Close() error }
		if p, err = open(); err == nil {
			defer p.Close()
		}
	}
	if err != nil {
		fmt.Printf("\nA fatal error occurred: Could not open %s, the port is busy or doesn't exist.\n(%v)\n", port, err)
		return 2
	}
	record := func(name, text string) {
		f, err := os.OpenFile(filepath.Join(state, name), os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o644)
		if err != nil {
			return
		}
		defer f.Close()
		fmt.Fprintln(f, text)
	}
	record("calls", strings.Join(args, " "))
	fmt.Println("Connecting....")
	fmt.Println("Detecting chip type... ESP32-C3")
	if msg := os.Getenv(EnvEsptoolFail); msg != "" {
		fmt.Printf("\nA fatal error occurred: %s\n", msg)
		return 2
	}
	time.Sleep(150 * time.Millisecond) // long enough to be seen running
	if d, err := time.ParseDuration(os.Getenv(EnvEsptoolWait)); err == nil {
		time.Sleep(d)
	}
	switch args[cmd] {
	case "erase_flash":
		fmt.Println("Erasing flash (this may take a while)...")
		fmt.Println("Chip erase completed successfully in 0.1s")
	case "write_flash":
		rest := args[cmd+1:]
		for len(rest) > 0 && strings.HasPrefix(rest[0], "-") {
			if rest[0] == "--erase-all" {
				fmt.Println("Erasing flash (this may take a while)...")
			}
			rest = rest[1:]
		}
		if len(rest) == 0 || len(rest)%2 != 0 {
			fmt.Println("\nA fatal error occurred: write_flash needs <address> <file> pairs")
			return 2
		}
		for ; len(rest) > 0; rest = rest[2:] {
			data, err := os.ReadFile(rest[1])
			if err != nil {
				fmt.Printf("\nA fatal error occurred: %v\n", err)
				return 2
			}
			_ = os.WriteFile(filepath.Join(state, "flash-"+rest[0]+".bin"), data, 0o644)
			fmt.Printf("Writing at %s... (100 %%)\rWrote %d bytes at %s in 0.1 seconds\n", rest[0], len(data), rest[0])
			fmt.Println("Hash of data verified.")
		}
	default:
		fmt.Printf("\nA fatal error occurred: unknown command %s\n", args[cmd])
		return 2
	}
	fmt.Println("\nLeaving...")
	fmt.Println("Staying in bootloader.")
	return 0
}
