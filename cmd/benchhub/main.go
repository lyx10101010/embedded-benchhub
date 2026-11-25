// Command benchhub shares the hardware on a bench (serial consoles today)
// between humans in a browser and AI agents over MCP.
package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"os"
	"os/signal"
	"strings"
	"syscall"
	"text/tabwriter"
	"time"

	"github.com/lyx10101010/embedded-benchhub/internal/app"
	"github.com/lyx10101010/embedded-benchhub/internal/config"
	"github.com/lyx10101010/embedded-benchhub/internal/drivers/serial"
)

// version is set at build time with -ldflags "-X main.version=...".
var version = "dev"

const usage = `benchhub - share bench hardware between humans and AI agents

Usage:
  benchhub serve [-config benchhub.yaml]   run the server
  benchhub init  [-config benchhub.yaml] [-port COM3]
                                           write a starter config with fresh tokens
  benchhub ports                           list serial ports on this machine
  benchhub version                         print the version

Running benchhub with no command is the same as "benchhub serve".
`

func main() {
	args := os.Args[1:]
	cmd := "serve"
	if len(args) > 0 && !strings.HasPrefix(args[0], "-") {
		cmd, args = args[0], args[1:]
	}
	var err error
	switch cmd {
	case "serve":
		err = runServe(args)
	case "init":
		err = runInit(args)
	case "ports":
		err = runPorts(os.Stdout)
	case "version":
		fmt.Println("benchhub", version)
	case "help", "-h", "--help":
		fmt.Print(usage)
	default:
		fmt.Fprintf(os.Stderr, "unknown command %q\n\n%s", cmd, usage)
		os.Exit(2)
	}
	if err != nil {
		fmt.Fprintln(os.Stderr, "benchhub:", err)
		os.Exit(1)
	}
}

func runInit(args []string) error {
	fs := flag.NewFlagSet("init", flag.ExitOnError)
	path := fs.String("config", "benchhub.yaml", "configuration file to create")
	port := fs.String("port", "", "serial port of the first console, for example COM3 or /dev/ttyUSB0")
	_ = fs.Parse(args)
	if err := config.WriteStarter(*path, *port); err != nil {
		if errors.Is(err, os.ErrExist) {
			return fmt.Errorf("%s already exists; edit it or choose another path", *path)
		}
		return err
	}
	fmt.Printf("Created %s with fresh access tokens.\n", *path)
	fmt.Println("Edit the console port and baud rate, then run: benchhub serve -config", *path)
	return nil
}

func runPorts(w io.Writer) error {
	ports, err := serial.List()
	if err != nil {
		return err
	}
	if len(ports) == 0 {
		fmt.Fprintln(w, "no serial ports found")
		return nil
	}
	tw := tabwriter.NewWriter(w, 0, 4, 2, ' ', 0)
	fmt.Fprintln(tw, "PORT\tUSB\tVID:PID\tSERIAL\tPRODUCT")
	for _, p := range ports {
		id := ""
		if p.IsUSB {
			id = p.VID + ":" + p.PID
		}
		fmt.Fprintf(tw, "%s\t%v\t%s\t%s\t%s\n", p.Name, p.IsUSB, id, p.SerialNumber, p.Product)
	}
	return tw.Flush()
}

func runServe(args []string) error {
	fs := flag.NewFlagSet("serve", flag.ExitOnError)
	path := fs.String("config", "benchhub.yaml", "configuration file")
	_ = fs.Parse(args)

	cfg, err := config.Load(*path)
	if errors.Is(err, os.ErrNotExist) {
		return fmt.Errorf("%s not found; create one with: benchhub init -config %s", *path, *path)
	}
	if err != nil {
		return err
	}
	logger := slog.New(slog.NewTextHandler(os.Stderr, nil))

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	a, err := app.New(cfg, version, logger)
	if err != nil {
		return err
	}
	defer a.Close()
	a.Start(ctx)

	ln, err := net.Listen("tcp", cfg.Listen)
	if err != nil {
		return err
	}
	httpSrv := &http.Server{Handler: a.Handler(), ReadHeaderTimeout: 10 * time.Second}
	printBanner(cfg, ln.Addr().String())

	errc := make(chan error, 1)
	go func() { errc <- httpSrv.Serve(ln) }()
	select {
	case err := <-errc:
		return err
	case <-ctx.Done():
	}
	logger.Info("shutting down")
	sctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	return httpSrv.Shutdown(sctx)
}

func printBanner(cfg *config.Config, addr string) {
	host, port, _ := net.SplitHostPort(addr)
	shown := host
	if host == "0.0.0.0" || host == "::" {
		shown = "<this-machine-ip>"
	}
	fmt.Printf("benchhub %s\n", version)
	fmt.Printf("  web UI : http://%s:%s/\n", shown, port)
	fmt.Printf("  MCP    : http://%s:%s/mcp\n", shown, port)
	fmt.Printf("  config : %s\n", cfg.Path)
	fmt.Printf("  logs   : %s\n", cfg.LogDir)
	if host == "127.0.0.1" || host == "localhost" || host == "::1" {
		fmt.Println("  note   : listening on this machine only; set listen: 0.0.0.0:" + port + " to share it on your LAN")
	}
	fmt.Println("Tokens are in the config file. Press Ctrl+C to stop.")
}
