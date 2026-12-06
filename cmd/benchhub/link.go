package main

import (
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"slices"
	"strings"
	"text/tabwriter"

	"github.com/lyx10101010/embedded-benchhub/internal/config"
)

const meshUsage = `usage:
  benchhub mesh
  benchhub mesh name NAME
  benchhub mesh forget NAME|HUB-ID
mesh prints this hub's name and ID, which other hubs link to. forget
forgets a hub whose renames this hub follows, so that a hub set up again
under its name is followed instead. Every command takes -config FILE.
`

const linkUsage = `usage:
  benchhub link add HUB-ID [--address host:port] [--users a,b]
  benchhub link list
  benchhub link rm NAME|HUB-ID
Every command takes -config FILE.
`

// errNoName refuses a link on a hub that has no name in the mesh yet.
var errNoName = errors.New("set this hub's name first: benchhub mesh name <name>")

// runMesh is the "benchhub mesh" command: it prints this hub's name and
// ID, and sets its name in the mesh, in the configuration file. It
// returns the exit code.
func runMesh(args []string, stdin io.Reader, stdout, stderr io.Writer) int {
	c := &linkCmd{userCmd{stdin: stdin, stdout: stdout, stderr: stderr, running: runningMesh}, "mesh", meshUsage}
	if len(args) == 0 || strings.HasPrefix(args[0], "-") && args[0] != "-h" && args[0] != "--help" {
		return c.show(args)
	}
	switch sub := args[0]; sub {
	case "name":
		return c.name(args[1:])
	case "forget":
		return c.forget(args[1:])
	case "help", "-h", "--help":
		fmt.Fprint(stdout, meshUsage)
		return exitOK
	default:
		fmt.Fprintf(stderr, "unknown mesh command %q\n\n%s", sub, meshUsage)
		return exitUsage
	}
}

// runLink is the "benchhub link" command: it edits this hub's links to
// other hubs in the configuration file. It returns the exit code.
func runLink(args []string, stdin io.Reader, stdout, stderr io.Writer) int {
	c := &linkCmd{userCmd{stdin: stdin, stdout: stdout, stderr: stderr, running: runningMesh}, "link", linkUsage}
	if len(args) == 0 {
		fmt.Fprint(stderr, linkUsage)
		return exitUsage
	}
	switch sub := args[0]; sub {
	case "add":
		return c.add(args[1:])
	case "list":
		return c.list(args[1:])
	case "rm":
		return c.rm(args[1:])
	case "help", "-h", "--help":
		fmt.Fprint(stdout, linkUsage)
		return exitOK
	default:
		fmt.Fprintf(stderr, "unknown link command %q\n\n%s", sub, linkUsage)
		return exitUsage
	}
}

// linkCmd runs the mesh and link commands. Like the user commands, those
// that change the file refuse while benchhub is serving it.
type linkCmd struct {
	userCmd
	cmd   string // mesh or link
	usage string
}

// parse reads the flags of one subcommand, which takes one argument (a
// name or a hub ID), before or after the flags; wantArg false takes none.
func (c *linkCmd) parse(fs *flag.FlagSet, args []string, wantArg bool) (arg string, code int, ok bool) {
	fs.SetOutput(c.stderr)
	if wantArg {
		// A hub ID, name or a key pasted by mistake may start with "-"
		// (keys are base64url). Anything that is not one of this
		// command's flags is the argument, so flag never echoes it.
		var flags []string
		for i := 0; i < len(args); i++ {
			if arg == "" && !isFlagOf(fs, args[i]) {
				arg = args[i]
				continue
			}
			flags = append(flags, args[i])
			if takesValue(fs, args[i]) && i+1 < len(args) {
				i++
				flags = append(flags, args[i])
			}
		}
		args = flags
	}
	if err := fs.Parse(args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return "", exitOK, false
		}
		return "", exitUsage, false
	}
	rest := fs.Args()
	if wantArg && arg == "" && len(rest) > 0 {
		arg, rest = rest[0], rest[1:]
	}
	if len(rest) > 0 || (wantArg && arg == "") {
		fmt.Fprintf(c.stderr, "benchhub: %s %s takes %s\n\n%s", c.cmd, fs.Name(), map[bool]string{true: "one argument", false: "no arguments"}[wantArg], c.usage)
		return "", exitUsage, false
	}
	return strings.TrimSpace(arg), exitOK, true
}

// flagName returns the flag s names ("-x", "--x" or "-x=v"), or "" when
// s is not written as a flag.
func flagName(s string) string {
	if !strings.HasPrefix(s, "-") || s == "-" || s == "--" {
		return ""
	}
	name := strings.TrimPrefix(strings.TrimPrefix(s, "-"), "-")
	name, _, _ = strings.Cut(name, "=")
	return name
}

// isFlagOf reports whether s is one of fs's flags or a request for help.
func isFlagOf(fs *flag.FlagSet, s string) bool {
	name := flagName(s)
	if name == "h" || name == "help" {
		return true
	}
	return name != "" && fs.Lookup(name) != nil
}

// takesValue reports whether s is a flag of fs whose value is the next
// argument: not a boolean flag, and not written as -x=v.
func takesValue(fs *flag.FlagSet, s string) bool {
	name := flagName(s)
	f := fs.Lookup(name)
	if f == nil || strings.Contains(s, "=") {
		return false
	}
	b, ok := f.Value.(interface{ IsBoolFlag() bool })
	return !ok || !b.IsBoolFlag()
}

// saveMesh gives this hub a key if it has none, checks the mesh and that
// no grant names a user of a hub called as this one, and writes the
// file. Its errors never show the key.
func (c *linkCmd) saveMesh(cfg *config.Config) error {
	cfg.EnsureMeshIdentity()
	if err := cfg.CheckMesh(); err != nil {
		return err
	}
	// As when benchhub renames itself: a grant to name@<new name> was for
	// a user of another hub of that name, and the file would not load.
	if err := cfg.CheckOwnHubGrants(); err != nil {
		return err
	}
	return cfg.Save()
}

// named loads the configuration for a change of the links, and refuses
// when this hub has no name yet.
func (c *linkCmd) named(path string) (*config.Config, error) {
	cfg, err := c.open(path, false)
	if err != nil {
		return nil, err
	}
	if cfg.Mesh == nil || cfg.Mesh.Name == "" {
		return nil, errNoName
	}
	return cfg, nil
}

// show prints this hub's name and ID. A file that has no identity yet
// gets one first, so that the ID printed is the one the hub will use;
// that is an edit, which is refused while benchhub serves the file.
// Printing what is saved is always allowed.
func (c *linkCmd) show(args []string) int {
	fs := flag.NewFlagSet("mesh", flag.ContinueOnError)
	fs.SetOutput(c.stderr)
	path := fs.String("config", defaultConfigPath(), "configuration file (created if missing)")
	if err := fs.Parse(args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return exitOK
		}
		return exitUsage
	}
	if fs.NArg() > 0 {
		fmt.Fprintf(c.stderr, "benchhub: mesh takes no arguments\n\n%s", c.usage)
		return exitUsage
	}
	var cfg *config.Config
	var err error
	if _, statErr := os.Stat(*path); errors.Is(statErr, os.ErrNotExist) {
		cfg, err = c.open(*path, true)
	} else {
		cfg, err = config.Load(*path)
	}
	if err != nil {
		return c.fail(err)
	}
	if cfg.EnsureMeshIdentity() {
		if serverRunning(cfg) {
			return c.fail(errors.New(c.running))
		}
		if err := c.saveMesh(cfg); err != nil {
			return c.fail(err)
		}
	}
	_, id, err := cfg.Mesh.Identity()
	if err != nil {
		return c.fail(err)
	}
	fmt.Fprintf(c.stdout, "name: %s\nid: %s\n", cfg.Mesh.Name, config.FormatHubID(id))
	return exitOK
}

func (c *linkCmd) name(args []string) int {
	fs := flag.NewFlagSet("name", flag.ContinueOnError)
	path := fs.String("config", defaultConfigPath(), "configuration file (created if missing)")
	name, code, ok := c.parse(fs, args, true)
	if !ok {
		return code
	}
	cfg, err := c.open(*path, true)
	if err != nil {
		return c.fail(err)
	}
	if cfg.Mesh == nil {
		cfg.Mesh = &config.Mesh{}
	}
	from := cfg.Mesh.Name
	cfg.Mesh.Name = name
	if err := c.saveMesh(cfg); err != nil {
		return c.fail(err)
	}
	fmt.Fprintf(c.stdout, "this hub is now called %s\n", name)
	if from != "" && from != name && len(cfg.Mesh.Links) > 0 {
		fmt.Fprintln(c.stderr, "The other hubs knew this one as "+from+"; they learn the new name when its links come back.")
	}
	return exitOK
}

// forget forgets a known hub, named by its name or ID: grants to its
// users stay, and the next hub reached under its name is followed.
func (c *linkCmd) forget(args []string) int {
	fs := flag.NewFlagSet("forget", flag.ContinueOnError)
	path := fs.String("config", defaultConfigPath(), "configuration file")
	arg, code, ok := c.parse(fs, args, true)
	if !ok {
		return code
	}
	cfg, err := c.named(*path)
	if err != nil {
		return c.fail(err)
	}
	ids, err := cfg.ForgetHub(arg)
	if err != nil {
		return c.fail(err)
	}
	if err := c.saveMesh(cfg); err != nil {
		return c.fail(err)
	}
	for _, id := range ids {
		fmt.Fprintf(c.stdout, "hub %s forgotten\n", config.FormatHubID(id))
	}
	return exitOK
}

func (c *linkCmd) add(args []string) int {
	fs := flag.NewFlagSet("add", flag.ContinueOnError)
	path := fs.String("config", defaultConfigPath(), "configuration file")
	address := fs.String("address", "", "the other hub's host:port; without it this hub waits for the other to dial")
	users := fs.String("users", "", "comma-separated users the other hub may speak for here (default: all)")
	arg, code, ok := c.parse(fs, args, true)
	if !ok {
		return code
	}
	id, err := config.ParseHubID(arg)
	if err != nil {
		return c.fail(err)
	}
	cfg, err := c.named(*path)
	if err != nil {
		return c.fail(err)
	}
	if _, exists := cfg.Mesh.LinkByID(id); exists {
		return c.fail(fmt.Errorf("there is already a link to hub %s", config.FormatHubID(id)))
	}
	l := config.Link{ID: id, Address: *address}
	for _, u := range strings.Split(*users, ",") {
		if u = strings.TrimSpace(u); u != "" && !slices.Contains(l.Users, u) {
			l.Users = append(l.Users, u)
		}
	}
	cfg.Mesh.Links = append(cfg.Mesh.Links, l)
	// Adding a hub by hand lifts an earlier "ignore", as the page does.
	cfg.Mesh.Unignore(id)
	if err := c.saveMesh(cfg); err != nil {
		return c.fail(err)
	}
	fmt.Fprintf(c.stdout, "link to hub %s added\n", config.FormatHubID(id))
	return exitOK
}

func (c *linkCmd) list(args []string) int {
	fs := flag.NewFlagSet("list", flag.ContinueOnError)
	path := fs.String("config", defaultConfigPath(), "configuration file")
	if _, code, ok := c.parse(fs, args, false); !ok {
		return code
	}
	// Listing changes nothing, so it works while benchhub runs.
	cfg, err := config.Load(*path)
	if err != nil {
		return c.fail(err)
	}
	var links []config.Link
	if cfg.Mesh != nil {
		links = cfg.Mesh.Links
	}
	tw := tabwriter.NewWriter(c.stdout, 0, 4, 2, ' ', 0)
	fmt.Fprintln(tw, "ID\tNAME\tADDRESS\tUSERS\tOFF")
	for _, l := range links {
		name, address, users := l.Name, l.Address, strings.Join(l.Users, ",")
		if name == "" {
			name = "-"
		}
		if address == "" {
			address = "dynamic"
		}
		if users == "" {
			users = "everyone"
		}
		fmt.Fprintf(tw, "%s\t%s\t%s\t%s\t%s\n", config.FormatHubID(l.ID), name, address, users, yesNo(l.Off))
	}
	if err := tw.Flush(); err != nil {
		return c.fail(err)
	}
	return exitOK
}

func (c *linkCmd) rm(args []string) int {
	fs := flag.NewFlagSet("rm", flag.ContinueOnError)
	path := fs.String("config", defaultConfigPath(), "configuration file")
	arg, code, ok := c.parse(fs, args, true)
	if !ok {
		return code
	}
	cfg, err := c.named(*path)
	if err != nil {
		return c.fail(err)
	}
	l, err := cfg.Mesh.FindLink(arg)
	if err != nil {
		return c.fail(err)
	}
	id := l.ID
	cfg.Mesh.Links = slices.DeleteFunc(cfg.Mesh.Links, func(l config.Link) bool { return l.ID == id })
	if err := c.saveMesh(cfg); err != nil {
		return c.fail(err)
	}
	fmt.Fprintf(c.stdout, "link to hub %s removed\n", config.FormatHubID(id))
	return exitOK
}
