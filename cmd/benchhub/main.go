// Command benchhub shares the hardware on a bench (serial consoles today)
// between humans in a browser and AI agents over MCP.
//
// Run it with no arguments: it creates its configuration on first start,
// listens on the LAN and opens the web UI, where devices are added.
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
	"path/filepath"
	"strings"
	"syscall"
	"text/tabwriter"
	"time"

	"github.com/lyx10101010/embedded-benchhub/internal/app"
	"github.com/lyx10101010/embedded-benchhub/internal/config"
	"github.com/lyx10101010/embedded-benchhub/internal/drivers/serial"
	"github.com/lyx10101010/embedded-benchhub/internal/sshserver"
)

// version is set at build time with -ldflags "-X main.version=...".
var version = "dev"

const usage = `benchhub - share bench hardware between humans and AI agents

Usage:
  benchhub [serve] [-config FILE] [-listen ADDR] [-no-browser]
                         run the server (the default). The configuration is
                         created on first start; add devices in the web UI.
  benchhub ports         list serial ports on this machine
  benchhub init [-config FILE] [-port COM3]
                         write a configuration without starting the server
  benchhub version       print the version

The configuration defaults to benchhub.yaml next to the executable (or in
the current directory if one exists there).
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
		waitIfDoubleClicked()
		os.Exit(1)
	}
}

// defaultConfigPath prefers ./benchhub.yaml when it exists, otherwise the
// file next to the executable, so double-clicking the program on Windows
// keeps its configuration beside it.
func defaultConfigPath() string {
	const name = "benchhub.yaml"
	if _, err := os.Stat(name); err == nil {
		return name
	}
	exe, err := os.Executable()
	if err != nil {
		return name
	}
	if resolved, err := filepath.EvalSymlinks(exe); err == nil {
		exe = resolved
	}
	dir := filepath.Dir(exe)
	if strings.Contains(dir, "go-build") { // "go run" builds into a temp dir
		return name
	}
	return filepath.Join(dir, name)
}

func runInit(args []string) error {
	fs := flag.NewFlagSet("init", flag.ExitOnError)
	path := fs.String("config", defaultConfigPath(), "configuration file to create")
	port := fs.String("port", "", "serial port of a first device, for example COM3 or /dev/ttyUSB0")
	_ = fs.Parse(args)
	if err := config.WriteStarter(*path, *port); err != nil {
		if errors.Is(err, os.ErrExist) {
			return fmt.Errorf("%s already exists", *path)
		}
		return err
	}
	fmt.Printf("Created %s. Start the server with: benchhub -config %s\n", *path, *path)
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
	path := fs.String("config", defaultConfigPath(), "configuration file (created if missing)")
	listen := fs.String("listen", "", "override the listen address, for example 127.0.0.1:7300")
	noBrowser := fs.Bool("no-browser", false, "do not open the web UI in a browser")
	_ = fs.Parse(args)

	cfg, created, err := config.LoadOrCreate(*path)
	if err != nil {
		return err
	}
	if *listen != "" {
		cfg.Listen = *listen
	}
	logger := slog.New(slog.NewTextHandler(os.Stderr, nil))

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	a, err := app.New(cfg, version, logger)
	if err != nil {
		return err
	}
	defer a.Close()

	ln, err := net.Listen("tcp", cfg.Listen)
	if err != nil {
		return fmt.Errorf("cannot listen on %s: %w (is benchhub already running?)", cfg.Listen, err)
	}
	a.SetListenAddr(ln.Addr())
	a.Start(ctx)

	var sshLn net.Listener
	if addr := cfg.SSHAddress(); addr != "" {
		key, err := sshserver.LoadOrCreateHostKey(cfg.ResolvedSSHHostKey())
		if err != nil {
			return fmt.Errorf("ssh host key: %w", err)
		}
		if sshLn, err = net.Listen("tcp", addr); err != nil {
			logger.Warn("SSH server disabled", "listen", addr, "error", err)
		} else {
			a.SetSSHAddr(sshLn.Addr())
			go func() {
				if err := a.SSHServer(key).Serve(ctx, sshLn); err != nil {
					logger.Warn("SSH server stopped", "error", err)
				}
			}()
		}
	}
	httpSrv := &http.Server{Handler: a.Handler(), ReadHeaderTimeout: 10 * time.Second}

	_, port, _ := net.SplitHostPort(ln.Addr().String())
	local := "http://localhost:" + port + "/"
	fmt.Printf("benchhub %s\n", version)
	if created {
		fmt.Printf("  created %s\n", cfg.Path)
	} else {
		fmt.Printf("  config  %s\n", cfg.Path)
	}
	fmt.Printf("  open    %s   (this machine, no token needed)\n", local)
	if st := a.Settings(); len(st.Addresses) > 0 {
		for i, ad := range st.Addresses {
			if i == 3 {
				fmt.Printf("          and %d more addresses (see Connect AI & people in the web UI)\n", len(st.Addresses)-3)
				break
			}
			fmt.Printf("  LAN     %s/\n", ad.Base)
		}
	}
	if sshLn != nil {
		_, sshPort, _ := net.SplitHostPort(sshLn.Addr().String())
		fmt.Printf("  ssh     ssh -p %s <device>@<this machine>   (password: share-link token)\n", sshPort)
	}
	fmt.Println("Press Ctrl+C to stop.")
	if !*noBrowser {
		openBrowser(local)
	}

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
