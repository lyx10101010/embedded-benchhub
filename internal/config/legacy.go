package config

import (
	"fmt"
	"strings"
)

// The sections of a file from before benchhub had one owner and named
// agents. They are read only to convert the file once (convertLegacy)
// and are never written.

// legacyUser is a user of a file from before the owner: a person or an
// agent, of whom one or more people were administrators.
type legacyUser struct {
	Name         string   `yaml:"name"`
	Kind         string   `yaml:"kind"`
	Admin        bool     `yaml:"admin,omitempty"`
	PasswordHash string   `yaml:"password_hash,omitempty"`
	Token        string   `yaml:"token"`
	SSHKeys      []string `yaml:"ssh_keys,omitempty"`
	BLE          bool     `yaml:"ble,omitempty"`
}

// legacyAccess is a board's access of a file from before the owner: what
// this hub's users, users of other hubs and each granted user could do.
type legacyAccess struct {
	Default string `yaml:"default,omitempty"`
	Mesh    string `yaml:"mesh,omitempty"`
	Grants  []any  `yaml:"grants,omitempty"`
}

// convertLegacy turns a file from before the owner into the owner and
// agents of today, and says what it did in c.Notes, one line each:
//   - the first administrator who is a person becomes the owner, with
//     that person's password, token and SSH keys;
//   - every agent becomes an agent with a new ID, keeping its token;
//   - other people are dropped, and so are all grants;
//   - a board's level for users of other hubs becomes its level for
//     other hubs (share.others);
//   - what links and the mesh kept to follow renames of users and hubs
//     is dropped.
//
// It reports whether anything changed, so that the file is saved.
func (c *Config) convertLegacy() bool {
	changed := false
	if c.OldUsers != nil {
		changed = true
		owner := -1
		for i, u := range c.OldUsers {
			if u.Admin && strings.EqualFold(strings.TrimSpace(u.Kind), KindHuman) {
				owner = i
				break
			}
		}
		if c.Owner.PasswordHash != "" || c.Owner.Token != "" {
			// The file has an owner already.
			owner = -1
		}
		if owner >= 0 {
			u := c.OldUsers[owner]
			c.Owner = Owner{Name: strings.TrimSpace(u.Name), PasswordHash: u.PasswordHash, Token: u.Token, SSHKeys: u.SSHKeys}
			if CheckOwnerName(c.Owner.Name) != nil {
				c.Owner.Name = ""
			}
			c.Notes = append(c.Notes, fmt.Sprintf("users: administrator %q is now this hub's owner, with the same password, token and SSH keys", u.Name))
		}
		for i, u := range c.OldUsers {
			name := strings.TrimSpace(u.Name)
			switch {
			case i == owner:
			case strings.EqualFold(strings.TrimSpace(u.Kind), KindAgent):
				if _, taken := c.AgentNamed(name); taken {
					c.Notes = append(c.Notes, fmt.Sprintf("users: agent %q was dropped: an agent of that name exists", name))
					continue
				}
				c.Agents = append(c.Agents, Agent{ID: NewAgentID(), Name: name, Token: u.Token})
				c.Notes = append(c.Notes, fmt.Sprintf("users: agent %q is now an agent of this hub, with the same token", name))
			default:
				c.Notes = append(c.Notes, fmt.Sprintf("users: person %q was dropped: a hub has one owner now", name))
			}
		}
		c.OldUsers = nil
	}
	if c.OldGrantsByHub != nil {
		c.OldGrantsByHub = nil
		changed = true
	}
	for i := range c.Targets {
		t := &c.Targets[i]
		a := t.OldAccess
		if a == nil {
			continue
		}
		changed = true
		t.OldAccess = nil
		if len(a.Grants) > 0 {
			c.Notes = append(c.Notes, fmt.Sprintf("device %q: its %d grants were dropped: share the board with other hubs again (Share tab)", t.Name, len(a.Grants)))
		}
		if m := strings.ToLower(strings.TrimSpace(a.Mesh)); m != "" && m != "none" && t.Share == nil {
			t.Share = &Share{Others: m}
			c.Notes = append(c.Notes, fmt.Sprintf("device %q: other hubs may %s it, as users of other hubs could before", t.Name, m))
		}
	}
	if m := c.Mesh; m != nil {
		if m.OldRenames != nil || m.OldApplied != nil || m.OldKnownHubs != nil || m.OldSeenVersions != nil || m.OldDirectoryVersion != nil {
			m.OldRenames, m.OldApplied, m.OldKnownHubs, m.OldSeenVersions, m.OldDirectoryVersion = nil, nil, nil, nil, nil
			changed = true
		}
		for i := range m.Links {
			if l := &m.Links[i]; l.OldUsers != nil {
				l.OldUsers = nil
				changed = true
				who := l.Name
				if who == "" {
					who = fmt.Sprintf("link %d", i+1)
				}
				c.Notes = append(c.Notes, fmt.Sprintf("mesh: %s no longer lists users: a board is shared with a whole hub now", who))
			}
		}
	}
	return changed
}
