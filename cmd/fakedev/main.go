//go:build !windows

// Command fakedev runs simulated boards so benchhub can be tried without
// hardware:
//
//   - a serial board on a pseudo terminal (bootloader with an autoboot
//     countdown, then a Linux shell); point a serial console at the printed
//     path;
//   - with -ssh, also an SSH login (user root, password "secret", or the
//     -ssh-password value; empty for none) on a localhost port; point an
//     SSH console at the printed address;
//   - with -login USER:PASSWORD, the board asks for a login on the console
//     after every boot, to try the automatic login;
//   - with -relay, also an LCUS relay board on a second pseudo terminal,
//     wired into the board's supply; give the device a power switch on the
//     printed path;
//   - with -jlink DIR, a fake J-Link installation in DIR (links to this
//     program, which then acts as the SEGGER tools, nrfutil and OpenOCD);
//     set a probe's J-Link software folder, its nrfutil path for Nordic
//     chips, or its OpenOCD program, to DIR. Its flash image and log live in DIR too.
//   - with -esptool DIR, a fake esptool and espefuse in DIR (links to
//     this program);
//     set it as the program of the serial console's flashing tool. What
//     it "flashes" is copied to DIR.
package main

import (
	"flag"
	"fmt"
	"os"
	"os/signal"
	"path/filepath"
	"strings"
	"time"

	"github.com/lyx10101010/embedded-benchhub/internal/fakedev"
	"github.com/lyx10101010/embedded-benchhub/internal/fakejlink"
	"github.com/lyx10101010/embedded-benchhub/internal/fakessh"
)

func main() {
	if base := filepath.Base(os.Args[0]); strings.HasPrefix(base, "JLink") || base == "nrfutil" || base == "openocd" {
		if os.Getenv(fakejlink.EnvState) == "" {
			exe, _ := os.Executable()
			_ = os.Setenv(fakejlink.EnvState, filepath.Dir(exe))
		}
		os.Exit(fakejlink.Main(os.Args))
	}
	if base := filepath.Base(os.Args[0]); strings.HasPrefix(base, "esptool") || strings.HasPrefix(base, "espefuse") {
		if os.Getenv(fakedev.EnvEsptool) == "" {
			// The folder of the link benchhub ran, not of this program.
			dir, _ := filepath.Abs(filepath.Dir(os.Args[0]))
			_ = os.Setenv(fakedev.EnvEsptool, dir)
		}
		if strings.HasPrefix(base, "espefuse") {
			os.Exit(fakedev.Espefuse(os.Args[1:]))
		}
		os.Exit(fakedev.Esptool(os.Args[1:]))
	}
	countdown := flag.Duration("countdown", 2*time.Second, "autoboot countdown")
	delay := flag.Duration("delay", 2*time.Second, "wait before powering on, so benchhub can open the port")
	withSSH := flag.Bool("ssh", false, "also start an SSH login on localhost")
	sshPassword := flag.String("ssh-password", "secret", "root's password for -ssh; empty lets root in without one")
	withRelay := flag.Bool("relay", false, "also start a relay board that switches the board's power")
	login := flag.String("login", "", "make the board ask for a login after every boot: USER or USER:PASSWORD")
	jlinkDir := flag.String("jlink", "", "create a fake J-Link installation in this folder")
	esptoolDir := flag.String("esptool", "", "create a fake esptool in this folder")
	flag.Parse()
	if *esptoolDir != "" {
		if err := linkTools(*esptoolDir, "esptool", "espefuse"); err != nil {
			fmt.Fprintln(os.Stderr, "fakedev esptool:", err)
			os.Exit(1)
		}
		fmt.Printf("esptool program %s\n", filepath.Join(*esptoolDir, "esptool"))
	}
	if *jlinkDir != "" {
		if err := fakeJLink(*jlinkDir); err != nil {
			fmt.Fprintln(os.Stderr, "fakedev jlink:", err)
			os.Exit(1)
		}
		fmt.Printf("J-Link software folder %s\n", *jlinkDir)
	}
	d, err := fakedev.New(*countdown)
	if err != nil {
		fmt.Fprintln(os.Stderr, "fakedev:", err)
		os.Exit(1)
	}
	if *login != "" {
		user, password, _ := strings.Cut(*login, ":")
		d.Login = &fakedev.Credentials{User: user, Password: password}
	}
	fmt.Println(d.Path)
	if *withRelay {
		r, err := fakedev.WireTo(d)
		if err != nil {
			fmt.Fprintln(os.Stderr, "fakedev relay:", err)
			os.Exit(1)
		}
		defer r.Close()
		fmt.Printf("relay %s (LCUS, relay 1, normally closed)\n", r.Path)
	}
	if *withSSH {
		srv, err := fakessh.Start("root", *sshPassword)
		if err != nil {
			fmt.Fprintln(os.Stderr, "fakedev ssh:", err)
			os.Exit(1)
		}
		defer srv.Close()
		if *sshPassword == "" {
			fmt.Printf("ssh %s user root, no password\n", srv.Addr)
		} else {
			fmt.Printf("ssh %s user root password %s\n", srv.Addr, *sshPassword)
		}
	}
	time.Sleep(*delay)
	d.Start()
	sig := make(chan os.Signal, 1)
	signal.Notify(sig, os.Interrupt)
	<-sig
	_ = d.Close()
}

// fakeJLink links the SEGGER tool names and nrfutil in dir to this program.
func fakeJLink(dir string) error {
	return linkTools(dir, "JLinkGDBServerCLExe", "JLinkExe", "nrfutil", "openocd")
}

// linkTools links the given program names in dir to this program.
func linkTools(dir string, names ...string) error {
	exe, err := os.Executable()
	if err != nil {
		return err
	}
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return err
	}
	for _, name := range names {
		link := filepath.Join(dir, name)
		_ = os.Remove(link)
		if err := os.Symlink(exe, link); err != nil {
			return err
		}
	}
	return nil
}
