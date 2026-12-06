package main

import (
	"bufio"
	"cmp"
	"errors"
	"flag"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"strconv"
	"strings"
	"text/tabwriter"
	"time"

	"golang.org/x/term"

	"github.com/lyx10101010/embedded-benchhub/internal/auth"
	"github.com/lyx10101010/embedded-benchhub/internal/config"
)

const passwordUsage = `usage:
  benchhub password [-config FILE]
Sets the password of this hub's owner, with which the owner signs in to
the page, the command line and SSH. It is read from the terminal, or one
line of standard input.
`

const tokenUsage = `usage:
  benchhub token [-config FILE]
Gives this hub's owner a new token, for scripts and the command line, and
prints it. The old token stops working.
`

const agentUsage = `usage:
  benchhub agent add NAME
  benchhub agent list
  benchhub agent token NAME|ID
  benchhub agent rename NAME|ID NEW-NAME
  benchhub agent rm NAME|ID
Every command takes -config FILE.
`

// runningPeople and runningMesh are what a command that would change the
// configuration says when benchhub is serving it: the running server
// would overwrite the change on its next save. Each names the part of
// Settings that makes the same change while it runs.
const (
	runningPeople = "benchhub is running with this configuration; stop it first (systemctl --user stop benchhub) or make the change in Settings"
	runningMesh   = "benchhub is running with this configuration; stop it first (systemctl --user stop benchhub) or change the mesh in Settings, Mesh"
)

// fileCmd is a command that edits the configuration file while benchhub
// is not running.
type fileCmd struct {
	stdin  io.Reader
	stdout io.Writer
	stderr io.Writer
	// running is the refusal while benchhub serves the file; empty is
	// runningPeople.
	running string
	// usage is the usage text shown with a wrong number of arguments.
	usage string
}

// fail prints an error and returns the exit code for it.
func (u *fileCmd) fail(err error) int {
	fmt.Fprintln(u.stderr, "benchhub:", err)
	return exitError
}

// parse reads the flags of one subcommand that takes want arguments.
// The arguments come first in the usage lines, but are accepted after
// the flags too. ok is false when the command is not to run, with code
// the exit code to return.
func (u *fileCmd) parse(fs *flag.FlagSet, args []string, want int) (names []string, code int, ok bool) {
	fs.SetOutput(u.stderr)
	for len(names) < want && len(args) > 0 && !strings.HasPrefix(args[0], "-") {
		names, args = append(names, args[0]), args[1:]
	}
	if err := fs.Parse(args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return nil, exitOK, false
		}
		return nil, exitUsage, false
	}
	rest := fs.Args()
	for len(names) < want && len(rest) > 0 {
		names, rest = append(names, rest[0]), rest[1:]
	}
	if len(rest) > 0 || len(names) < want {
		takes := [...]string{"no arguments", "one argument", "two arguments"}[want]
		fmt.Fprintf(u.stderr, "benchhub: %s takes %s\n\n%s", fs.Name(), takes, u.usage)
		return nil, exitUsage, false
	}
	return names, exitOK, true
}

// parseName is parse for a subcommand that takes one argument.
func (u *fileCmd) parseName(fs *flag.FlagSet, args []string) (name string, code int, ok bool) {
	names, code, ok := u.parse(fs, args, 1)
	if !ok {
		return "", code, false
	}
	return names[0], code, true
}

// open loads the configuration for a command that changes it, and refuses
// when benchhub is serving it. With create, a missing file is a new
// configuration, written only when the command has worked.
func (u *fileCmd) open(path string, create bool) (*config.Config, error) {
	var cfg *config.Config
	if _, err := os.Stat(path); create && errors.Is(err, os.ErrNotExist) {
		cfg = config.Default()
		cfg.Path = path
	} else {
		cfg, err = config.Load(path)
		if err != nil {
			return nil, err
		}
	}
	if serverRunning(cfg) {
		return nil, errors.New(cmp.Or(u.running, runningPeople))
	}
	return cfg, nil
}

// save checks the owner and the agents and writes the file.
func (u *fileCmd) save(cfg *config.Config) error {
	if err := cfg.CheckPeople(); err != nil {
		return err
	}
	u.printNotes(cfg)
	return cfg.Save()
}

// printNotes prints to stderr what loading cfg changed, such as the
// conversion of a file from before the owner and agents, before the
// change is saved: once saved, the server has nothing left to convert and
// would log nothing.
func (u *fileCmd) printNotes(cfg *config.Config) {
	if len(cfg.Notes) == 0 {
		return
	}
	fmt.Fprintf(u.stderr, "benchhub: %s is converted to the new form:\n", cfg.Path)
	for _, n := range cfg.Notes {
		fmt.Fprintf(u.stderr, "  - %s\n", n)
	}
	cfg.Notes = nil
}

// runPassword is the "benchhub password" command: it sets the owner's
// password in the configuration file, which is how the owner gets one on
// a machine without a browser. It returns the exit code. The password is
// never printed.
func runPassword(args []string, stdin io.Reader, stdout, stderr io.Writer) int {
	u := &fileCmd{stdin: stdin, stdout: stdout, stderr: stderr, usage: passwordUsage}
	fs := flag.NewFlagSet("password", flag.ContinueOnError)
	path := fs.String("config", defaultConfigPath(), "configuration file (created if missing)")
	if _, code, ok := u.parse(fs, args, 0); !ok {
		return code
	}
	cfg, err := u.open(*path, true)
	if err != nil {
		return u.fail(err)
	}
	hash, err := u.newPassword()
	if err != nil {
		return u.fail(err)
	}
	cfg.Owner.PasswordHash, cfg.Owner.KeepTokenAtSetup = hash, false
	if err := u.save(cfg); err != nil {
		return u.fail(err)
	}
	fmt.Fprintln(u.stdout, "the owner's password is set")
	return exitOK
}

// runToken is the "benchhub token" command: it gives the owner a new
// token and prints it.
func runToken(args []string, stdin io.Reader, stdout, stderr io.Writer) int {
	u := &fileCmd{stdin: stdin, stdout: stdout, stderr: stderr, usage: tokenUsage}
	fs := flag.NewFlagSet("token", flag.ContinueOnError)
	path := fs.String("config", defaultConfigPath(), "configuration file (created if missing)")
	if _, code, ok := u.parse(fs, args, 0); !ok {
		return code
	}
	cfg, err := u.open(*path, true)
	if err != nil {
		return u.fail(err)
	}
	cfg.Owner.Token = config.NewToken()
	if err := u.save(cfg); err != nil {
		return u.fail(err)
	}
	fmt.Fprintf(u.stdout, "token: %s\n", cfg.Owner.Token)
	return exitOK
}

// runAgent is the "benchhub agent" command: it edits the agents in the
// configuration file. It returns the exit code. Tokens are printed by add
// and token only.
func runAgent(args []string, stdin io.Reader, stdout, stderr io.Writer) int {
	if len(args) == 0 {
		fmt.Fprint(stderr, agentUsage)
		return exitUsage
	}
	u := &fileCmd{stdin: stdin, stdout: stdout, stderr: stderr, usage: agentUsage}
	switch sub := args[0]; sub {
	case "add":
		return u.agentAdd(args[1:])
	case "list":
		return u.agentList(args[1:])
	case "token":
		return u.agentToken(args[1:])
	case "rename":
		return u.agentRename(args[1:])
	case "rm":
		return u.agentRm(args[1:])
	case "help", "-h", "--help":
		fmt.Fprint(stdout, agentUsage)
		return exitOK
	default:
		fmt.Fprintf(stderr, "unknown agent command %q\n\n%s", sub, agentUsage)
		return exitUsage
	}
}

func (u *fileCmd) agentAdd(args []string) int {
	fs := flag.NewFlagSet("add", flag.ContinueOnError)
	path := fs.String("config", defaultConfigPath(), "configuration file (created if missing)")
	name, code, ok := u.parseName(fs, args)
	if !ok {
		return code
	}
	cfg, err := u.open(*path, true)
	if err != nil {
		return u.fail(err)
	}
	ag, err := cfg.AddAgent(strings.TrimSpace(name))
	if err != nil {
		return u.fail(err)
	}
	if err := u.save(cfg); err != nil {
		return u.fail(err)
	}
	fmt.Fprintf(u.stdout, "agent %s added (ID %s)\n", ag.Name, ag.ID)
	fmt.Fprintf(u.stdout, "token: %s\n", ag.Token)
	fmt.Fprintf(u.stderr, "The token is shown only now; \"benchhub agent token %s\" makes a new one.\n", ag.Name)
	return exitOK
}

func (u *fileCmd) agentList(args []string) int {
	fs := flag.NewFlagSet("list", flag.ContinueOnError)
	path := fs.String("config", defaultConfigPath(), "configuration file")
	if _, code, ok := u.parse(fs, args, 0); !ok {
		return code
	}
	// Listing changes nothing, so it works while benchhub runs.
	cfg, err := config.Load(*path)
	if err != nil {
		return u.fail(err)
	}
	if len(cfg.Notes) > 0 {
		// An agent of a file not converted yet has an ID only in memory,
		// a new one on every load. Convert the file, so the IDs listed
		// are the ones it keeps; benchhub converts it when it starts.
		if serverRunning(cfg) {
			fmt.Fprintf(u.stderr, "benchhub: %s is not converted yet; the agent IDs below change until benchhub converts it\n", cfg.Path)
		} else if err := u.save(cfg); err != nil {
			return u.fail(err)
		}
	}
	tw := tabwriter.NewWriter(u.stdout, 0, 4, 2, ' ', 0)
	fmt.Fprintln(tw, "NAME\tID")
	for _, ag := range cfg.Agents {
		fmt.Fprintf(tw, "%s\t%s\n", ag.Name, ag.ID)
	}
	if err := tw.Flush(); err != nil {
		return u.fail(err)
	}
	return exitOK
}

// agentNamed loads the configuration for a change of the agent named by
// its name or ID.
func (u *fileCmd) agentNamed(path, nameOrID string) (*config.Config, *config.Agent, error) {
	cfg, err := u.open(path, false)
	if err != nil {
		return nil, nil, err
	}
	ag, err := cfg.FindAgent(strings.TrimSpace(nameOrID))
	if err != nil {
		return nil, nil, err
	}
	return cfg, ag, nil
}

func (u *fileCmd) agentToken(args []string) int {
	fs := flag.NewFlagSet("token", flag.ContinueOnError)
	path := fs.String("config", defaultConfigPath(), "configuration file")
	name, code, ok := u.parseName(fs, args)
	if !ok {
		return code
	}
	cfg, ag, err := u.agentNamed(*path, name)
	if err != nil {
		return u.fail(err)
	}
	tok, err := cfg.NewAgentToken(ag.ID)
	if err != nil {
		return u.fail(err)
	}
	if err := u.save(cfg); err != nil {
		return u.fail(err)
	}
	fmt.Fprintf(u.stdout, "token: %s\n", tok)
	return exitOK
}

// agentRename renames an agent. Its ID and token stay.
func (u *fileCmd) agentRename(args []string) int {
	fs := flag.NewFlagSet("rename", flag.ContinueOnError)
	path := fs.String("config", defaultConfigPath(), "configuration file")
	names, code, ok := u.parse(fs, args, 2)
	if !ok {
		return code
	}
	cfg, ag, err := u.agentNamed(*path, names[0])
	if err != nil {
		return u.fail(err)
	}
	from, to := ag.Name, strings.TrimSpace(names[1])
	if err := cfg.RenameAgent(ag.ID, to); err != nil {
		return u.fail(err)
	}
	if err := u.save(cfg); err != nil {
		return u.fail(err)
	}
	fmt.Fprintf(u.stdout, "agent %s renamed to %s\n", from, to)
	return exitOK
}

func (u *fileCmd) agentRm(args []string) int {
	fs := flag.NewFlagSet("rm", flag.ContinueOnError)
	path := fs.String("config", defaultConfigPath(), "configuration file")
	name, code, ok := u.parseName(fs, args)
	if !ok {
		return code
	}
	cfg, ag, err := u.agentNamed(*path, name)
	if err != nil {
		return u.fail(err)
	}
	gone := ag.Name
	if err := cfg.RemoveAgent(ag.ID); err != nil {
		return u.fail(err)
	}
	if err := u.save(cfg); err != nil {
		return u.fail(err)
	}
	fmt.Fprintf(u.stdout, "agent %s removed\n", gone)
	return exitOK
}

// newPassword reads a new password and returns its hash. At a terminal it
// asks twice without echo; otherwise it reads one line, so a script can
// pipe it in.
func (u *fileCmd) newPassword() (string, error) {
	var pw string
	if f, ok := u.stdin.(*os.File); ok && term.IsTerminal(int(f.Fd())) {
		first, err := u.prompt(f, "Password: ")
		if err != nil {
			return "", err
		}
		second, err := u.prompt(f, "Password again: ")
		if err != nil {
			return "", err
		}
		if first != second {
			return "", errors.New("the two passwords do not match")
		}
		pw = first
	} else {
		line, err := bufio.NewReader(u.stdin).ReadString('\n')
		if err != nil && (!errors.Is(err, io.EOF) || line == "") {
			return "", errors.New("no password on standard input")
		}
		pw = strings.TrimRight(line, "\r\n")
	}
	return auth.HashPassword(pw)
}

// prompt asks for one line without echoing it.
func (u *fileCmd) prompt(f *os.File, text string) (string, error) {
	fmt.Fprint(u.stderr, text)
	b, err := term.ReadPassword(int(f.Fd()))
	fmt.Fprintln(u.stderr)
	if err != nil {
		return "", fmt.Errorf("reading the password: %w", err)
	}
	return string(b), nil
}

// serverRunning reports whether a benchhub answers on cfg's listen port.
// It asks loopback only, whatever address the configuration binds to
// (benchhub listens on loopback in every case), and sends nothing but a
// GET of /healthz, so no secret can leak to whatever is on that port.
func serverRunning(cfg *config.Config) bool {
	_, port, err := net.SplitHostPort(cfg.Listen)
	if err != nil {
		return false
	}
	if n, err := strconv.Atoi(port); err != nil || n <= 0 {
		return false
	}
	client := &http.Client{
		Timeout:       time.Second,
		Transport:     &http.Transport{Proxy: nil, DisableKeepAlives: true},
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
	}
	resp, err := client.Get("http://" + net.JoinHostPort("127.0.0.1", port) + "/healthz")
	if err != nil {
		return false
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return false
	}
	// benchhub answers "ok"; another service on the port does not.
	body, _ := io.ReadAll(io.LimitReader(resp.Body, 16))
	return strings.HasPrefix(string(body), "ok")
}
