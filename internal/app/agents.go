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

// ---- api.Manager: the owner and the agents --------------------------------

// Owner returns this hub's owner, with the owner's token.
func (a *App) Owner() api.OwnerInfo {
	a.mu.Lock()
	defer a.mu.Unlock()
	return ownerInfo(a.cfg)
}

// ownerInfo is c's owner as the owner sees it: without the password hash.
func ownerInfo(c *config.Config) api.OwnerInfo {
	keys := slices.Clone(c.Owner.SSHKeys)
	if keys == nil {
		keys = []string{}
	}
	return api.OwnerInfo{Name: c.OwnerName(), HasPassword: c.HasOwnerPassword(), Token: c.Owner.Token, SSHKeys: keys}
}

// UpdateOwner changes the owner's name, password or SSH keys. A new
// password ends every browser session, so whoever learned the old one is
// signed out; the caller gets a new session in the answer.
func (a *App) UpdateOwner(u api.OwnerUpdate) (api.OwnerInfo, error) {
	var hash string
	if u.Password != nil {
		if *u.Password == "" {
			return api.OwnerInfo{}, errConfig{errors.New("the owner's password cannot be removed: without it nobody can sign in to the page")}
		}
		h, err := auth.HashPassword(*u.Password)
		if err != nil {
			return api.OwnerInfo{}, errConfig{err}
		}
		hash = h
	}
	next, err := a.changePeople(func(c *config.Config) error {
		if u.Name != nil {
			name := strings.TrimSpace(*u.Name)
			if err := config.CheckOwnerName(name); err != nil {
				return errConfig{err}
			}
			c.Owner.Name = name
		}
		if hash != "" {
			c.Owner.PasswordHash = hash
		}
		if u.SSHKeys != nil {
			c.Owner.SSHKeys = slices.Clone(*u.SSHKeys)
		}
		return nil
	})
	if err != nil {
		return api.OwnerInfo{}, err
	}
	out := ownerInfo(next)
	if hash != "" {
		a.logger.Info("the owner's password was changed; every browser session ended")
		if out.Session, _, err = a.Auth.StartSession(); err != nil {
			return api.OwnerInfo{}, err
		}
	}
	return out, nil
}

// NewOwnerToken gives the owner a new token; connections that signed in
// with the old one end at once.
func (a *App) NewOwnerToken() (api.OwnerInfo, error) {
	next, err := a.changePeople(func(c *config.Config) error {
		c.Owner.Token = config.NewToken()
		return nil
	})
	if err != nil {
		return api.OwnerInfo{}, err
	}
	a.logger.Info("the owner's token was replaced")
	return ownerInfo(next), nil
}

// Agents lists the agents, without their tokens.
func (a *App) Agents() []api.AgentInfo {
	a.mu.Lock()
	defer a.mu.Unlock()
	out := make([]api.AgentInfo, 0, len(a.cfg.Agents))
	for _, ag := range a.cfg.Agents {
		out = append(out, api.AgentInfo{ID: ag.ID, Name: ag.Name})
	}
	return out
}

// noAgent is the error for an agent ID nobody has.
func noAgent(id string) error {
	return fmt.Errorf("%w: unknown agent %q", target.ErrUnknown, id)
}

// AddAgent creates an agent with a new ID and token, and returns it with
// the token.
func (a *App) AddAgent(name string) (api.AgentInfo, error) {
	var added config.Agent
	_, err := a.changePeople(func(c *config.Config) error {
		ag, err := c.AddAgent(strings.TrimSpace(name))
		if err != nil {
			return errConfig{err}
		}
		added = ag
		return nil
	})
	if err != nil {
		return api.AgentInfo{}, err
	}
	a.logger.Info("agent added", "agent", added.Name, "id", added.ID)
	return api.AgentInfo{ID: added.ID, Name: added.Name, Token: added.Token}, nil
}

// RenameAgent renames the agent id. Its ID and token stay, and so does
// the control it holds: holders are told apart by ID.
func (a *App) RenameAgent(id, name string) (api.AgentInfo, error) {
	name = strings.TrimSpace(name)
	var old string
	_, err := a.changePeople(func(c *config.Config) error {
		ag, ok := c.Agent(id)
		if !ok {
			return noAgent(id)
		}
		old = ag.Name
		if err := c.RenameAgent(id, name); err != nil {
			return errConfig{err}
		}
		return nil
	})
	if err != nil {
		return api.AgentInfo{}, err
	}
	if old != name {
		a.logger.Info("agent renamed", "id", id, "old", old, "new", name)
	}
	return api.AgentInfo{ID: id, Name: name}, nil
}

// NewAgentToken gives the agent id a new token and returns it with the
// token. Connections that signed in with the old one end at once, and so
// does what it holds or streams on other hubs' boards (mesh.AgentGone).
func (a *App) NewAgentToken(id string) (api.AgentInfo, error) {
	var out api.AgentInfo
	_, err := a.changePeople(func(c *config.Config) error {
		ag, ok := c.Agent(id)
		if !ok {
			return noAgent(id)
		}
		tok, err := c.NewAgentToken(id)
		if err != nil {
			return errConfig{err}
		}
		out = api.AgentInfo{ID: id, Name: ag.Name, Token: tok}
		return nil
	})
	if err != nil {
		return api.AgentInfo{}, err
	}
	a.logger.Info("agent token replaced", "agent", out.Name, "id", id)
	a.node.AgentGone(id)
	return out, nil
}

// RemoveAgent deletes the agent id. Its token stops working, its open
// streams and SSH sessions end, the control it holds on any board is
// released, also on other hubs' boards (mesh.AgentGone), and its
// Bluetooth connections are closed.
func (a *App) RemoveAgent(id string) error {
	var gone target.Actor
	_, err := a.changePeople(func(c *config.Config) error {
		ag, ok := c.Agent(id)
		if !ok {
			return noAgent(id)
		}
		gone = target.Actor{Kind: target.KindAgent, ID: ag.ID, Name: ag.Name}
		return c.RemoveAgent(id)
	})
	if err != nil {
		return err
	}
	if a.ble != nil {
		a.ble.CloseOwnedBy(gone, "the agent was removed")
	}
	a.logger.Info("agent removed", "agent", gone.Name, "id", id)
	a.node.AgentGone(id)
	return nil
}

// changePeople applies change to a copy of the configuration, checks the
// owner and the agents, saves, and puts the result to work: tokens,
// sessions, SSH keys and the holders of control. It returns the
// configuration now in use, which nobody changes any more.
func (a *App) changePeople(change func(*config.Config) error) (*config.Config, error) {
	a.mu.Lock()
	defer a.mu.Unlock()
	next := a.cfg.Clone()
	if err := change(next); err != nil {
		return nil, err
	}
	if err := next.CheckPeople(); err != nil {
		return nil, errConfig{err}
	}
	if err := a.saveLocked(next); err != nil {
		return nil, fmt.Errorf("saving configuration: %w", err)
	}
	a.cfg = next
	a.Auth.SetPeople(peopleOf(next))
	// The owner may have a password now, or none any more.
	a.syncSetupLocked(true)
	if err := a.setSSHKeys(next); err != nil {
		// CheckPeople parsed the keys already.
		a.logger.Warn("could not install the SSH keys", "error", err)
	}
	a.refreshHolders()
	return next, nil
}
