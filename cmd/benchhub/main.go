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
	"time"

	"github.com/lyx10101010/embedded-benchhub/internal/app"
	"github.com/lyx10101010/embedded-benchhub/internal/client"
	"github.com/lyx10101010/embedded-benchhub/internal/config"
	"github.com/lyx10101010/embedded-benchhub/internal/drivers/serial"
	"github.com/lyx10101010/embedded-benchhub/internal/folder"
	"github.com/lyx10101010/embedded-benchhub/internal/update"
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
  benchhub password       set the password of this hub's owner (asked for).
                         Sets the first one on a machine without a
                         browser.
  benchhub token          give the owner a new token and print it
  benchhub agent add NAME
                         add an agent and print its token (shown once)
  benchhub agent list | token NAME | rename NAME NEW | rm NAME
                         list the agents, give one a new token, rename
                         one, remove one. These commands edit the file,
                         so stop benchhub first (list may run any time).
  benchhub mesh [name NAME]
                         print this hub's name and ID, which other hubs
                         link to, or name this hub in a mesh of hubs.
                         Printing may run any time; naming edits the
                         file, so stop benchhub first.
  benchhub link add HUB-ID [--address host:port]
                         link this hub to the hub with that ID, so its
                         boards can be used here as HUB/BOARD. That hub
                         then shows a request to add this one.
  benchhub link list | rm NAME|HUB-ID
                         list the links, or remove one. Like agent, these
                         edit the file: stop benchhub first (list may run
                         any time).
  benchhub version       print the version

Client commands talk to a running benchhub (-url, or $BENCHHUB_URL; default
http://localhost:7300). Sign in once with benchhub login; the sign-in is kept
per address in the benchhub folder of your user configuration directory
(credentials.json, readable by you only). A command uses, in this order:
-token, $BENCHHUB_TOKEN, the saved sign-in for the address.
  benchhub login [-url URL]          sign in with the owner's password
                                     (asked for; without echo at a
                                     terminal, otherwise one line from
                                     standard input). The password is not
                                     kept, only a session.
  benchhub logout [-url URL]         end the session and forget the sign-in
  benchhub list                      list the devices (-match TEXT, -hub NAME,
                                     -local, -connected)
  benchhub status DEVICE             a device's consoles and who holds control
  benchhub read DEVICE               print the newest console output
  benchhub exec DEVICE COMMAND...    run a command and print its output
  benchhub connect | disconnect DEVICE
                                     open or close the device's ports
  benchhub take | release DEVICE [CONSOLE...]
                                     take control of consoles (default: the whole board), or give it back
  benchhub put DEVICE FILE PATH      write a file at PATH on a Linux device,
                                     over its SSH console (-mode 755)
  benchhub get DEVICE PATH [FILE|-]  copy the file at PATH of a Linux device,
                                     over its SSH console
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
                                     advertise near the bench (-seconds N,
                                     -name TEXT, -service UUID)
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
		// Without a configuration directory there is nothing saved to use.
		c.credFile, _ = client.CredentialsPath()
		os.Exit(c.run(cmd, args))
	}
	var err error
	switch cmd {
	case "serve":
		err = runServe(args)
		var re *restartError
		if errors.As(err, &re) {
			// Everything is closed; run the new program.
			err = restart(re.exe, re.reconnect)
		}
	case "init":
		err = runInit(args)
	case "password":
		os.Exit(runPassword(args, os.Stdin, os.Stdout, os.Stderr))
	case "token":
		os.Exit(runToken(args, os.Stdin, os.Stdout, os.Stderr))
	case "agent":
		os.Exit(runAgent(args, os.Stdin, os.Stdout, os.Stderr))
	case "mesh":
		os.Exit(runMesh(args, os.Stdin, os.Stdout, os.Stderr))
	case "link":
		os.Exit(runLink(args, os.Stdin, os.Stdout, os.Stderr))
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
	if errors.As(err, new(*folder.Error)) {
		// Without a configuration there is no page to say this on.
		return fmt.Errorf("%w\nMove benchhub to a folder of your own, or allow your account to write to this one, then start it again", err)
	}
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
	for _, note := range cfg.Notes {
		logger.Warn(note)
	}
	restarted, reconnect := takeRestart()
	exe := selfPath()
	if exe != "" {
		// The program an update replaced is no longer running.
		update.RemoveOld(exe)
	}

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

	// -listen applies to this run only; it is not saved. After an update
	// the old benchhub has closed the port, but give the system a moment.
	err = a.Listen(*listen)
	for tries := 0; err != nil && restarted && tries < 30 && ctx.Err() == nil; tries++ {
		time.Sleep(500 * time.Millisecond)
		err = a.Listen(*listen)
	}
	if err != nil {
		logger.Error("benchhub stopped", "error", err)
		return err
	}
	a.Start(ctx)
	if restarted {
		// The devices that were connected before the update, whatever
		// their start-up setting.
		logger.Info("restarted after an update", "reconnect", reconnect)
		a.ConnectAgain(reconnect)
	} else {
		a.ConnectAtStart()
	}
	if api := os.Getenv("BENCHHUB_UPDATE_API"); api != "" {
		// For trying an update against a local copy of a release.
		logger.Info("looking for releases at another server", "api", api)
		a.SetUpdateAPI(api)
	}
	var again *restartError
	if exe != "" {
		a.EnableSelfUpdate(exe, func(reconnect []string) {
			logger.Info("stopping", "reason", "restarting after an update")
			again = &restartError{exe: exe, reconnect: reconnect}
			cancel()
		})
	}

	st := a.Settings()
	localURL := func() string { return fmt.Sprintf("http://localhost:%d/", a.Settings().Port) }
	local := localURL()
	fmt.Printf("benchhub %s\n", version)
	if created {
		fmt.Printf("  created %s\n", cfg.Path)
	} else {
		fmt.Printf("  config  %s\n", cfg.Path)
	}
	fmt.Printf("  open    %s   (this machine)\n", local)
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
		fmt.Printf("  ssh     ssh -p %d <device>@<this machine>   (the owner's password, or a token)\n", st.SSHPort)
	}
	// While the owner has no password, the setup code sets it: printed
	// here and logged, once.
	a.AnnounceSetup(os.Stdout)
	fmt.Println("Press Ctrl+C to stop.")
	if !*noBrowser && !restarted {
		// After an update the page that asked for it reloads by itself.
		// On the first start there is no page to wait for.
		wait := pageWait
		if created {
			wait = 0
		}
		go func() {
			if !openUnlessShown(ctx, a.PageSeen(), wait, func() { openBrowser(launchURL(local, a.SetupCode())) }) && ctx.Err() == nil {
				logger.Info("the web page is already open in a browser; not opening another")
			}
		}()
	}
	if !*noTray {
		setupPage := func() string {
			if code := a.SetupCode(); code != "" {
				return launchURL(localURL(), code)
			}
			return ""
		}
		stopTray := startTray(trayOptions{URL: localURL, SetupURL: setupPage, LogFile: logFile, Quit: func() {
			logger.Info("stopping", "reason", "Quit in the tray menu")
			cancel()
		}})
		defer stopTray()
	}
	err = a.Serve(ctx)
	if err != nil {
		logger.Error("benchhub stopped", "error", err)
	} else {
		logger.Info("benchhub stopped")
	}
	return afterServe(err, again)
}

// afterServe is what runServe returns once the server has stopped. An
// update's restart goes ahead even when stopping went wrong: the new
// program is in place, and nobody may be at the bench to start it.
func afterServe(err error, again *restartError) error {
	if again != nil {
		return again
	}
	return err
}
