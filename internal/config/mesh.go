package config

import (
	"errors"
	"fmt"
	"net"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"
)

// Mesh links this hub to other hubs, so that a board on another hub can
// be used as hub/board. The hub with the hardware decides who may do what
// on it.
type Mesh struct {
	// Name is this hub's name in the mesh, which its links present to the
	// other hubs. Links need it.
	Name string `yaml:"name,omitempty" json:"name"`
	// Key is this hub's private key: the base64url of the 32-byte seed of
	// an Ed25519 key, made by benchhub on the first start. The hub ID
	// comes from it. It is never sent to a page or logged.
	Key string `yaml:"key,omitempty" json:"-"`
	// Discovery is false to stop announcing this hub on the LAN and
	// listening for others; nil means on.
	Discovery *bool `yaml:"discovery,omitempty" json:"discovery,omitempty"`
	// Ignored are IDs of hubs whose link requests are not shown. Never an
	// ID that is linked.
	Ignored []string `yaml:"ignored,omitempty" json:"ignored,omitempty"`
	// HolderGrace is how long control held by a user of another hub is
	// kept after that hub becomes unreachable, for example "2m"; empty
	// means DefaultHolderGrace.
	HolderGrace string `yaml:"holder_grace,omitempty" json:"holder_grace,omitempty"`
	// Links are the hubs this hub talks to directly.
	Links []Link `yaml:"links,omitempty" json:"links"`

	// OldID is read only to refuse a file from before hub keys, with a
	// message saying what to do instead.
	OldID any `yaml:"id,omitempty" json:"-"`
}

// Link is a direct link to one other hub.
type Link struct {
	// ID is the other hub's ID: required, unique, and never this hub's
	// ID.
	ID string `yaml:"id" json:"id"`
	// Name is the name the other hub last presented. It is learned and
	// saved, empty until first contact, and need not be unique.
	Name string `yaml:"name,omitempty" json:"name,omitempty"`
	// Address is the other hub's host:port. Without it this side waits
	// for the other hub to dial.
	Address string `yaml:"address,omitempty" json:"address,omitempty"`
	// Users are the users the other hub may speak for here: user names,
	// or local@<hub> for the browser on another hub's bench machine.
	// Empty means all.
	Users []string `yaml:"users,omitempty" json:"users,omitempty"`
	// Off keeps the link configured but down.
	Off bool `yaml:"off,omitempty" json:"off,omitempty"`

	// OldHub and OldSecret are read only to refuse a link from before hub
	// keys, with a message saying what to do instead.
	OldHub    any `yaml:"hub,omitempty" json:"-"`
	OldSecret any `yaml:"secret,omitempty" json:"-"`
}

// DefaultHolderGrace is how long control held from another hub is kept
// after that hub becomes unreachable.
const DefaultHolderGrace = 2 * time.Minute

// MaxHolderGrace is the longest holder grace: a board held by a user of
// a hub that is gone should not stay blocked for longer.
const MaxHolderGrace = time.Hour

// MaxLinks is the most links a hub may have.
const MaxLinks = 32

// hubName keeps hub names free of "/", "@" and ".", so a hub name never
// looks like a user name or a board path.
var hubName = regexp.MustCompile(`^[a-z0-9][a-z0-9-]{0,31}$`)

var hubID = regexp.MustCompile(`^[0-9a-f]{32}$`)

// localPrefix starts the name of another hub's bench browser.
const localPrefix = "local@"

// errOldMesh refuses a mesh section from before hub keys: its links held
// a name and a shared secret. It never shows the secret.
var errOldMesh = errors.New("mesh: links now use hub IDs instead of names and secrets; remove the mesh section's id and links and add the hubs again (docs/mesh.md)")

// CheckHubName checks a hub name against the rule for names.
func CheckHubName(name string) error {
	if !hubName.MatchString(name) {
		return fmt.Errorf("hub name %q: use 1-32 lower-case letters, digits or '-', starting with a letter or digit", name)
	}
	return nil
}

// CheckMeshUser checks a name a link may speak for: a user name, or
// local@<hub> for the browser on that hub's bench machine.
func CheckMeshUser(name string) error {
	if hub, ok := strings.CutPrefix(name, localPrefix); ok {
		if err := CheckHubName(hub); err != nil {
			return fmt.Errorf("user name %q: local@ must be followed by a hub name: %w", name, err)
		}
		return nil
	}
	return CheckUserName(name)
}

// HolderGraceDuration parses HolderGrace; empty, or no mesh at all, is
// DefaultHolderGrace.
func (m *Mesh) HolderGraceDuration() (time.Duration, error) {
	if m == nil || strings.TrimSpace(m.HolderGrace) == "" {
		return DefaultHolderGrace, nil
	}
	d, err := time.ParseDuration(strings.TrimSpace(m.HolderGrace))
	if err != nil || d < 0 {
		return 0, fmt.Errorf("holder_grace %q: use a duration such as 2m", m.HolderGrace)
	}
	if d > MaxHolderGrace {
		return 0, fmt.Errorf("holder_grace %q: at most 1h", m.HolderGrace)
	}
	return d, nil
}

// Ignore adds the hub id, which is canonical, to the ignored hubs, unless
// it is there already. When MaxIgnored are ignored, the one ignored
// longest ago is dropped: ignoring must keep working, and the oldest is
// the least likely to still be asking.
func (m *Mesh) Ignore(id string) {
	if slices.Contains(m.Ignored, id) {
		return
	}
	if over := len(m.Ignored) + 1 - MaxIgnored; over > 0 {
		m.Ignored = slices.Delete(m.Ignored, 0, over)
	}
	m.Ignored = append(m.Ignored, id)
}

// Unignore removes the hub id from the ignored hubs: adding a hub by hand
// is a decision, which lifts an earlier "ignore".
func (m *Mesh) Unignore(id string) {
	m.Ignored = slices.DeleteFunc(m.Ignored, func(i string) bool { return i == id })
}

// Clone returns a deep copy of m; nil stays nil.
func (m *Mesh) Clone() *Mesh {
	if m == nil {
		return nil
	}
	out := *m
	out.Ignored = slices.Clone(m.Ignored)
	if m.Discovery != nil {
		d := *m.Discovery
		out.Discovery = &d
	}
	if m.Links != nil {
		out.Links = make([]Link, len(m.Links))
		for i, l := range m.Links {
			l.Users = slices.Clone(l.Users)
			out.Links[i] = l
		}
	}
	return &out
}

// CheckMesh validates c.Mesh, if there is one. It trims names and
// addresses and writes IDs in the canonical form, in place. Its errors
// never show the key.
func (c *Config) CheckMesh() error {
	m := c.Mesh
	if m == nil {
		return nil
	}
	if m.OldID != nil {
		return errOldMesh
	}
	for _, l := range m.Links {
		if l.OldHub != nil || l.OldSecret != nil {
			return errOldMesh
		}
	}
	m.Name = strings.TrimSpace(m.Name)
	if m.Name != "" {
		if err := CheckHubName(m.Name); err != nil {
			return fmt.Errorf("mesh: this hub's mesh name: %w", err)
		}
	}
	var own string
	if strings.TrimSpace(m.Key) != "" {
		_, id, err := m.Identity()
		if err != nil {
			return err
		}
		own = id
	}
	if _, err := m.HolderGraceDuration(); err != nil {
		return fmt.Errorf("mesh: %w", err)
	}
	if len(m.Links) > MaxLinks {
		return fmt.Errorf("mesh: %d links: a hub may have at most %d links", len(m.Links), MaxLinks)
	}
	if len(m.Links) > 0 && m.Name == "" {
		return errors.New("mesh: links need this hub's name: set mesh.name")
	}
	seenID := map[string]bool{}
	for i := range m.Links {
		l := &m.Links[i]
		l.Address = strings.TrimSpace(l.Address)
		if err := checkIDLink(own, l); err != nil {
			// The ID is named only once it parsed: before, it may be
			// anything pasted, a key included.
			if hubID.MatchString(l.ID) {
				return fmt.Errorf("mesh: link to hub %s: %w", FormatHubID(l.ID), err)
			}
			return fmt.Errorf("mesh: link %d: %w", i+1, err)
		}
		if seenID[l.ID] {
			return fmt.Errorf("mesh: two links to hub %s; give each hub one", FormatHubID(l.ID))
		}
		seenID[l.ID] = true
	}
	return checkIgnored(own, m)
}

// checkIDLink validates one link. Its fields are trimmed and the ID is
// written in the canonical form.
func checkIDLink(own string, l *Link) error {
	if strings.TrimSpace(l.ID) == "" {
		return errors.New("a link needs the other hub's ID")
	}
	id, err := ParseHubID(l.ID)
	if err != nil {
		return err
	}
	l.ID = id
	if id == own {
		return errors.New("a link may not name this hub's own ID")
	}
	l.Name = strings.TrimSpace(l.Name)
	if l.Name != "" {
		if err := CheckHubName(l.Name); err != nil {
			return err
		}
	}
	if err := checkLinkAddress(l); err != nil {
		return err
	}
	return checkLinkUsers(l)
}

// checkIgnored validates m.Ignored and writes its IDs in the canonical
// form.
func checkIgnored(own string, m *Mesh) error {
	if len(m.Ignored) > MaxIgnored {
		return fmt.Errorf("mesh: %d ignored hubs: at most %d", len(m.Ignored), MaxIgnored)
	}
	seen := map[string]bool{}
	for i, raw := range m.Ignored {
		id, err := ParseHubID(raw)
		if err != nil {
			return fmt.Errorf("mesh: ignored: %w", err)
		}
		if id == own {
			return errors.New("mesh: ignored: this hub's own ID is listed")
		}
		if _, linked := m.LinkByID(id); linked {
			return fmt.Errorf("mesh: hub %s is both linked and ignored; remove one", FormatHubID(id))
		}
		m.Ignored[i] = id
		if seen[id] {
			return fmt.Errorf("mesh: ignored: hub %s is listed twice", FormatHubID(id))
		}
		seen[id] = true
	}
	return nil
}

// checkLinkAddress validates the address of a link, if it has one.
func checkLinkAddress(l *Link) error {
	if l.Address == "" {
		return nil
	}
	host, port, err := net.SplitHostPort(l.Address)
	n, perr := strconv.Atoi(port)
	if err != nil || host == "" || perr != nil || n < 1 || n > 65535 {
		return fmt.Errorf("address %q: want host:port, for example 192.0.2.20:7300", l.Address)
	}
	return nil
}

// checkLinkUsers validates, and trims, the users a link may speak for.
func checkLinkUsers(l *Link) error {
	for i := range l.Users {
		l.Users[i] = strings.TrimSpace(l.Users[i])
		if err := CheckMeshUser(l.Users[i]); err != nil {
			return fmt.Errorf("users: %w", err)
		}
	}
	return nil
}
