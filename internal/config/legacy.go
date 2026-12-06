package config

import (
	"fmt"
	"slices"
	"strings"

	"github.com/lyx10101010/embedded-benchhub/internal/target"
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
//   - a board's level for this hub's agents becomes the most any
//     converted agent could do on it before, at most operate;
//   - a board's level for users of other hubs becomes its level for
//     other hubs (share.others);
//   - what links and the mesh kept to follow renames of users and hubs
//     is dropped.
//
// It reports whether anything changed, so that the file is saved.
func (c *Config) convertLegacy() bool {
	changed := false
	legacy := c.OldUsers != nil
	// agents are the agents converted here, by their old names, which
	// the old grants use.
	var agents []legacyAgent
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
			c.Owner.Name = c.legacyName("owner", c.Owner.Name)
			if CheckOwnerName(c.Owner.Name) != nil {
				c.Owner.Name = ""
			}
			c.Notes = append(c.Notes, fmt.Sprintf("users: administrator %q is now this hub's owner, with the same password, token and SSH keys", u.Name))
			if u.PasswordHash == "" && u.Token != "" {
				c.Owner.KeepTokenAtSetup = true
				c.Notes = append(c.Notes, fmt.Sprintf("users: administrator %q had no password: set the owner's password with the setup code or \"benchhub password\"; the token stays the owner's", u.Name))
			}
		}
		for i, u := range c.OldUsers {
			name := strings.TrimSpace(u.Name)
			switch {
			case i == owner:
			case strings.EqualFold(strings.TrimSpace(u.Kind), KindAgent):
				name = c.legacyName("agent", name)
				if _, taken := c.AgentNamed(name); taken {
					c.Notes = append(c.Notes, fmt.Sprintf("users: agent %q was dropped: an agent of that name exists", name))
					continue
				}
				c.Agents = append(c.Agents, Agent{ID: NewAgentID(), Name: name, Token: u.Token})
				agents = append(agents, legacyAgent{name: strings.TrimSpace(u.Name), ble: u.BLE})
				c.Notes = append(c.Notes, fmt.Sprintf("users: agent %q is now an agent of this hub, with the same token", name))
			default:
				c.Notes = append(c.Notes, fmt.Sprintf("users: person %q was dropped: a hub has one owner now", name))
			}
		}
		c.OldUsers = nil
		c.noteLegacyBLE(agents)
	}
	if c.OldGrantsByHub != nil {
		c.OldGrantsByHub = nil
		changed = true
	}
	for i := range c.Targets {
		t := &c.Targets[i]
		a := t.OldAccess
		if a == nil {
			if legacy && t.Agents == "" {
				// Without an access block, this hub's users could view.
				t.Agents = target.LevelView.String()
				c.Notes = append(c.Notes, fmt.Sprintf("device %q: this hub's agents may view it, as they could before", t.Name))
			}
			continue
		}
		changed = true
		t.OldAccess = nil
		if t.Agents == "" {
			l := legacyAgentLevel(*a, agents)
			t.Agents = l.String()
			if l == target.LevelNone {
				c.Notes = append(c.Notes, fmt.Sprintf("device %q: this hub's agents may not see it, as no agent could before", t.Name))
			} else {
				c.Notes = append(c.Notes, fmt.Sprintf("device %q: this hub's agents may %s it, the most any agent could before", t.Name, t.Agents))
			}
		}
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

// legacyAgent is an agent converted from a file from before the owner.
type legacyAgent struct {
	name string // its name in that file, which grants used
	ble  bool   // it could use the Bluetooth adapter
}

// legacyAgentLevel is the level of this hub's agents on a board whose old
// access is a: the most any of agents could do on it, on the whole board
// or on one console, at most operate. With no agents it is the level an
// agent without a grant had. A board that no agent could see gets none.
func legacyAgentLevel(a legacyAccess, agents []legacyAgent) target.Level {
	def := target.LevelView
	if d := strings.TrimSpace(a.Default); d != "" {
		if l, err := target.ParseLevel(strings.ToLower(d)); err == nil {
			def = l
		} else {
			// Unreadable: give agents nothing rather than guess.
			def = target.LevelNone
		}
	}
	if len(agents) == 0 {
		return min(def, target.LevelOperate)
	}
	most := target.LevelNone
	for _, ag := range agents {
		l := def
		for _, g := range a.Grants {
			user, level, consoles := legacyGrant(g)
			if user != ag.name {
				continue
			}
			gl, err := target.ParseLevel(strings.ToLower(strings.TrimSpace(level)))
			if err != nil {
				continue
			}
			if consoles {
				// A grant on some consoles left the rest at the default.
				l = max(l, gl)
			} else {
				l = gl
			}
			break
		}
		most = max(most, l)
	}
	return min(most, target.LevelOperate)
}

// legacyGrant reads one old grant: the user it is for, its level, and
// whether it is limited to some consoles.
func legacyGrant(g any) (user, level string, consoles bool) {
	m, ok := g.(map[string]any)
	if !ok {
		return "", "", false
	}
	user, _ = m["user"].(string)
	level, _ = m["level"].(string)
	cs, _ := m["consoles"].([]any)
	return strings.TrimSpace(user), level, len(cs) > 0
}

// legacyName replaces the '@' and '/' an old name may hold, which today's
// names leave to timelines and board names, with '-', and notes it.
func (c *Config) legacyName(what, name string) string {
	clean := strings.NewReplacer("@", "-", "/", "-").Replace(name)
	if clean != name {
		c.Notes = append(c.Notes, fmt.Sprintf("users: %s %q is now called %q: names may not hold '@' or '/'", what, name, clean))
	}
	return clean
}

// noteLegacyBLE notes how the Bluetooth adapter is shared with agents
// now: one tool group, ble, for every agent, where each user had a
// setting of its own.
func (c *Config) noteLegacyBLE(agents []legacyAgent) {
	var had, lacked []string
	for _, ag := range agents {
		if ag.ble {
			had = append(had, ag.name)
		} else {
			lacked = append(lacked, ag.name)
		}
	}
	on := slices.Contains(c.MCPToolsOn, "ble")
	switch {
	case on && len(lacked) > 0:
		c.Notes = append(c.Notes, fmt.Sprintf("users: every agent may use the Bluetooth adapter now that the ble tool group is on, also %s, which could not before; turn the group off in Settings, AI tools, to stop that", strings.Join(lacked, ", ")))
	case !on && len(had) > 0:
		c.Notes = append(c.Notes, fmt.Sprintf("users: %s could use the Bluetooth adapter; agents use it now only when the ble tool group is on (Settings, AI tools), and then every agent does", strings.Join(had, ", ")))
	}
}
