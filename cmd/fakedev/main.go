//go:build !windows

// Command fakedev runs simulated boards so benchhub can be tried without
// hardware:
//
//   - a serial board on a pseudo terminal (bootloader with an autoboot
//     countdown, then a Linux shell); point a serial console at the printed
//     path;
//   - with -ssh, also an SSH login (user root, password "secret") on a
//     localhost port; point an SSH console at the printed address.
package main

import (
	"flag"
	"fmt"
	"os"
	"os/signal"
	"time"

	"github.com/lyx10101010/embedded-benchhub/internal/fakedev"
	"github.com/lyx10101010/embedded-benchhub/internal/fakessh"
)

func main() {
	countdown := flag.Duration("countdown", 2*time.Second, "autoboot countdown")
	delay := flag.Duration("delay", 2*time.Second, "wait before powering on, so benchhub can open the port")
	withSSH := flag.Bool("ssh", false, "also start an SSH login on localhost")
	flag.Parse()
	d, err := fakedev.New(*countdown)
	if err != nil {
		fmt.Fprintln(os.Stderr, "fakedev:", err)
		os.Exit(1)
	}
	fmt.Println(d.Path)
	if *withSSH {
		srv, err := fakessh.Start("root", "secret")
		if err != nil {
			fmt.Fprintln(os.Stderr, "fakedev ssh:", err)
			os.Exit(1)
		}
		defer srv.Close()
		fmt.Printf("ssh %s user root password secret\n", srv.Addr)
	}
	time.Sleep(*delay)
	d.Start()
	sig := make(chan os.Signal, 1)
	signal.Notify(sig, os.Interrupt)
	<-sig
	_ = d.Close()
}
