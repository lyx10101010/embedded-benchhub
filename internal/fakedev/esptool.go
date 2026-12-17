//go:build !windows

package fakedev

import (
	"bufio"
	"bytes"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/lyx10101010/embedded-benchhub/internal/drivers/serial"
)

// Environment of the simulated esptool and espefuse. A test binary that
// finds EnvEsptool set and was started under the name "esptool" runs
// Esptool instead of its tests, and under "espefuse" Espefuse.
const (
	// EnvEsptool is the folder where the simulated tools record what
	// they were asked to do: "calls" (one line of arguments per run),
	// "programs" and "dirs" (which tool ran, in which folder), "efuses"
	// (name=value of every burn) and a copy of every file written as
	// flash-<offset>.bin.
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
func Esptool(args []string) int { return espTool("esptool", args) }

// Espefuse stands in for Espressif's espefuse in the same way: it reads a
// summary of simulated eFuses and records what it is asked to burn.
func Espefuse(args []string) int { return espTool("espefuse", args) }

// globalFlags are the global options of esptool and espefuse that take
// no value.
var globalFlags = map[string]bool{"--no-stub": true, "--do-not-confirm": true, "--trace": true, "--debug": true, "-d": true, "--virt": true}

func espTool(name string, args []string) int {
	state := os.Getenv(EnvEsptool)
	fmt.Printf("%s.py v4.8.1\n", name)
	var port string
	confirmed := false
	cmd := -1
	for i := 0; i < len(args) && cmd < 0; i++ {
		switch a := args[i]; {
		case a == "--port" && i+1 < len(args):
			port = args[i+1]
			i++
		case a == "--do-not-confirm":
			confirmed = true
		case globalFlags[a] || strings.Contains(a, "="):
		case strings.HasPrefix(a, "-"):
			i++ // every other global option takes a value
		default:
			cmd = i
		}
	}
	if cmd < 0 || port == "" {
		fmt.Printf("usage: %s [--port PORT] COMMAND ...\n", name)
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
	record := func(file, text string) {
		f, err := os.OpenFile(filepath.Join(state, file), os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o644)
		if err != nil {
			return
		}
		defer f.Close()
		fmt.Fprintln(f, text)
	}
	wd, _ := os.Getwd()
	record("calls", strings.Join(args, " "))
	record("programs", name)
	record("dirs", wd)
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
	rest := args[cmd+1:]
	if name == "espefuse" {
		return efuseCommand(args[cmd], rest, confirmed, record)
	}
	switch args[cmd] {
	case "erase_flash":
		fmt.Println("Erasing flash (this may take a while)...")
		fmt.Println("Chip erase completed successfully in 0.1s")
	case "write_flash":
		var files []string
		for i := 0; i < len(rest); i++ {
			switch a := rest[i]; {
			case a == "--erase-all":
				fmt.Println("Erasing flash (this may take a while)...")
			case a == "--flash_mode" || a == "--flash_freq" || a == "--flash_size" || a == "-fm" || a == "-ff" || a == "-fs":
				i++
			case strings.HasPrefix(a, "-"):
				// --force, --encrypt, --encrypt-files, --no-progress ...
			default:
				files = append(files, a)
			}
		}
		if len(files) == 0 || len(files)%2 != 0 {
			fmt.Println("\nA fatal error occurred: write_flash needs <address> <file> pairs")
			return 2
		}
		for ; len(files) > 0; files = files[2:] {
			data, err := os.ReadFile(files[1])
			if err != nil {
				fmt.Printf("\nA fatal error occurred: %v\n", err)
				return 2
			}
			_ = os.WriteFile(filepath.Join(state, "flash-"+files[0]+".bin"), data, 0o644)
			fmt.Printf("Writing at %s... (100 %%)\rWrote %d bytes at %s in 0.1 seconds\n", files[0], len(data), files[0])
			fmt.Println("Hash of data verified.")
		}
	case "read_flash":
		if len(rest) != 3 {
			fmt.Println("\nA fatal error occurred: read_flash needs <address> <size> <file>")
			return 2
		}
		size, err := strconv.ParseInt(rest[1], 0, 64)
		if err != nil || size < 0 || size > 1<<20 {
			fmt.Printf("\nA fatal error occurred: bad size %s\n", rest[1])
			return 2
		}
		if err := os.WriteFile(rest[2], bytes.Repeat([]byte{0xA5}, int(size)), 0o644); err != nil {
			fmt.Printf("\nA fatal error occurred: %v\n", err)
			return 2
		}
		fmt.Printf("Read %d bytes at %s in 0.1 seconds\n", size, rest[0])
	case "get_security_info":
		fmt.Println("Flags: 0x00000000 (0b0)")
		fmt.Println("Flash Encryption: Disabled")
		fmt.Println("SPI Boot Crypt Count (SPI_BOOT_CRYPT_CNT): 0x0")
	default:
		fmt.Printf("\nA fatal error occurred: unknown command %s\n", args[cmd])
		return 2
	}
	fmt.Println("\nLeaving...")
	fmt.Println("Staying in bootloader.")
	return 0
}

// efuseCommand is a command of the simulated espefuse.
func efuseCommand(command string, rest []string, confirmed bool, record func(file, text string)) int {
	switch command {
	case "summary":
		if len(rest) >= 2 && rest[0] == "--format" && rest[1] == "json" {
			names := rest[2:]
			if len(names) == 0 {
				names = []string{"SECURE_BOOT_EN", "SPI_BOOT_CRYPT_CNT"}
			}
			var parts []string
			for _, n := range names {
				parts = append(parts, fmt.Sprintf("%q: {\"value\": false}", n))
			}
			fmt.Printf("{\n%s\n}\n", strings.Join(parts, ",\n"))
		} else {
			fmt.Println("Security fuses:")
			fmt.Println("SECURE_BOOT_EN (BLOCK0)                            Secure boot enabled = False R/W (0b0)")
		}
		return 0
	case "burn_efuse":
		if len(rest) < 2 {
			fmt.Println("\nA fatal error occurred: burn_efuse needs <name> <value>")
			return 2
		}
		if !confirmed {
			fmt.Println("Type 'BURN' (all capitals) to continue.")
			if line, err := bufio.NewReader(os.Stdin).ReadString('\n'); err != nil || strings.TrimSpace(line) != "BURN" {
				fmt.Println("\nA fatal error occurred: EOFError")
				return 2
			}
		}
		record("efuses", rest[0]+"="+rest[1])
		fmt.Printf("BURN BLOCK0  - OK (all write block bits are set)\nSuccessful\n")
		return 0
	}
	fmt.Printf("\nA fatal error occurred: unknown command %s\n", command)
	return 2
}
