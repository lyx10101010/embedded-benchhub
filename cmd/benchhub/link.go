package main

import (
	"bufio"
	"errors"
	"flag"
	"fmt"
	"io"
	"slices"
	"strings"
	"text/tabwriter"

	"github.com/lyx10101010/embedded-benchhub/internal/config"
)

const meshUsage = `usage:
  benchhub mesh name NAME
Every command takes -config FILE.
`

const linkUsage = `usage:
  benchhub link add HUB [--address host:port] [--users a,b] [--secret-stdin]
  benchhub link list
  benchhub link rm HUB
  benchhub link secret HUB
Every command takes -config FILE.
`

// errNoName refuses a link on a hub that has no name in the mesh yet.
var errNoName = errors.New("set this hub's name first: benchhub mesh name <name>")

// runMesh is the "benchhub mesh" command: it sets this hub's name in the
// mesh in the configuration file. It returns the exit code.
func runMesh(args []string, stdin io.Reader, stdout, stderr io.Writer) int {
	c := &linkCmd{userCmd{stdin: stdin, stdout: stdout, stderr: stderr, running: runningMesh}, "mesh", meshUsage}
	if len(args) == 0 {
		fmt.Fprint(stderr, meshUsage)
		return exitUsage
	}
	switch sub := args[0]; sub {
	case "name":
		return c.name(args[1:])
	case "help", "-h", "--help":
		fmt.Fprint(stdout, meshUsage)
		return exitOK
	default:
		fmt.Fprintf(stderr, "unknown mesh command %q\n\n%s", sub, meshUsage)
		return exitUsage
	}
}

// runLink is the "benchhub link" command: it edits this hub's links to
// other hubs in the configuration file. It returns the exit code. A
// secret is printed only when add or secret generated it, never by list.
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
	case "secret":
		return c.secret(args[1:])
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
// name), before or after the flags; wantArg false takes none.
func (c *linkCmd) parse(fs *flag.FlagSet, args []string, wantArg bool) (arg string, code int, ok bool) {
	fs.SetOutput(c.stderr)
	if wantArg && len(args) > 0 && !strings.HasPrefix(args[0], "-") {
		arg, args = args[0], args[1:]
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
		fmt.Fprintf(c.stderr, "benchhub: %s %s takes %s\n\n%s", c.cmd, fs.Name(), map[bool]string{true: "one name", false: "no arguments"}[wantArg], c.usage)
		return "", exitUsage, false
	}
	return strings.TrimSpace(arg), exitOK, true
}

// saveMesh checks the mesh, gives this hub an ID if it has none, and
// writes the file. Its errors never show a secret.
func (c *linkCmd) saveMesh(cfg *config.Config) error {
	if err := cfg.CheckMesh(); err != nil {
		return err
	}
	if cfg.Mesh.ID == "" {
		cfg.Mesh.ID = config.NewHubID()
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

// existingLink finds the link a change is for.
func existingLink(cfg *config.Config, hub string) (*config.Link, error) {
	l, ok := cfg.Mesh.Link(hub)
	if !ok {
		return nil, fmt.Errorf("no link to hub %q", hub)
	}
	return l, nil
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
		fmt.Fprintln(c.stderr, "The other hubs know this one as "+from+": each must change its link to this hub's new name.")
	}
	return exitOK
}

func (c *linkCmd) add(args []string) int {
	fs := flag.NewFlagSet("add", flag.ContinueOnError)
	path := fs.String("config", defaultConfigPath(), "configuration file")
	address := fs.String("address", "", "the other hub's host:port; without it this hub only accepts the link")
	users := fs.String("users", "", "comma-separated users the other hub may speak for here (default: all)")
	fromStdin := fs.Bool("secret-stdin", false, "read the secret the other hub generated from standard input")
	hub, code, ok := c.parse(fs, args, true)
	if !ok {
		return code
	}
	cfg, err := c.named(*path)
	if err != nil {
		return c.fail(err)
	}
	if _, exists := cfg.Mesh.Link(hub); exists {
		return c.fail(fmt.Errorf("there is already a link to hub %q", hub))
	}
	l := config.Link{Hub: hub, Address: *address}
	for _, u := range strings.Split(*users, ",") {
		if u = strings.TrimSpace(u); u != "" && !slices.Contains(l.Users, u) {
			l.Users = append(l.Users, u)
		}
	}
	generated := !*fromStdin
	if generated {
		l.Secret = config.NewLinkSecret()
	} else if l.Secret, err = readSecret(c.stdin); err != nil {
		return c.fail(err)
	}
	cfg.Mesh.Links = append(cfg.Mesh.Links, l)
	if err := c.saveMesh(cfg); err != nil {
		return c.fail(err)
	}
	fmt.Fprintf(c.stdout, "link to %s added\n", hub)
	if generated {
		fmt.Fprintf(c.stdout, "secret (shown once; on %s, run: benchhub link add %s --secret-stdin):\n%s\n", hub, cfg.Mesh.Name, l.Secret)
	}
	return exitOK
}

// readSecret reads a pasted secret: the first line of r, trimmed.
func readSecret(r io.Reader) (string, error) {
	line, err := bufio.NewReader(r).ReadString('\n')
	if err != nil && !errors.Is(err, io.EOF) {
		return "", fmt.Errorf("reading the secret: %w", err)
	}
	s := strings.TrimSpace(line)
	if s == "" {
		return "", errors.New("no secret on standard input: paste the one the other hub printed")
	}
	return s, nil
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
	fmt.Fprintln(tw, "HUB\tADDRESS\tUSERS\tOFF")
	for _, l := range links {
		address, users := l.Address, strings.Join(l.Users, ",")
		if address == "" {
			address = "-"
		}
		if users == "" {
			users = "(all)"
		}
		fmt.Fprintf(tw, "%s\t%s\t%s\t%s\n", l.Hub, address, users, yesNo(l.Off))
	}
	if err := tw.Flush(); err != nil {
		return c.fail(err)
	}
	return exitOK
}

func (c *linkCmd) rm(args []string) int {
	fs := flag.NewFlagSet("rm", flag.ContinueOnError)
	path := fs.String("config", defaultConfigPath(), "configuration file")
	hub, code, ok := c.parse(fs, args, true)
	if !ok {
		return code
	}
	cfg, err := c.named(*path)
	if err != nil {
		return c.fail(err)
	}
	if _, err := existingLink(cfg, hub); err != nil {
		return c.fail(err)
	}
	cfg.Mesh.Links = slices.DeleteFunc(cfg.Mesh.Links, func(l config.Link) bool { return l.Hub == hub })
	if err := c.saveMesh(cfg); err != nil {
		return c.fail(err)
	}
	fmt.Fprintf(c.stdout, "link to %s removed\n", hub)
	return exitOK
}

func (c *linkCmd) secret(args []string) int {
	fs := flag.NewFlagSet("secret", flag.ContinueOnError)
	path := fs.String("config", defaultConfigPath(), "configuration file")
	hub, code, ok := c.parse(fs, args, true)
	if !ok {
		return code
	}
	cfg, err := c.named(*path)
	if err != nil {
		return c.fail(err)
	}
	l, err := existingLink(cfg, hub)
	if err != nil {
		return c.fail(err)
	}
	l.Secret = config.NewLinkSecret()
	if err := c.saveMesh(cfg); err != nil {
		return c.fail(err)
	}
	fmt.Fprintf(c.stdout, "new secret for %s (shown once; the link stays down until %s has it):\n%s\n", hub, hub, l.Secret)
	return exitOK
}
