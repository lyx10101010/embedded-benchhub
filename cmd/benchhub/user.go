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

const userUsage = `usage:
  benchhub user add NAME [-kind human|agent] [-admin] [-ble] [-no-password]
  benchhub user list
  benchhub user passwd NAME
  benchhub user token NAME
  benchhub user rename NAME NEW-NAME
  benchhub user rm NAME
Every command takes -config FILE.
`

// runningUsers and runningMesh are what a command that would change the
// configuration says when benchhub is serving it: the running server
// would overwrite the change on its next save. Each names the part of
// Settings that makes the same change while it runs.
const (
	runningUsers = "benchhub is running with this configuration; stop it first (systemctl --user stop benchhub) or change users in Settings, Users"
	runningMesh  = "benchhub is running with this configuration; stop it first (systemctl --user stop benchhub) or change the mesh in Settings, Mesh"
)

// runUser is the "benchhub user" command: it edits the users in the
// configuration file, which is how the first administrator is made on a
// machine without a browser. It returns the exit code. Tokens are printed
// by add and token only; passwords are never printed.
func runUser(args []string, stdin io.Reader, stdout, stderr io.Writer) int {
	if len(args) == 0 {
		fmt.Fprint(stderr, userUsage)
		return exitUsage
	}
	u := &userCmd{stdin: stdin, stdout: stdout, stderr: stderr}
	switch sub := args[0]; sub {
	case "add":
		return u.add(args[1:])
	case "list":
		return u.list(args[1:])
	case "passwd":
		return u.passwd(args[1:])
	case "token":
		return u.token(args[1:])
	case "rename":
		return u.rename(args[1:])
	case "rm":
		return u.rm(args[1:])
	case "help", "-h", "--help":
		fmt.Fprint(stdout, userUsage)
		return exitOK
	default:
		fmt.Fprintf(stderr, "unknown user command %q\n\n%s", sub, userUsage)
		return exitUsage
	}
}

type userCmd struct {
	stdin  io.Reader
	stdout io.Writer
	stderr io.Writer
	// running is the refusal while benchhub serves the file; empty is
	// runningUsers.
	running string
}

// fail prints an error and returns the exit code for it.
func (u *userCmd) fail(err error) int {
	fmt.Fprintln(u.stderr, "benchhub:", err)
	return exitError
}

// parse reads the flags of one subcommand that takes want user names.
// The names come first in the usage lines, but are accepted after the
// flags too. ok is false when the command is not to run, with code the
// exit code to return.
func (u *userCmd) parse(fs *flag.FlagSet, args []string, want int) (names []string, code int, ok bool) {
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
		takes := [...]string{"no arguments", "one user name", "two user names"}[want]
		fmt.Fprintf(u.stderr, "benchhub: user %s takes %s\n\n%s", fs.Name(), takes, userUsage)
		return nil, exitUsage, false
	}
	return names, exitOK, true
}

// parseName is parse for a subcommand that takes one user name.
func (u *userCmd) parseName(fs *flag.FlagSet, args []string) (name string, code int, ok bool) {
	names, code, ok := u.parse(fs, args, 1)
	if !ok {
		return "", code, false
	}
	return names[0], code, true
}

// open loads the configuration for a command that changes it, and refuses
// when benchhub is serving it.
func (u *userCmd) open(path string, create bool) (*config.Config, error) {
	var cfg *config.Config
	if _, err := os.Stat(path); create && errors.Is(err, os.ErrNotExist) {
		// Nothing is written until the command has worked.
		cfg = config.Default()
		cfg.Path = path
	} else {
		cfg, err = config.Load(path)
		if err != nil {
			return nil, err
		}
	}
	if serverRunning(cfg) {
		return nil, errors.New(cmp.Or(u.running, runningUsers))
	}
	return cfg, nil
}

// save checks the users and writes the file.
func (u *userCmd) save(cfg *config.Config) error {
	if err := cfg.CheckUsers(); err != nil {
		return err
	}
	return cfg.Save()
}

func (u *userCmd) add(args []string) int {
	fs := flag.NewFlagSet("add", flag.ContinueOnError)
	path := fs.String("config", defaultConfigPath(), "configuration file (created if missing)")
	kind := fs.String("kind", config.KindHuman, "human or agent")
	admin := fs.Bool("admin", false, "may change devices, users and settings (people only)")
	ble := fs.Bool("ble", false, "may use the bench's Bluetooth adapter")
	noPassword := fs.Bool("no-password", false, "give a person no password: only the token signs in")
	name, code, ok := u.parseName(fs, args)
	if !ok {
		return code
	}
	cfg, err := u.open(*path, true)
	if err != nil {
		return u.fail(err)
	}
	name = strings.TrimSpace(name)
	if _, exists := cfg.User(name); exists {
		return u.fail(fmt.Errorf("user %q already exists", name))
	}
	nu := config.User{
		Name:  name,
		Kind:  strings.ToLower(strings.TrimSpace(*kind)),
		Admin: *admin,
		BLE:   *ble,
		Token: config.NewToken(),
	}
	cfg.Users = append(cfg.Users, nu)
	// Fail on a bad name, kind or flag combination before asking for a
	// password.
	if err := cfg.CheckUsers(); err != nil {
		return u.fail(err)
	}
	if nu.Kind == config.KindHuman && !*noPassword {
		hash, err := u.newPassword()
		if err != nil {
			return u.fail(err)
		}
		cfg.Users[len(cfg.Users)-1].PasswordHash = hash
	}
	if err := u.save(cfg); err != nil {
		return u.fail(err)
	}
	fmt.Fprintf(u.stdout, "user %s added (%s)\n", name, nu.Kind)
	fmt.Fprintf(u.stdout, "token: %s\n", nu.Token)
	fmt.Fprintf(u.stderr, "The token is shown only now; \"benchhub user token %s\" makes a new one.\n", name)
	return exitOK
}

func (u *userCmd) list(args []string) int {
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
	tw := tabwriter.NewWriter(u.stdout, 0, 4, 2, ' ', 0)
	fmt.Fprintln(tw, "NAME\tKIND\tADMIN\tBLE\tPASSWORD")
	for _, x := range cfg.Users {
		fmt.Fprintf(tw, "%s\t%s\t%s\t%s\t%s\n", x.Name, x.Kind, yesNo(x.Admin), yesNo(x.BLE), yesNo(x.PasswordHash != ""))
	}
	if err := tw.Flush(); err != nil {
		return u.fail(err)
	}
	return exitOK
}

// existing finds the user a change is for.
func existing(cfg *config.Config, name string) (*config.User, error) {
	usr, ok := cfg.User(strings.TrimSpace(name))
	if !ok {
		return nil, fmt.Errorf("unknown user %q", name)
	}
	return usr, nil
}

func (u *userCmd) passwd(args []string) int {
	fs := flag.NewFlagSet("passwd", flag.ContinueOnError)
	path := fs.String("config", defaultConfigPath(), "configuration file")
	name, code, ok := u.parseName(fs, args)
	if !ok {
		return code
	}
	cfg, err := u.open(*path, false)
	if err != nil {
		return u.fail(err)
	}
	usr, err := existing(cfg, name)
	if err != nil {
		return u.fail(err)
	}
	if usr.Kind == config.KindAgent {
		return u.fail(fmt.Errorf("user %q is an agent; an agent has no password, it uses its token", usr.Name))
	}
	hash, err := u.newPassword()
	if err != nil {
		return u.fail(err)
	}
	usr.PasswordHash = hash
	if err := u.save(cfg); err != nil {
		return u.fail(err)
	}
	fmt.Fprintf(u.stdout, "password of %s changed\n", usr.Name)
	return exitOK
}

func (u *userCmd) token(args []string) int {
	fs := flag.NewFlagSet("token", flag.ContinueOnError)
	path := fs.String("config", defaultConfigPath(), "configuration file")
	name, code, ok := u.parseName(fs, args)
	if !ok {
		return code
	}
	cfg, err := u.open(*path, false)
	if err != nil {
		return u.fail(err)
	}
	usr, err := existing(cfg, name)
	if err != nil {
		return u.fail(err)
	}
	usr.Token = config.NewToken()
	if err := u.save(cfg); err != nil {
		return u.fail(err)
	}
	fmt.Fprintf(u.stdout, "token: %s\n", usr.Token)
	return exitOK
}

func (u *userCmd) rm(args []string) int {
	fs := flag.NewFlagSet("rm", flag.ContinueOnError)
	path := fs.String("config", defaultConfigPath(), "configuration file")
	name, code, ok := u.parseName(fs, args)
	if !ok {
		return code
	}
	cfg, err := u.open(*path, false)
	if err != nil {
		return u.fail(err)
	}
	usr, err := existing(cfg, name)
	if err != nil {
		return u.fail(err)
	}
	if err := cfg.RemoveUser(usr.Name); err != nil {
		return u.fail(err)
	}
	if err := u.save(cfg); err != nil {
		return u.fail(err)
	}
	fmt.Fprintf(u.stdout, "user %s removed\n", name)
	return exitOK
}

// rename renames a user. The user's grants follow; token, password and
// SSH keys stay. Unlike a rename in Settings, the user's browser sessions
// end: benchhub is stopped, and at its next start drops the saved sessions
// of names that are no longer users.
func (u *userCmd) rename(args []string) int {
	fs := flag.NewFlagSet("rename", flag.ContinueOnError)
	path := fs.String("config", defaultConfigPath(), "configuration file")
	names, code, ok := u.parse(fs, args, 2)
	if !ok {
		return code
	}
	cfg, err := u.open(*path, false)
	if err != nil {
		return u.fail(err)
	}
	usr, err := existing(cfg, names[0])
	if err != nil {
		return u.fail(err)
	}
	from, to := usr.Name, strings.TrimSpace(names[1])
	if err := cfg.RenameUser(from, to); err != nil {
		return u.fail(err)
	}
	if err := u.save(cfg); err != nil {
		return u.fail(err)
	}
	fmt.Fprintf(u.stdout, "user %s renamed to %s\n", from, to)
	fmt.Fprintln(u.stderr, "Agents keep their token. Browser sessions under the old name end when benchhub next starts; the user then signs in with the new name. Other hubs whose links list this user by name must be updated there.")
	return exitOK
}

// newPassword reads a new password and returns its hash. At a terminal it
// asks twice without echo; otherwise it reads one line, so a script can
// pipe it in.
func (u *userCmd) newPassword() (string, error) {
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
func (u *userCmd) prompt(f *os.File, text string) (string, error) {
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
