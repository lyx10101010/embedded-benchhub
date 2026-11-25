//go:build !windows

// Command fakedev runs a simulated board (bootloader with a 2 s autoboot
// countdown, then a Linux shell) on a pseudo terminal, so benchhub can be
// tried without hardware. Point a console's port at the printed path.
package main

import (
	"flag"
	"fmt"
	"os"
	"os/signal"
	"time"

	"github.com/lyx10101010/embedded-benchhub/internal/fakedev"
)

func main() {
	countdown := flag.Duration("countdown", 2*time.Second, "autoboot countdown")
	delay := flag.Duration("delay", 2*time.Second, "wait before powering on, so benchhub can open the port")
	flag.Parse()
	d, err := fakedev.New(*countdown)
	if err != nil {
		fmt.Fprintln(os.Stderr, "fakedev:", err)
		os.Exit(1)
	}
	fmt.Println(d.Path)
	time.Sleep(*delay)
	d.Start()
	sig := make(chan os.Signal, 1)
	signal.Notify(sig, os.Interrupt)
	<-sig
	_ = d.Close()
}
