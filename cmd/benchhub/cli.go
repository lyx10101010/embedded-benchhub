package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"path"
	"path/filepath"
	"strings"
	"text/tabwriter"
	"time"

	"golang.org/x/term"

	"github.com/lyx10101010/embedded-benchhub/internal/client"
)

// Exit codes of the client commands, so scripts can tell why one failed.
const (
	exitOK      = 0
	exitError   = 1
	exitUsage   = 2
	exitRefused = 3   // someone else holds control, a view-only user, a busy console
	exitTimeout = 124 // as timeout(1): the command did not return in time
)

// clientCommands are the subcommands that talk to a running benchhub.
var clientCommands = map[string]bool{
	"list": true, "status": true, "read": true, "exec": true, "take": true, "release": true, "attach": true,
	"connect": true, "disconnect": true, "power": true, "send": true, "flash": true, "ble": true,
	"put": true, "get": true,
	"login": true, "logout": true,
}

// escapeKey opens the attach menu: Ctrl+], as in telnet and benchhub's SSH
// server.
const escapeKey = 0x1d

// cli is one run of a client command.
type cli struct {
	stdin          io.Reader
	stdout, stderr io.Writer
	getenv         func(string) string
	// credFile is where benchhub login keeps its credentials. Empty means
	// there is none: nothing is read or written, which is what tests want.
	credFile string
	// savedFor is the address whose saved sign-in this run sends, so a
	// refusal can say that the sign-in is the problem. Empty when the
	// token was given with -token or $BENCHHUB_TOKEN.
	savedFor string
}

// run runs a client command and returns its exit code.
func (c *cli) run(cmd string, args []string) int {
	switch cmd {
	case "login":
		return c.login(args)
	case "logout":
		return c.logout(args)
	}
	fs := flag.NewFlagSet(cmd, flag.ContinueOnError)
	fs.SetOutput(c.stderr)
	url := fs.String("url", c.getenv("BENCHHUB_URL"), "address of benchhub (default http://localhost:7300, or $BENCHHUB_URL)")
	token := fs.String("token", "", "access token (better: $BENCHHUB_TOKEN, which other users of this machine cannot see)")
	asJSON := fs.Bool("json", false, "print the server's reply as JSON")
	console := fs.String("console", "", "console name (default: the device's first console)")
	var filter client.Filter
	var (
		timeout   = new(time.Duration)
		interrupt = new(bool) // also -take-over of connect
		prompt    = new(string)
		bytes     = new(int)
		wait      = new(time.Duration)
		command   = new(string)
	)
	switch cmd {
	case "exec":
		timeout = fs.Duration("timeout", 0, "how long to wait for the prompt (default: the server's)")
		interrupt = fs.Bool("interrupt", false, "send Ctrl-C first when the console is busy")
		prompt = fs.String("prompt", "", "prompt regexp (default: the console's configured one)")
	case "connect":
		interrupt = fs.Bool("take-over", false, "disconnect the device that uses the same port first")
	case "list":
		fs.StringVar(&filter.Match, "match", "", "only devices whose name or description contains this")
		fs.StringVar(&filter.Hub, "hub", "", "only the devices of this hub")
		fs.BoolVar(&filter.Local, "local", false, "only this hub's own devices")
		fs.BoolVar(&filter.Connected, "connected", false, "only devices whose ports are open")
	case "put":
		prompt = fs.String("mode", "", "octal mode of the file on the device, like 755 (default: that of the file it replaces)")
	case "send":
		prompt = fs.String("protocol", "kermit", "kermit (U-Boot loadb) or ymodem (U-Boot loady)")
		command = fs.String("command", "", "typed first to start the device's receiver, for example \"loadb\"")
	case "flash":
		interrupt = fs.Bool("erase-all", false, "erase the whole flash first; without files, only erase")
	case "ble":
		bytes = fs.Int("seconds", 0, "how long to listen (default 5, at most 30)")
		prompt = fs.String("name", "", "only devices whose name contains this")
		command = fs.String("service", "", "only devices that advertise this service UUID")
	case "power":
		timeout = fs.Duration("off", 0, "how long a cycle keeps the device off (default: the device's setting)")
	case "read":
		bytes = fs.Int("bytes", 0, "how much of the newest output to print (default: the server's)")
		wait = fs.Duration("wait", 0, "wait this long for new output when there is none")
	}
	if err := fs.Parse(args); err != nil {
		return exitUsage
	}
	*url = hubURL(*url)
	if *token == "" {
		*token = c.getenv("BENCHHUB_TOKEN")
	}
	if *token == "" {
		saved, err := c.savedSignIn(*url)
		if err != nil {
			return c.fail(err)
		}
		if saved != "" {
			*token, c.savedFor = saved, *url
		}
	}
	cl := &client.Client{URL: *url, Token: *token}
	ctx := context.Background()
	rest := fs.Args()
	need := func(n int, what string) bool {
		if len(rest) >= n {
			return true
		}
		fmt.Fprintf(c.stderr, "usage: benchhub %s [flags] %s\n", cmd, what)
		return false
	}
	printJSON := func(v any) int {
		b, _ := json.MarshalIndent(v, "", "  ")
		fmt.Fprintln(c.stdout, string(b))
		return exitOK
	}

	switch cmd {
	case "list":
		ts, err := cl.TargetsWhere(ctx, filter)
		if err != nil {
			return c.fail(err)
		}
		if *asJSON {
			return printJSON(ts)
		}
		c.listTable(ts)
		return exitOK

	case "status":
		if !need(1, "DEVICE") {
			return exitUsage
		}
		t, err := cl.Target(ctx, rest[0])
		if err != nil {
			return c.fail(err)
		}
		if *asJSON {
			return printJSON(t)
		}
		fmt.Fprintf(c.stdout, "%s: %s, control: %s\n", t.Name, map[bool]string{true: "connected", false: "disconnected"}[t.Connected], controlText(t.Control))
		for _, con := range t.Consoles {
			state := "closed"
			if con.Connected {
				state = "open"
			} else if con.LastError != "" {
				state = "closed: " + con.LastError
			}
			fmt.Fprintf(c.stdout, "  %s  %s  %s\n", con.Name, connectionText(con), state)
		}
		return exitOK

	case "connect", "disconnect":
		if !need(1, "DEVICE") {
			return exitUsage
		}
		var t client.Target
		var err error
		if cmd == "connect" {
			t, err = cl.Connect(ctx, rest[0], *interrupt)
		} else {
			t, err = cl.Disconnect(ctx, rest[0])
		}
		if err != nil {
			return c.fail(err)
		}
		if *asJSON {
			return printJSON(t)
		}
		fmt.Fprintf(c.stdout, "%s: %s\n", t.Name, map[bool]string{true: "connected", false: "disconnected"}[t.Connected])
		return exitOK

	case "send":
		if !need(2, "DEVICE FILE") {
			return exitUsage
		}
		return c.send(ctx, cl, rest[0], *console, rest[1], *prompt, *command, *asJSON)

	case "put":
		if !need(3, "DEVICE LOCAL-FILE REMOTE-PATH") {
			return exitUsage
		}
		return c.put(ctx, cl, rest[0], *console, rest[1], rest[2], *prompt, *asJSON)

	case "get":
		if !need(2, "DEVICE REMOTE-PATH [LOCAL-FILE | -]") {
			return exitUsage
		}
		local := ""
		if len(rest) > 2 {
			local = rest[2]
		}
		return c.get(ctx, cl, rest[0], *console, rest[1], local, *asJSON)

	case "flash":
		if !need(1, "DEVICE [ADDRESS FILE]...") || len(rest)%2 != 1 || (len(rest) == 1 && !*interrupt) {
			fmt.Fprintln(c.stderr, "give each file after its flash offset, for example: benchhub flash board 0x0 bootloader.bin 0x10000 app.bin")
			return exitUsage
		}
		return c.flash(ctx, cl, rest[0], *console, rest[1:], *interrupt, *asJSON)

	case "ble":
		if !need(1, "scan") || rest[0] != "scan" {
			if len(rest) > 0 {
				fmt.Fprintf(c.stderr, "benchhub: unknown Bluetooth command %q: use scan\n", rest[0])
			}
			return exitUsage
		}
		found, err := cl.BLEScan(ctx, *bytes, *prompt, *command)
		if err != nil {
			return c.fail(err)
		}
		if *asJSON {
			return printJSON(found)
		}
		if len(found) == 0 {
			fmt.Fprintln(c.stdout, "no Bluetooth LE device is advertising nearby")
			return exitOK
		}
		for _, adv := range found {
			line := fmt.Sprintf("%s  %4d dBm  %s", adv.Address, adv.RSSI, adv.Name)
			fmt.Fprintln(c.stdout, strings.TrimRight(line, " "))
		}
		return exitOK
	case "power":
		if !need(1, "DEVICE [on|off|cycle|status]") {
			return exitUsage
		}
		op := "status"
		if len(rest) > 1 {
			op = rest[1]
		}
		st, err := cl.Power(ctx, rest[0], op, *timeout)
		if err != nil {
			var e *client.Error
			if !errors.As(err, &e) {
				fmt.Fprintln(c.stderr, "benchhub:", err)
				return exitUsage
			}
			return c.fail(err)
		}
		if *asJSON {
			return printJSON(st)
		}
		fmt.Fprintf(c.stdout, "%s: power %s (%s)\n", rest[0], st.State, st.Where)
		return exitOK

	case "take", "release":
		if !need(1, "DEVICE") {
			return exitUsage
		}
		op := cl.Acquire
		if cmd == "release" {
			op = cl.Release
		}
		ctl, err := op(ctx, rest[0], rest[1:]...)
		if err != nil {
			return c.fail(err)
		}
		if *asJSON {
			return printJSON(ctl)
		}
		fmt.Fprintf(c.stdout, "%s: control: %s\n", rest[0], controlText(ctl))
		return exitOK

	case "read":
		if !need(1, "DEVICE") {
			return exitUsage
		}
		name, err := cl.Console(ctx, rest[0], *console)
		if err != nil {
			return c.fail(err)
		}
		res, err := cl.Read(ctx, rest[0], name, *bytes, *wait)
		if err != nil {
			return c.fail(err)
		}
		if *asJSON {
			return printJSON(res)
		}
		writeText(c.stdout, res.Data)
		return exitOK

	case "exec":
		if !need(2, "DEVICE COMMAND...") {
			return exitUsage
		}
		name, err := cl.Console(ctx, rest[0], *console)
		if err != nil {
			return c.fail(err)
		}
		res, err := cl.Exec(ctx, rest[0], name, strings.Join(rest[1:], " "), *prompt, *timeout, *interrupt)
		if err != nil {
			var e *client.Error
			if errors.As(err, &e) && e.Partial != "" && !*asJSON {
				writeText(c.stdout, e.Partial)
			}
			return c.fail(err)
		}
		if *asJSON {
			return printJSON(res)
		}
		writeText(c.stdout, res.Output)
		if res.Warning != "" {
			fmt.Fprintln(c.stderr, "benchhub: warning:", res.Warning)
		}
		return exitOK

	case "attach":
		if !need(1, "DEVICE") {
			return exitUsage
		}
		name, err := cl.Console(ctx, rest[0], *console)
		if err != nil {
			return c.fail(err)
		}
		return c.attach(ctx, cl, rest[0], name)
	}
	return exitUsage
}

// send uploads a file and sends it to the device over a console, showing
// the progress on standard error.
// flash programs a chip through its serial console: pairs holds flash
// offsets and files, alternating.
func (c *cli) flash(ctx context.Context, cl *client.Client, device, console string, pairs []string, eraseAll, asJSON bool) int {
	name, err := cl.Console(ctx, device, console)
	if err != nil {
		return c.fail(err)
	}
	var files []client.FlashFile
	for i := 0; i < len(pairs); i += 2 {
		f, err := os.Open(pairs[i+1])
		if err != nil {
			fmt.Fprintln(c.stderr, "benchhub:", err)
			return exitError
		}
		id, err := cl.Upload(ctx, device, filepath.Base(pairs[i+1]), f)
		f.Close()
		if err != nil {
			return c.fail(err)
		}
		files = append(files, client.FlashFile{FileID: id, Address: pairs[i]})
	}
	if !asJSON {
		fmt.Fprintln(c.stderr, "flashing; the console is closed meanwhile...")
	}
	res, err := cl.SerialFlash(ctx, device, name, files, eraseAll)
	if err != nil {
		var e *client.Error
		if errors.As(err, &e) && e.Partial != "" {
			fmt.Fprintln(c.stderr, e.Partial)
		}
		return c.fail(err)
	}
	if asJSON {
		b, _ := json.MarshalIndent(res, "", "  ")
		fmt.Fprintln(c.stdout, string(b))
		return exitOK
	}
	fmt.Fprintln(c.stdout, res.Log)
	if res.Reset {
		fmt.Fprintf(c.stdout, "%s: flashed and reset\n", device)
	} else {
		fmt.Fprintf(c.stdout, "%s: flashed, but not reset: %s\n", device, res.ResetNote)
	}
	return exitOK
}

func (c *cli) send(ctx context.Context, cl *client.Client, device, console, path, protocol, command string, asJSON bool) int {
	f, err := os.Open(path)
	if err != nil {
		fmt.Fprintln(c.stderr, "benchhub:", err)
		return exitError
	}
	defer f.Close()
	name, err := cl.Console(ctx, device, console)
	if err != nil {
		return c.fail(err)
	}
	id, err := cl.Upload(ctx, device, filepath.Base(path), f)
	if err != nil {
		return c.fail(err)
	}
	done := make(chan struct{})
	shown := make(chan struct{})
	go func() {
		defer close(shown)
		tick := time.NewTicker(time.Second)
		defer tick.Stop()
		for {
			select {
			case <-done:
				return
			case <-tick.C:
			}
			t, err := cl.Target(ctx, device)
			if err != nil || asJSON {
				continue
			}
			for _, con := range t.Consoles {
				if tr := con.Transfer; con.Name == name && tr != nil && tr.Total > 0 {
					fmt.Fprintf(c.stderr, "\r%3d%%  %d of %d bytes", tr.Sent*100/tr.Total, tr.Sent, tr.Total)
				}
			}
		}
	}()
	res, err := cl.SendFile(ctx, device, name, protocol, id, command)
	close(done)
	<-shown
	if !asJSON {
		fmt.Fprint(c.stderr, "\r\x1b[K")
	}
	if err != nil {
		return c.fail(err)
	}
	if asJSON {
		b, _ := json.MarshalIndent(res, "", "  ")
		fmt.Fprintln(c.stdout, string(b))
		return exitOK
	}
	fmt.Fprintf(c.stdout, "sent %s: %d bytes in %s (%.0f bytes/s)\n", filepath.Base(path), res.Bytes,
		time.Duration(res.Seconds*float64(time.Second)).Round(100*time.Millisecond), float64(res.Bytes)/max(res.Seconds, 0.001))
	return exitOK
}

// put writes a local file on the device over its SSH console.
func (c *cli) put(ctx context.Context, cl *client.Client, device, console, local, remote, mode string, asJSON bool) int {
	f, err := os.Open(local)
	if err != nil {
		fmt.Fprintln(c.stderr, "benchhub:", err)
		return exitError
	}
	defer f.Close()
	name, err := cl.SSHConsole(ctx, device, console)
	if err != nil {
		return c.fail(err)
	}
	id, err := cl.Upload(ctx, device, filepath.Base(local), f)
	if err != nil {
		return c.fail(err)
	}
	res, err := cl.PutFile(ctx, device, name, id, remote, mode)
	if err != nil {
		return c.fail(err)
	}
	if asJSON {
		b, _ := json.MarshalIndent(res, "", "  ")
		fmt.Fprintln(c.stdout, string(b))
		return exitOK
	}
	checked := "same md5 on the device"
	if res.Checked != "md5" {
		checked = "size checked; the device has no md5sum"
	}
	fmt.Fprintf(c.stdout, "%s: %d bytes, md5 %s (%s)\n", res.Path, res.Bytes, res.MD5, checked)
	return exitOK
}

// get copies a file of the device to local: a file named like the remote
// one when local is empty, standard output when it is "-".
func (c *cli) get(ctx context.Context, cl *client.Client, device, console, remote, local string, asJSON bool) int {
	name, err := cl.SSHConsole(ctx, device, console)
	if err != nil {
		return c.fail(err)
	}
	if local == "" {
		local = path.Base(remote)
	}
	var w io.Writer = c.stdout
	tmp := ""
	if local != "-" {
		// Write next to the file, so a failed copy leaves no half file.
		f, err := os.CreateTemp(filepath.Dir(local), "."+filepath.Base(local)+".*")
		if err != nil {
			fmt.Fprintln(c.stderr, "benchhub:", err)
			return exitError
		}
		tmp = f.Name()
		defer os.Remove(tmp)
		defer f.Close()
		w = f
	}
	res, err := cl.GetFile(ctx, device, name, remote, w)
	if err != nil {
		return c.fail(err)
	}
	if tmp != "" {
		if err := w.(*os.File).Close(); err != nil {
			fmt.Fprintln(c.stderr, "benchhub:", err)
			return exitError
		}
		if err := os.Rename(tmp, local); err != nil {
			fmt.Fprintln(c.stderr, "benchhub:", err)
			return exitError
		}
	}
	switch {
	case asJSON && local != "-":
		b, _ := json.MarshalIndent(res, "", "  ")
		fmt.Fprintln(c.stdout, string(b))
	case local != "-":
		fmt.Fprintf(c.stdout, "%s: %d bytes, md5 %s\n", local, res.Bytes, res.MD5)
	}
	return exitOK
}

// fail prints an error and picks the exit code for it.
func (c *cli) fail(err error) int {
	fmt.Fprintln(c.stderr, "benchhub:", err)
	var e *client.Error
	if !errors.As(err, &e) {
		return exitError
	}
	switch e.Code {
	case "timeout":
		return exitTimeout
	case "held", "not_holder", "revoked", "forbidden", "console_busy", "continuation_prompt", "in_use", "transfer_running", "tool_off":
		return exitRefused
	case "unauthorized":
		if c.savedFor != "" {
			fmt.Fprintf(c.stderr, "benchhub: the saved sign-in for %s is no longer valid; run benchhub login\n", c.savedFor)
		} else {
			fmt.Fprintln(c.stderr, "benchhub: run benchhub login (or set BENCHHUB_TOKEN)")
		}
	}
	return exitError
}

// attach joins a console like a terminal program: output is printed as it
// arrives and keys go to the device. Ctrl+] opens a one-key menu.
func (c *cli) attach(ctx context.Context, cl *client.Client, device, console string) int {
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	s, err := cl.Attach(ctx, device, console)
	if err != nil {
		return c.fail(err)
	}
	defer s.Close()

	// In raw mode the terminal does not turn "\n" into a new line itself.
	nl := "\n"
	if f, ok := c.stdin.(*os.File); ok && term.IsTerminal(int(f.Fd())) {
		if old, err := term.MakeRaw(int(f.Fd())); err == nil {
			defer func() { _ = term.Restore(int(f.Fd()), old) }()
			nl = "\r\n"
		}
		enableVT()
	}
	notice := func(format string, args ...any) {
		fmt.Fprintf(c.stderr, nl+"[benchhub] "+format+nl, args...)
	}
	notice("%s/%s: Ctrl+] then q quits, t takes this console, w the whole board, r releases, b sends a break", device, console)

	go c.sendSize(ctx, s)
	keys := make(chan error, 1)
	go func() { keys <- c.sendKeys(ctx, s) }()
	out := make(chan error, 1)
	go func() {
		holder := ""
		for {
			data, m, err := s.Next(ctx)
			if err != nil {
				out <- err
				return
			}
			switch {
			case data != nil:
				_, _ = c.stdout.Write(data)
			case m.Type == "error":
				notice("%s", m.Error)
			case m.Type == "lost":
				notice("%d bytes of output were lost", m.Lost)
			case m.Control != nil:
				// Sent with every control event, also the old ones replayed
				// at the start: say it only when it changes.
				if now := controlText(*m.Control); now != holder {
					holder = now
					notice("control: %s", now)
				}
			}
		}
	}()
	select {
	case err = <-keys:
	case err = <-out:
	}
	cancel()
	if err != nil && !client.IsClosed(err) {
		notice("connection lost: %v", err)
		return exitError
	}
	notice("detached")
	return exitOK
}

// sendSize keeps the console as large as the terminal it is shown in. It
// looks now and then, because Windows has no signal for a changed size.
func (c *cli) sendSize(ctx context.Context, s *client.Session) {
	f, ok := c.stdout.(*os.File)
	if !ok {
		return
	}
	check := time.NewTicker(500 * time.Millisecond)
	defer check.Stop()
	var cols, rows int
	for {
		if w, h, err := term.GetSize(int(f.Fd())); err == nil && (w != cols || h != rows) {
			cols, rows = w, h
			if s.Size(ctx, w, h) != nil {
				return
			}
		}
		select {
		case <-ctx.Done():
			return
		case <-check.C:
		}
	}
}

// sendKeys forwards the keyboard until the user quits or stdin ends.
func (c *cli) sendKeys(ctx context.Context, s *client.Session) error {
	buf := make([]byte, 1024)
	menu := false
	for {
		n, err := c.stdin.Read(buf)
		var pending []byte
		flush := func() error {
			if len(pending) == 0 {
				return nil
			}
			err := s.Input(ctx, pending)
			pending = nil
			return err
		}
		for _, b := range buf[:n] {
			var opErr error
			switch {
			case menu:
				menu = false
				switch b {
				case 'q', 'Q':
					return flush()
				case 't', 'T':
					opErr = s.Take(ctx, false)
				case 'w', 'W':
					opErr = s.Take(ctx, true)
				case 'r', 'R':
					opErr = s.Release(ctx, true)
				case 'b', 'B':
					opErr = s.Break(ctx)
				case escapeKey:
					pending = append(pending, b)
				}
			case b == escapeKey:
				opErr = flush()
				menu = true
			default:
				pending = append(pending, b)
			}
			if opErr != nil {
				return opErr
			}
		}
		if ferr := flush(); ferr != nil {
			return ferr
		}
		if err != nil {
			if errors.Is(err, io.EOF) {
				// Piped input: leave time for the output of what was sent.
				select {
				case <-ctx.Done():
				case <-time.After(time.Second):
				}
				return nil
			}
			return err
		}
	}
}

// listTable prints the devices as one table. The devices of another hub
// follow under a line "<hub> (<n> hops)", in the server's order; the
// columns line up across hubs.
func (c *cli) listTable(ts []client.Target) {
	var table bytes.Buffer
	tw := tabwriter.NewWriter(&table, 0, 4, 2, ' ', 0)
	fmt.Fprintln(tw, "DEVICE\tCONNECTED\tCONTROL\tCONSOLES")
	for _, t := range ts {
		fmt.Fprintf(tw, "%s\t%s\t%s\t%s\n", t.Name, yesNo(t.Connected), controlText(t.Control), consolesText(t.Consoles))
	}
	_ = tw.Flush()
	rows := strings.SplitAfter(table.String(), "\n")
	_, _ = io.WriteString(c.stdout, rows[0])
	hub := ""
	for i, t := range ts {
		if t.Hub != "" && t.Hub != hub {
			hops := "hops"
			if len(t.Path) == 1 {
				hops = "hop"
			}
			fmt.Fprintf(c.stdout, "%s (%d %s)\n", t.Hub, len(t.Path), hops)
		}
		hub = t.Hub
		_, _ = io.WriteString(c.stdout, rows[i+1])
	}
}

func yesNo(b bool) string {
	if b {
		return "yes"
	}
	return "no"
}

// controlText says who controls a board: "free", the holder of the whole
// board as "<kind> <name>", or else each held console as
// "console=<kind> <name>" in board order. A holder the server hides shows
// as "console=<kind>".
func controlText(c client.Control) string {
	if c.Holder != nil {
		return c.Holder.Kind + " " + c.Holder.Name
	}
	var held []string
	for _, cc := range c.Consoles {
		switch {
		case cc.Holder != nil:
			held = append(held, cc.Name+"="+cc.Holder.Kind+" "+cc.Holder.Name)
		case cc.State != "" && cc.State != "free":
			held = append(held, cc.Name+"="+cc.State)
		}
	}
	switch {
	case len(held) > 0:
		return strings.Join(held, ", ")
	case c.State == "" || c.State == "free":
		return "free"
	}
	return c.State
}

func connectionText(c client.Console) string {
	if c.Baud > 0 {
		return fmt.Sprintf("%s %d", c.Port, c.Baud)
	}
	return c.Port
}

func consolesText(cs []client.Console) string {
	parts := make([]string, 0, len(cs))
	for _, c := range cs {
		parts = append(parts, c.Name+" ("+connectionText(c)+")")
	}
	return strings.Join(parts, ", ")
}

// writeText prints console text and ends it with a newline.
func writeText(w io.Writer, s string) {
	if s == "" {
		return
	}
	if !strings.HasSuffix(s, "\n") {
		s += "\n"
	}
	_, _ = io.WriteString(w, s)
}
