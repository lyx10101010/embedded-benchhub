package app

import (
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"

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

// setupNeededIn says nobody can sign in to the page of c: the owner has
// no password.
func setupNeededIn(c *config.Config) bool {
	return !c.HasOwnerPassword()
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

// SetupNeeded says the owner has no password, so nobody can sign in to
// the page and the page offers setup.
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
		_, _ = fmt.Fprintf(a.announce, "Setup: open %s and enter the setup code %s to set the owner's password\n", url, a.setupCode)
	}
	a.logger.Info(fmt.Sprintf("Setup: open %s and enter the setup code from %s next to the configuration to set the owner's password", url, setupCodeFile))
}

// CompleteSetup sets the owner's first password with the setup code.
// Wrong codes count as failed logins of their address. Setups are done
// one at a time, so of two at once exactly one sets the password and the
// other finds setup done. The owner's token is replaced too: whoever had
// it knew no setup code, and must not gain the owner's page with it. Only
// the token of a converted administrator without a password stays
// (config.Owner.KeepTokenAtSetup): it was that person's.
func (a *App) CompleteSetup(from, code, password string) (string, auth.Principal, error) {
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
	hash, err := auth.HashPassword(password)
	if err != nil {
		return "", auth.Principal{}, errConfig{err}
	}
	_, err = a.changePeople(func(c *config.Config) error {
		if !setupNeededIn(c) {
			return api.ErrSetupDone
		}
		c.Owner.PasswordHash = hash
		if !c.Owner.KeepTokenAtSetup {
			c.Owner.Token = config.NewToken()
		}
		c.Owner.KeepTokenAtSetup = false
		return nil
	})
	if err != nil {
		return "", auth.Principal{}, err
	}
	a.logger.Info("the owner's password was set with the setup code", "from", from)
	return a.Auth.StartSession()
}
