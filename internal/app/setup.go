package app

import (
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"strings"

	"github.com/lyx10101010/embedded-benchhub/internal/api"
	"github.com/lyx10101010/embedded-benchhub/internal/auth"
	"github.com/lyx10101010/embedded-benchhub/internal/config"
)

// setupCodeFile is the file next to the configuration that holds the
// setup code while setup is needed, for whoever can read the bench
// machine's files but missed the code at start.
const setupCodeFile = "setup-code.txt"

// sessionsFile is the file next to the configuration that keeps browser
// and command-line sessions across restarts.
const sessionsFile = "sessions.json"

// setupNeededIn says no user of c can sign in to the page as an
// administrator: there is no person with the admin flag and a password.
func setupNeededIn(c *config.Config) bool {
	for _, u := range c.Users {
		if u.Admin && u.Kind == config.KindHuman && u.PasswordHash != "" {
			return false
		}
	}
	return true
}

// besideConfig is the path of name in the folder of the configuration
// file, or "" when the configuration has no file.
func (a *App) besideConfigLocked(name string) string {
	if a.cfg.Path == "" {
		return ""
	}
	return filepath.Join(filepath.Dir(a.cfg.Path), name)
}

// syncSetupLocked makes a setup code when setup is needed and there is
// none, and drops it, with its file, when setup is not needed. With
// announce, a new code is printed and logged at once; at start
// AnnounceSetup does that once the port is known. a.mu must be held.
func (a *App) syncSetupLocked(announce bool) {
	file := a.besideConfigLocked(setupCodeFile)
	if !setupNeededIn(a.cfg) {
		a.setupCode = ""
		if file != "" {
			if err := os.Remove(file); err != nil && !errors.Is(err, fs.ErrNotExist) {
				a.logger.Warn("cannot remove the setup code's file", "file", file, "error", err)
			}
		}
		return
	}
	if a.setupCode != "" {
		return
	}
	a.setupCode = auth.NewSetupCode()
	if file != "" {
		if err := writeSetupCode(file, a.setupCode); err != nil {
			a.logger.Warn("cannot write the setup code's file", "file", file, "error", err)
		}
	}
	if announce {
		a.announceSetupLocked()
	}
}

// writeSetupCode writes code to path, readable by its owner only. A file
// left from before is replaced, not reused, so its permissions are new.
func writeSetupCode(path, code string) error {
	if err := os.Remove(path); err != nil && !errors.Is(err, fs.ErrNotExist) {
		return err
	}
	f, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
	if err != nil {
		return err
	}
	if _, err := f.WriteString(code + "\n"); err != nil {
		_ = f.Close()
		return err
	}
	return f.Close()
}

// SetupCode is the setup code while setup is needed, else "". The
// launcher and the tray on the bench machine put it in the page's
// address after "#", which never reaches a server.
func (a *App) SetupCode() string {
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.setupCode
}

// SetupNeeded says no user can sign in to the page as an administrator,
// so the page offers setup.
func (a *App) SetupNeeded() bool {
	a.mu.Lock()
	defer a.mu.Unlock()
	return setupNeededIn(a.cfg)
}

// AnnounceSetup prints the setup line with the code to w while setup is
// needed, once benchhub listens. A code made later, when setup is needed
// again, is printed to w too. The run log gets the line without the code:
// the log file may be readable by other accounts, and the logger copies
// to the console, which shows the code once already. w, setup-code.txt,
// the launcher's address fragment and the tray are the only places the
// code appears.
func (a *App) AnnounceSetup(w io.Writer) {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.announce = w
	if a.setupCode != "" {
		a.announceSetupLocked()
	}
}

// announceSetupLocked prints the setup line and logs it without the
// code. a.mu must be held.
func (a *App) announceSetupLocked() {
	st := a.settingsLocked()
	url := fmt.Sprintf("http://localhost:%d/", st.Port)
	if len(st.Addresses) > 0 {
		url = st.Addresses[0].Base + "/"
	}
	if a.announce != nil {
		_, _ = fmt.Fprintf(a.announce, "Setup: open %s and enter the setup code %s to create the first administrator\n", url, a.setupCode)
	}
	a.logger.Info(fmt.Sprintf("Setup: open %s and enter the setup code from %s next to the configuration to create the first administrator", url, setupCodeFile))
}

// CompleteSetup creates the first administrator with the setup code.
// Wrong codes count as failed logins of their address. Setups are done
// one at a time, so of two at once exactly one creates an administrator
// and the other finds setup done.
func (a *App) CompleteSetup(from, code, name, password string) (string, auth.Principal, error) {
	if !a.SetupNeeded() {
		return "", auth.Principal{}, api.ErrSetupDone
	}
	attempt, err := a.Auth.BeginSetup(from)
	if err != nil {
		return "", auth.Principal{}, err
	}
	a.setupMu.Lock()
	defer a.setupMu.Unlock()
	a.mu.Lock()
	needed, want := setupNeededIn(a.cfg), a.setupCode
	a.mu.Unlock()
	if !needed {
		attempt.Cancel()
		return "", auth.Principal{}, api.ErrSetupDone
	}
	if !attempt.Check(want, code) {
		return "", auth.Principal{}, api.ErrBadSetupCode
	}
	name = strings.TrimSpace(name)
	if err := config.CheckUserName(name); err != nil {
		return "", auth.Principal{}, errConfig{err}
	}
	hash, err := auth.HashPassword(password)
	if err != nil {
		return "", auth.Principal{}, errConfig{err}
	}
	_, err = a.changeUsers(func(c *config.Config) error {
		if !setupNeededIn(c) {
			return api.ErrSetupDone
		}
		if u, ok := c.User(name); ok {
			// A person without a password could not sign in before:
			// make them the administrator. Anyone else's name is
			// theirs.
			if u.Kind != config.KindHuman || u.PasswordHash != "" {
				return errConfig{fmt.Errorf("the user name %q is taken; choose another", name)}
			}
			// Whoever holds the person's token knows no setup code; it
			// must not become an administrator's. An administrator's
			// token had those rights already.
			if !u.Admin {
				u.Token = config.NewToken()
			}
			u.PasswordHash, u.Admin = hash, true
			return nil
		}
		c.Users = append(c.Users, config.User{
			Name: name, Kind: config.KindHuman, Admin: true, PasswordHash: hash, Token: config.NewToken(),
		})
		return nil
	})
	if err != nil {
		return "", auth.Principal{}, err
	}
	a.logger.Info(fmt.Sprintf("first administrator %s created with the setup code", name), "user", name, "from", from)
	return a.Auth.StartSession(name)
}
