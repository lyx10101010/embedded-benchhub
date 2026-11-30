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
	"os"
	"os/signal"
	"path/filepath"
	"runtime/debug"
	"strings"
	"syscall"
	"text/tabwriter"

	"github.com/lyx10101010/embedded-benchhub/internal/app"
	"github.com/lyx10101010/embedded-benchhub/internal/config"
	"github.com/lyx10101010/embedded-benchhub/internal/drivers/serial"
)

// version is set at build time with -ldflags "-X main.version=...".
var version = "dev"

const usage = `benchhub - share bench hardware between humans and AI agents

Usage:
  benchhub [serve] [-config FILE] [-listen ADDR] [-no-browser] [-no-tray]
                         run the server (the default). The configuration is
                         created on first start; add devices in the web UI.
  benchhub ports         list serial ports on this machine
  benchhub init [-config FILE] [-port COM3]
                         write a configuration without starting the server
  benchhub version       print the version

Client commands talk to a running benchhub (-url, or $BENCHHUB_URL; default
http://localhost:7300) with a token ($BENCHHUB_TOKEN, or -token). On the
bench machine no token is needed.
  benchhub list                      list the devices
  benchhub status DEVICE             a device's consoles and who holds control
  benchhub read DEVICE               print the newest console output
  benchhub exec DEVICE COMMAND...    run a command and print its output
  benchhub connect | disconnect DEVICE
                                     open or close the device's ports
  benchhub take | release DEVICE     take control, or give it back
  benchhub send DEVICE FILE          send a file to a bootloader over the
                                     console (-protocol kermit|ymodem,
                                     -command "loadb")
  benchhub flash DEVICE [ADDRESS FILE]...
                                     program a chip over its serial console
                                     with the console's tool (esptool);
                                     -erase-all wipes the flash first
  benchhub power DEVICE [on | off | cycle | status]
                                     switch the device's power supply
  benchhub ble scan                  list the Bluetooth LE devices that
                                     advertise near the bench (-seconds N)
  benchhub attach DEVICE             open the console in this terminal
Add -h after a command for its flags, for example -console NAME and -json.

The configuration defaults to benchhub.yaml next to the executable (or in
the current directory if one exists there).
`

func main() {
	args := os.Args[1:]
	cmd := "serve"
	if len(args) > 0 && !strings.HasPrefix(args[0], "-") {
		cmd, args = args[0], args[1:]
	}
	if clientCommands[cmd] {
		c := &cli{stdin: os.Stdin, stdout: os.Stdout, stderr: os.Stderr, getenv: os.Getenv}
		os.Exit(c.run(cmd, args))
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
	noTray := fs.Bool("no-tray", false, "Windows: no icon in the notification area; keep the console window")
	_ = fs.Parse(args)

	cfg, created, err := config.LoadOrCreate(*path)
	if err != nil {
		return err
	}
	var logOut io.Writer = os.Stderr
	logFile := ""
	if runLog, err := openRunLog(cfg.ResolvedLogDir()); err != nil {
		fmt.Fprintln(os.Stderr, "benchhub: no log file:", err)
	} else {
		defer runLog.Close()
		logOut = io.MultiWriter(bestEffort{os.Stderr}, runLog)
		if abs, err := filepath.Abs(runLog.Name()); err == nil {
			logFile = abs
		}
		// A crash prints its stack trace and closes a double-clicked
		// window at once; keep a copy in the log file.
		_ = debug.SetCrashOutput(runLog, debug.CrashOptions{})
	}
	logger := slog.New(slog.NewTextHandler(logOut, nil))
	logger.Info("benchhub starting", "version", version, "config", cfg.Path)

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	sigs := make(chan os.Signal, 1)
	signal.Notify(sigs, os.Interrupt, syscall.SIGTERM)
	defer signal.Stop(sigs)
	go func() {
		select {
		case s := <-sigs:
			logger.Info("stopping", "reason", stopReason(s))
			cancel()
		case <-ctx.Done():
		}
	}()

	a, err := app.New(cfg, version, logger)
	if err != nil {
		return err
	}
	defer a.Close()

	// -listen applies to this run only; it is not saved.
	if err := a.Listen(*listen); err != nil {
		logger.Error("benchhub stopped", "error", err)
		return err
	}
	a.Start(ctx)

	st := a.Settings()
	localURL := func() string { return fmt.Sprintf("http://localhost:%d/", a.Settings().Port) }
	local := localURL()
	fmt.Printf("benchhub %s\n", version)
	if created {
		fmt.Printf("  created %s\n", cfg.Path)
	} else {
		fmt.Printf("  config  %s\n", cfg.Path)
	}
	fmt.Printf("  open    %s   (this machine, no token needed)\n", local)
	for i, ad := range st.Addresses {
		if i == 3 {
			fmt.Printf("          and %d more addresses (see Connect AI & people in the web UI)\n", len(st.Addresses)-3)
			break
		}
		fmt.Printf("  LAN     %s/\n", ad.Base)
	}
	switch {
	case !st.SSH:
		fmt.Println("  ssh     off (turn it on in Settings, Network)")
	case st.SSHError != "":
		fmt.Printf("  ssh     not started: %s (choose another port in Settings, Network)\n", st.SSHError)
	default:
		fmt.Printf("  ssh     ssh -p %d <device>@<this machine>   (password: share-link token)\n", st.SSHPort)
	}
	fmt.Println("Press Ctrl+C to stop.")
	if !*noBrowser {
		// On the first start there is no page to wait for.
		wait := pageWait
		if created {
			wait = 0
		}
		go func() {
			if !openUnlessShown(ctx, a.PageSeen(), wait, func() { openBrowser(local) }) && ctx.Err() == nil {
				logger.Info("the web page is already open in a browser; not opening another")
			}
		}()
	}
	if !*noTray {
		stopTray := startTray(trayOptions{URL: localURL, LogFile: logFile, Quit: func() {
			logger.Info("stopping", "reason", "Quit in the tray menu")
			cancel()
		}})
		defer stopTray()
	}
	if err := a.Serve(ctx); err != nil {
		logger.Error("benchhub stopped", "error", err)
		return err
	}
	logger.Info("benchhub stopped")
	return nil
}
