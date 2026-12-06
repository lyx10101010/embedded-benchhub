package main

import (
	"bufio"
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"strings"
	"time"

	"golang.org/x/term"

	"github.com/lyx10101010/embedded-benchhub/internal/client"
)

// hubURL is the address a command talks to: -url, $BENCHHUB_URL, then the
// default, with http:// added when there is no scheme.
func hubURL(flagValue string) string {
	if flagValue == "" {
		flagValue = "http://localhost:7300"
	}
	if !strings.Contains(flagValue, "://") {
		flagValue = "http://" + flagValue
	}
	return flagValue
}

// savedSignIn returns the token benchhub login kept for hub, if any. A
// file that cannot be read is an error, so a person is not silently
// treated as signed out.
func (c *cli) savedSignIn(hub string) (token string, err error) {
	if c.credFile == "" {
		return "", nil
	}
	cred, ok, err := client.LoadCredential(c.credFile, hub)
	if err != nil || !ok {
		return "", err
	}
	return cred.Token, nil
}

// login signs in to a hub and remembers the session, never the password.
func (c *cli) login(args []string) int {
	fs := flag.NewFlagSet("login", flag.ContinueOnError)
	fs.SetOutput(c.stderr)
	rawURL := fs.String("url", c.getenv("BENCHHUB_URL"), "address of benchhub (default http://localhost:7300, or $BENCHHUB_URL)")
	name := fs.String("name", "", "your name (asked for when missing)")
	if err := fs.Parse(args); err != nil {
		return exitUsage
	}
	// Requests go to the address as given, which may have a path behind
	// a reverse proxy; the sign-in is kept under its normalized form.
	raw := hubURL(*rawURL)
	hub, err := client.NormalizeURL(raw)
	if err != nil {
		return c.fail(err)
	}
	if c.credFile == "" {
		return c.fail(errors.New("nowhere to keep the sign-in: no configuration directory for this user"))
	}
	in := bufio.NewReader(c.stdin)
	if *name == "" {
		fmt.Fprint(c.stderr, "Name: ")
		line, err := in.ReadString('\n')
		if err != nil && (!errors.Is(err, io.EOF) || line == "") {
			return c.fail(errors.New("no name given; use -name or type it"))
		}
		*name = strings.TrimSpace(line)
	}
	if *name == "" {
		return c.fail(errors.New("no name given"))
	}
	password, err := c.readPassword(in)
	if err != nil {
		return c.fail(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	token, err := (&client.Client{URL: raw}).Login(ctx, *name, password)
	if err != nil {
		return c.fail(err)
	}
	if err := client.SaveCredential(c.credFile, hub, client.Credential{Token: token, Name: *name}); err != nil {
		return c.fail(fmt.Errorf("signed in, but could not keep it: %w", err))
	}
	fmt.Fprintf(c.stdout, "signed in to %s as %s\n", hub, *name)
	return exitOK
}

// readPassword asks for the password without echo at a terminal, and
// otherwise reads one line, so a script can pipe it in.
func (c *cli) readPassword(in *bufio.Reader) (string, error) {
	if f, ok := c.stdin.(*os.File); ok && term.IsTerminal(int(f.Fd())) {
		fmt.Fprint(c.stderr, "Password: ")
		b, err := term.ReadPassword(int(f.Fd()))
		fmt.Fprintln(c.stderr)
		if err != nil {
			return "", fmt.Errorf("reading the password: %w", err)
		}
		return string(b), nil
	}
	line, err := in.ReadString('\n')
	if err != nil && (!errors.Is(err, io.EOF) || line == "") {
		return "", errors.New("no password on standard input")
	}
	return strings.TrimRight(line, "\r\n"), nil
}

// logout ends the saved session and forgets it. It forgets it even when
// the hub cannot be asked, so a person is never stuck with a sign-in
// they cannot remove.
func (c *cli) logout(args []string) int {
	fs := flag.NewFlagSet("logout", flag.ContinueOnError)
	fs.SetOutput(c.stderr)
	rawURL := fs.String("url", c.getenv("BENCHHUB_URL"), "address of benchhub (default http://localhost:7300, or $BENCHHUB_URL)")
	if err := fs.Parse(args); err != nil {
		return exitUsage
	}
	raw := hubURL(*rawURL)
	hub, err := client.NormalizeURL(raw)
	if err != nil {
		return c.fail(err)
	}
	if c.credFile != "" {
		token, err := c.savedSignIn(hub)
		if err != nil {
			return c.fail(err)
		}
		if token != "" {
			ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
			defer cancel()
			if err := (&client.Client{URL: raw, Token: token}).Logout(ctx); err != nil {
				fmt.Fprintf(c.stderr, "benchhub: could not end the session on the hub (it ends by itself after a week unused): %v\n", err)
			}
		}
		if err := client.ForgetCredential(c.credFile, hub); err != nil {
			return c.fail(err)
		}
	}
	fmt.Fprintf(c.stdout, "signed out of %s\n", hub)
	return exitOK
}
