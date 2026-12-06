package app

import (
	"errors"
	"fmt"
	"slices"
	"strings"

	"github.com/lyx10101010/embedded-benchhub/internal/api"
	"github.com/lyx10101010/embedded-benchhub/internal/auth"
	"github.com/lyx10101010/embedded-benchhub/internal/config"
	"github.com/lyx10101010/embedded-benchhub/internal/target"
)

// ---- api.Manager: users ---------------------------------------------------

// Users lists the users, with their tokens, for administrators.
func (a *App) Users() []api.UserInfo {
	a.mu.Lock()
	defer a.mu.Unlock()
	out := make([]api.UserInfo, 0, len(a.cfg.Users))
	for _, u := range a.cfg.Users {
		out = append(out, userInfo(u))
	}
	return out
}

// userInfo is u as administrators see it: without the password hash.
func userInfo(u config.User) api.UserInfo {
	keys := slices.Clone(u.SSHKeys)
	if keys == nil {
		keys = []string{}
	}
	return api.UserInfo{
		Name: u.Name, Kind: u.Kind, Admin: u.Admin, BLE: u.BLE,
		HasPassword: u.PasswordHash != "", Token: u.Token, SSHKeys: keys,
	}
}

// noUser is the error for a user name nobody has.
func noUser(name string) error {
	return fmt.Errorf("%w: unknown user %q", target.ErrUnknown, name)
}

// AddUser creates a user with a new token. A person may get a password
// at once; an agent uses its token.
func (a *App) AddUser(u api.UserUpdate) (api.UserInfo, error) {
	if u.Name == nil {
		return api.UserInfo{}, errConfig{errors.New("a new user needs a name")}
	}
	hash, err := passwordHash(u.Password)
	if err != nil {
		return api.UserInfo{}, err
	}
	nu := config.User{Name: *u.Name, Kind: config.KindHuman, Token: config.NewToken()}
	if u.Kind != nil {
		nu.Kind = *u.Kind
	}
	applyUserUpdate(&nu, u, hash)
	next, err := a.changeUsers(func(c *config.Config) error {
		c.Users = append(c.Users, nu)
		return nil
	})
	if err != nil {
		return api.UserInfo{}, err
	}
	// Checking the users trims the name, so take the saved one.
	saved := next.Users[len(next.Users)-1]
	a.logger.Info("user added", "user", saved.Name, "kind", saved.Kind, "admin", saved.Admin)
	return userInfo(saved), nil
}

// UpdateUser changes a user. Name and kind stay: the kind is part of who
// the user is in logs and grants, and the name changes only with
// RenameUser, which moves what refers to it. An administrator may not drop their own
// admin flag, so nobody locks the last administrator out by accident.
func (a *App) UpdateUser(by auth.Principal, name string, u api.UserUpdate) (api.UserInfo, error) {
	if isSelf(by, name) && u.Admin != nil && !*u.Admin {
		return api.UserInfo{}, fmt.Errorf("%w: you cannot take away your own administrator rights; another administrator can", target.ErrForbidden)
	}
	hash, err := passwordHash(u.Password)
	if err != nil {
		return api.UserInfo{}, err
	}
	next, err := a.changeUsers(func(c *config.Config) error {
		cu, ok := c.User(name)
		if !ok {
			return noUser(name)
		}
		applyUserUpdate(cu, u, hash)
		return nil
	})
	if err != nil {
		return api.UserInfo{}, err
	}
	saved, _ := next.User(name)
	a.logger.Info("user changed", "user", name, "by", by.Actor.String())
	return userInfo(*saved), nil
}

// RemoveUser deletes a user and the user's grants. The token, sessions
// and SSH keys stop working at once, control the user holds on any board
// is released, and the user's Bluetooth connections are closed. Administrators may delete their own account while
// another administrator can still sign in to the page (setupNeededIn):
// otherwise nobody would be left to manage the bench.
func (a *App) RemoveUser(by auth.Principal, name string) error {
	var gone target.Actor
	_, err := a.changeUsers(func(c *config.Config) error {
		u, ok := c.User(name)
		if !ok {
			return noUser(name)
		}
		gone = target.Actor{Kind: target.Kind(u.Kind), Name: u.Name}
		// Refused only when this removal is what would leave nobody to
		// sign in as an administrator; when setup is needed already, it
		// protects nothing.
		neededBefore := setupNeededIn(c)
		if err := c.RemoveUser(name); err != nil {
			return err
		}
		// changeUsers holds the lock: the check and the removal are one
		// step, so two administrators cannot both leave at once.
		if isSelf(by, name) && !neededBefore && setupNeededIn(c) {
			return errLastAdmin
		}
		return nil
	})
	if err != nil {
		return err
	}
	for _, t := range a.Registry.All() {
		t.Release(gone, nil)
	}
	if a.ble != nil {
		a.ble.CloseOwnedBy(gone, "the user was removed")
	}
	a.logger.Info("user removed", "user", name, "by", by.Actor.String())
	return nil
}

// RenameUser renames the user old to name. Grants and browser sessions
// follow the user to the new name; token, password and SSH keys stay.
// Control the user holds on any board is released, and the user's
// Bluetooth connections are closed, since they are held under the old
// name. Connections that authenticated under the old name, such
// as open console streams and SSH sessions, end and are opened again
// under the new one.
func (a *App) RenameUser(by auth.Principal, old, name string) (api.UserInfo, error) {
	name = strings.TrimSpace(name)
	var gone target.Actor
	next, err := a.changeUsersRenaming(old, name, func(c *config.Config) error {
		u, ok := c.User(old)
		if !ok {
			return noUser(old)
		}
		gone = target.Actor{Kind: target.Kind(u.Kind), Name: u.Name}
		if err := c.RenameUser(old, name); err != nil {
			return errConfig{err}
		}
		return nil
	})
	if err != nil {
		return api.UserInfo{}, err
	}
	saved, _ := next.User(name)
	if old != name {
		for _, t := range a.Registry.All() {
			t.Release(gone, nil)
		}
		if a.ble != nil {
			a.ble.CloseOwnedBy(gone, "the user was renamed to "+name)
		}
		a.logger.Info("user renamed", "old", old, "new", name, "by", by.Actor.String())
	}
	return userInfo(*saved), nil
}

// RotateUserToken gives a user a new token; the old one stops working at
// once.
func (a *App) RotateUserToken(name string) (api.UserInfo, error) {
	next, err := a.changeUsers(func(c *config.Config) error {
		u, ok := c.User(name)
		if !ok {
			return noUser(name)
		}
		u.Token = config.NewToken()
		return nil
	})
	if err != nil {
		return api.UserInfo{}, err
	}
	saved, _ := next.User(name)
	a.logger.Info("user token replaced", "user", name)
	return userInfo(*saved), nil
}

// UserGrants returns a user's grants on every board, with their revision.
// The user may be one of another bench, who has grants here but no
// account.
func (a *App) UserGrants(name string) (api.UserGrants, error) {
	if err := config.CheckUserName(name); err != nil {
		return api.UserGrants{}, errConfig{err}
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	return grantsOf(a.cfg, name), nil
}

// grantsOf is name's grants in c, with their revision.
func grantsOf(c *config.Config, name string) api.UserGrants {
	g := c.GrantsOf(name)
	return api.UserGrants{Grants: g, Revision: config.GrantsRevision(g)}
}

// SetUserGrants replaces a user's grants on every board. Nothing changes
// when one of them is invalid, or when the grants are no longer those of
// g.Revision: a device saved meanwhile may have changed them, and saving
// the old ones would undo that.
func (a *App) SetUserGrants(name string, g api.UserGrants) (api.UserGrants, error) {
	next, err := a.changeUsers(func(c *config.Config) error {
		if err := config.CheckUserName(name); err != nil {
			return errConfig{err}
		}
		// changeUsers holds the lock: the check and the save are one step.
		if grantsOf(c, name).Revision != g.Revision {
			return api.ErrGrantsChanged
		}
		if err := c.SetGrantsOf(name, g.Grants); err != nil {
			return errConfig{err}
		}
		return nil
	})
	if err != nil {
		return api.UserGrants{}, err
	}
	return grantsOf(next, name), nil
}

// errLastAdmin refuses the last administrator's removal of their own
// account. It is an access error, but about the bench, not a device, so
// it carries its own message.
var errLastAdmin error = lastAdmin{}

type lastAdmin struct{}

func (lastAdmin) Error() string {
	return "you are the last administrator who can sign in to the page; make another person an administrator, with a password, first"
}

func (lastAdmin) Unwrap() error { return target.ErrForbidden }

// isSelf says by is the user name.
func isSelf(by auth.Principal, name string) bool {
	return by.Name == name
}

// passwordHash hashes a new password; nil means no change and "" removes
// the password.
func passwordHash(pw *string) (*string, error) {
	if pw == nil || *pw == "" {
		return pw, nil
	}
	h, err := auth.HashPassword(*pw)
	if err != nil {
		return nil, errConfig{err}
	}
	return &h, nil
}

// applyUserUpdate copies the fields of up that may change into u. hash is
// the hashed up.Password.
func applyUserUpdate(u *config.User, up api.UserUpdate, hash *string) {
	if up.Admin != nil {
		u.Admin = *up.Admin
	}
	if up.BLE != nil {
		u.BLE = *up.BLE
	}
	if hash != nil {
		u.PasswordHash = *hash
	}
	if up.SSHKeys != nil {
		u.SSHKeys = slices.Clone(*up.SSHKeys)
	}
}

// changeUsers applies change to a copy of the configuration, checks the
// users and every board's grants against them, saves, and puts the result
// to work: tokens, sessions, SSH keys and access levels. It returns the
// configuration now in use, which nobody changes any more.
func (a *App) changeUsers(change func(*config.Config) error) (*config.Config, error) {
	return a.changeUsersRenaming("", "", change)
}

// changeUsersRenaming is changeUsers for a change that renames the user
// from to to: the user's sessions follow to the new name in the same step
// as the users change, so they do not end with the old name. Empty names
// rename nobody.
func (a *App) changeUsersRenaming(from, to string, change func(*config.Config) error) (*config.Config, error) {
	a.mu.Lock()
	defer a.mu.Unlock()
	next := a.cfg.Clone()
	if err := change(next); err != nil {
		return nil, err
	}
	if err := next.CheckUsers(); err != nil {
		return nil, errConfig{err}
	}
	// A new agent may already have a grant meant for a person of another
	// bench; the configuration would not load again.
	for i := range next.Targets {
		if err := next.CheckAccess(&next.Targets[i]); err != nil {
			return nil, errConfig{fmt.Errorf("device %q: %w", next.Targets[i].Name, err)}
		}
	}
	if err := next.Save(); err != nil {
		return nil, fmt.Errorf("saving configuration: %w", err)
	}
	a.cfg = next
	// The boards get their new access before the users change: open
	// browser streams and SSH sessions check what their user may still
	// watch as soon as the users change.
	a.applyAccessLocked()
	a.Auth.SetUsersRenaming(usersOf(next), from, to)
	// The last administrator who could sign in may be gone, or the first
	// one here.
	a.syncSetupLocked(true)
	if err := a.setSSHKeys(next); err != nil {
		// CheckUsers parsed the keys already.
		a.logger.Warn("could not install the SSH keys", "error", err)
	}
	a.refreshHolders()
	return next, nil
}
