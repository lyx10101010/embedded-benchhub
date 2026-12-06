package config

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"regexp"
	"slices"
	"strings"
	"time"

	"golang.org/x/crypto/ssh"

	"github.com/lyx10101010/embedded-benchhub/internal/target"
)

// DefaultAgentIdleRelease is how long an agent may hold control without
// doing anything before it is released for others. Agents forget to
// release control more often than people do.
const DefaultAgentIdleRelease = 10 * time.Minute

// User is a person or an agent who may use the bench. Everyone signs in
// as a user, also on the bench machine.
type User struct {
	Name string `yaml:"name" json:"name"`
	// Kind is human or agent.
	Kind string `yaml:"kind" json:"kind"`
	// Admin may change devices, users and settings, and may do anything
	// on every board. Agents are never administrators.
	Admin bool `yaml:"admin,omitempty" json:"admin"`
	// PasswordHash is the bcrypt hash of a person's password, for the web
	// page and SSH. Agents have none: they use their token.
	PasswordHash string `yaml:"password_hash,omitempty" json:"-"`
	// Token is the user's bearer token for REST, MCP and the command line.
	Token string `yaml:"token" json:"token"`
	// SSHKeys are public keys, one authorized_keys line each, that log in
	// over SSH as this user.
	SSHKeys []string `yaml:"ssh_keys,omitempty" json:"ssh_keys"`
	// BLE lets the user use the bench's Bluetooth adapter. Administrators
	// may always.
	BLE bool `yaml:"ble,omitempty" json:"ble"`
}

// Access is who may do what on a board. A board without it lets this
// hub's users watch and nobody else do more, as if Default were view,
// and hides it from users of other hubs.
type Access struct {
	// Default is the level of this hub's users without a grant: none,
	// view, operate or manage. Empty means view.
	Default string `yaml:"default,omitempty" json:"default,omitempty"`
	// Mesh is the level of users of other hubs without a grant. Empty
	// means none.
	Mesh   string  `yaml:"mesh,omitempty" json:"mesh,omitempty"`
	Grants []Grant `yaml:"grants,omitempty" json:"grants,omitempty"`
}

// Grant gives one user a level on a board, or on some of its consoles.
type Grant struct {
	// User is who the grant is for: a plain name is a user of this hub,
	// name@hub that hub's user, and name@* that name on any linked hub.
	User  string `yaml:"user" json:"user"`
	Level string `yaml:"level" json:"level"`
	// Consoles limits the grant to these consoles; empty means the whole
	// board.
	Consoles []string `yaml:"consoles,omitempty" json:"consoles,omitempty"`
}

// UserGrant is one of a user's grants, seen from the user: the board it is
// on and what it allows there.
type UserGrant struct {
	Target   string   `json:"target"`
	Level    string   `json:"level"`
	Consoles []string `json:"consoles,omitempty"`
}

// User kinds.
const (
	KindHuman = string(target.KindHuman)
	KindAgent = string(target.KindAgent)
)

// userName keeps names free of "+" and "/", which SSH login names use to
// separate the user from the device and console.
var userName = regexp.MustCompile(`^[a-z0-9][a-z0-9._-]{0,31}$`)

// reservedNames are taken by the person on a loopback GDB port, who is
// nobody's account, and by benchhub itself in logs and events.
var reservedNames = []string{"local", "benchhub"}

// MinTokenLength is the shortest token accepted, so a token cannot be
// guessed.
const MinTokenLength = 16

var (
	errOldTokens  = errors.New(`tokens: benchhub now has users instead of tokens; delete the tokens section and create users in Settings, Users, or with "benchhub user add" (docs/linux-service.md)`)
	errOldSSHKeys = errors.New(`ssh_authorized_keys: SSH keys now belong to users; delete this section and add each key to its owner's ssh_keys in Settings, Users, or under users in this file (docs/linux-service.md)`)
)

// CheckUserName checks a user name against the rule for names. Grants use
// it too, for the name part of a user of another hub (CheckGrantUser), so
// that every name a grant holds could log in.
func CheckUserName(name string) error {
	if !userName.MatchString(name) {
		return fmt.Errorf("user name %q: use 1-32 lower-case letters, digits, '.', '_' or '-', starting with a letter or digit", name)
	}
	if slices.Contains(reservedNames, name) {
		return fmt.Errorf("the user name %q is reserved", name)
	}
	return nil
}

// AnyHub is the hub part of a grant to a name on any linked hub,
// name@*. It keeps the grants of a file from before grants named the hub
// meaning what they meant.
const AnyHub = "*"

// SplitGrantUser splits a grant's user into the user's name and hub: the
// hub is empty for a user of this hub, and AnyHub for any linked hub.
func SplitGrantUser(user string) (name, hub string) {
	name, hub, _ = strings.Cut(user, "@")
	return name, hub
}

// CheckGrantUser checks a grant's user: name, name@hub or name@*, where
// name follows the rule for user names and hub the rule for hub names.
func CheckGrantUser(user string) error {
	name, hub, qualified := strings.Cut(user, "@")
	if err := CheckUserName(name); err != nil {
		return err
	}
	if !qualified || hub == AnyHub {
		return nil
	}
	if err := CheckHubName(hub); err != nil {
		return fmt.Errorf("user %q: %w", user, err)
	}
	return nil
}

// CheckUsers validates the users, for example after one was added or
// changed. It trims names and lower-cases kinds in place.
func (c *Config) CheckUsers() error {
	names := map[string]bool{}
	tokens := map[string]bool{}
	for i := range c.Users {
		u := &c.Users[i]
		u.Name = strings.TrimSpace(u.Name)
		u.Kind = strings.ToLower(strings.TrimSpace(u.Kind))
		where := fmt.Sprintf("users[%d] (%s)", i, u.Name)
		if err := CheckUserName(u.Name); err != nil {
			return fmt.Errorf("users[%d]: %w", i, err)
		}
		if names[u.Name] {
			return fmt.Errorf("duplicate user name %q", u.Name)
		}
		names[u.Name] = true
		switch u.Kind {
		case KindHuman:
		case KindAgent:
			if u.Admin {
				return fmt.Errorf("%s: an agent cannot be an administrator", where)
			}
			if u.PasswordHash != "" {
				return fmt.Errorf("%s: an agent has no password; it uses its token", where)
			}
		default:
			return fmt.Errorf("%s: kind must be human or agent", where)
		}
		if len(u.Token) < MinTokenLength {
			return fmt.Errorf("%s: the token must be at least %d characters", where, MinTokenLength)
		}
		if tokens[u.Token] {
			return fmt.Errorf("%s: the token is another user's token", where)
		}
		tokens[u.Token] = true
		if u.PasswordHash != "" && !strings.HasPrefix(u.PasswordHash, "$2") {
			return fmt.Errorf("%s: password_hash is not a bcrypt hash; set the password in Settings, Users, or with \"benchhub user passwd\"", where)
		}
	}
	_, err := c.UserKeys()
	return err
}

// User returns the user with the given name.
func (c *Config) User(name string) (*User, bool) {
	for i := range c.Users {
		if c.Users[i].Name == name {
			return &c.Users[i], true
		}
	}
	return nil, false
}

// UserKeys parses every user's SSH keys, by user name. A key may belong to
// one user only, so that it says who is logging in.
func (c *Config) UserKeys() (map[string][]AuthorizedKey, error) {
	out := map[string][]AuthorizedKey{}
	owner := map[string]string{}
	for _, u := range c.Users {
		for i, line := range u.SSHKeys {
			key, comment, _, _, err := ssh.ParseAuthorizedKey([]byte(line))
			if err != nil {
				return nil, fmt.Errorf("user %q: ssh_keys: key %d is not an OpenSSH public key (paste the content of a .pub file, such as id_ed25519.pub)", u.Name, i+1)
			}
			id := string(key.Marshal())
			if other, ok := owner[id]; ok && other != u.Name {
				return nil, fmt.Errorf("user %q: ssh_keys: key %d is also user %q's key; a key may belong to one user only", u.Name, i+1, other)
			}
			owner[id] = u.Name
			name := strings.Join(strings.Fields(comment), "_")
			if name == "" {
				name = ssh.FingerprintSHA256(key)[:15]
			}
			out[u.Name] = append(out[u.Name], AuthorizedKey{Key: key, Name: name})
		}
	}
	return out, nil
}

// AgentIdleReleaseDuration parses AgentIdleRelease. Zero means "never".
func (c *Config) AgentIdleReleaseDuration() (time.Duration, error) {
	switch strings.TrimSpace(c.AgentIdleRelease) {
	case "":
		return DefaultAgentIdleRelease, nil
	case "0", "off", "never":
		return 0, nil
	}
	d, err := time.ParseDuration(c.AgentIdleRelease)
	if err != nil || d < 0 {
		return 0, fmt.Errorf("agent_idle_release %q: use a duration such as 10m, or 0 to turn it off", c.AgentIdleRelease)
	}
	return d, nil
}

// consoleNames lists the consoles of t that a grant may name, including
// the probe's RTT console.
func consoleNames(t *Target) []string {
	var out []string
	for _, con := range t.Consoles {
		out = append(out, con.Name)
	}
	if t.Probe != nil && t.Probe.RTTEnabled() && !slices.Contains(out, RTTConsole) {
		out = append(out, RTTConsole)
	}
	return out
}

// checkGrant validates one grant on t.
func checkGrant(t *Target, g Grant) error {
	if _, err := target.ParseLevel(g.Level); err != nil {
		return fmt.Errorf("user %q: %w", g.User, err)
	}
	have := consoleNames(t)
	for _, name := range g.Consoles {
		if !slices.Contains(have, name) {
			return fmt.Errorf("user %q is granted console %q, which this device does not have", g.User, name)
		}
	}
	return nil
}

// normalizeAccess validates t's access; it needs nothing but the target.
func normalizeAccess(t *Target) error {
	a := t.Access
	if a == nil {
		return nil
	}
	a.Default = strings.ToLower(strings.TrimSpace(a.Default))
	if a.Default != "" {
		if _, err := target.ParseLevel(a.Default); err != nil {
			return fmt.Errorf("access: default: %w", err)
		}
	}
	a.Mesh = strings.ToLower(strings.TrimSpace(a.Mesh))
	if a.Mesh != "" {
		if _, err := target.ParseLevel(a.Mesh); err != nil {
			return fmt.Errorf("access: mesh: %w", err)
		}
	}
	seen := map[string]bool{}
	for i := range a.Grants {
		g := &a.Grants[i]
		g.User = strings.TrimSpace(g.User)
		g.Level = strings.ToLower(strings.TrimSpace(g.Level))
		if g.User == "" {
			return fmt.Errorf("access: grant %d has no user", i+1)
		}
		if err := CheckGrantUser(g.User); err != nil {
			return fmt.Errorf("access: grant %d: %w", i+1, err)
		}
		if seen[g.User] {
			return fmt.Errorf("access: user %q has two grants; give each user one", g.User)
		}
		seen[g.User] = true
		if err := checkGrant(t, *g); err != nil {
			return fmt.Errorf("access: %w", err)
		}
	}
	return nil
}

// CheckAccess checks t's grants against the users: an agent may not be
// granted manage, since taking control from a person is a person's
// decision. A grant to a user of this hub names the user alone, not
// name@<this hub>. A plain name that is no user here is allowed: it
// matches nobody until a user of that name is added. t must have been
// normalized.
func (c *Config) CheckAccess(t *Target) error {
	if t.Access == nil {
		return nil
	}
	self := ""
	if c.Mesh != nil {
		self = c.Mesh.Name
	}
	for _, g := range t.Access.Grants {
		if name, hub := SplitGrantUser(g.User); self != "" && hub == self {
			return fmt.Errorf("access: %q names this hub; grant this hub's user as %q, or rename this hub if the grant is for another hub of that name", g.User, name)
		}
		if err := c.checkAgentLevel(g.User, g.Level); err != nil {
			return fmt.Errorf("access: %w", err)
		}
	}
	return nil
}

// CheckOwnHubGrants fails when a grant names a user of a hub called as
// this hub is, name@<this hub>. Renaming this hub to the name of the hub
// such a grant was for would leave the grant matching nobody.
func (c *Config) CheckOwnHubGrants() error {
	if c.Mesh == nil || c.Mesh.Name == "" {
		return nil
	}
	for _, t := range c.Targets {
		if t.Access == nil {
			continue
		}
		for _, g := range t.Access.Grants {
			if _, hub := SplitGrantUser(g.User); hub == c.Mesh.Name {
				return fmt.Errorf("device %q has a grant for %q, a user of a hub called %s; remove it or give this hub another name", t.Name, g.User, hub)
			}
		}
	}
	return nil
}

// grantsToAnyHub rewrites t's grants to plain names that are not users of
// this hub to name@*, as they were meant for users of other hubs, and
// returns what it rewrote. A grant that would then be a second grant of
// that user is left as it is: it matches nobody.
func (c *Config) grantsToAnyHub(t *Target) []string {
	if t.Access == nil {
		return nil
	}
	var moved []string
	var a *Access
	for i, g := range t.Access.Grants {
		if _, hub := SplitGrantUser(g.User); hub != "" {
			continue
		}
		if _, ok := c.User(g.User); ok {
			continue
		}
		to := g.User + "@" + AnyHub
		if slices.ContainsFunc(t.Access.Grants, func(o Grant) bool { return o.User == to }) {
			continue
		}
		if a == nil {
			a = t.Access.Clone()
		}
		a.Grants[i].User = to
		moved = append(moved, fmt.Sprintf("%s on %q", to, t.Name))
	}
	if a != nil {
		t.Access = a
	}
	return moved
}

func (c *Config) checkAgentLevel(user, level string) error {
	if u, ok := c.User(user); ok && u.Kind == KindAgent && level == target.LevelManage.String() {
		return fmt.Errorf("user %q is an agent; agents may operate a board at most", user)
	}
	return nil
}

// GrantsOf returns the grants of user on every board, in board order.
func (c *Config) GrantsOf(user string) []UserGrant {
	out := []UserGrant{}
	for _, t := range c.Targets {
		if t.Access == nil {
			continue
		}
		for _, g := range t.Access.Grants {
			if g.User == user {
				out = append(out, UserGrant{Target: t.Name, Level: g.Level, Consoles: slices.Clone(g.Consoles)})
			}
		}
	}
	return out
}

// SetGrantsOf replaces user's grants on every board with grants. Nothing
// changes when any of them is invalid.
func (c *Config) SetGrantsOf(user string, grants []UserGrant) error {
	if err := CheckUserName(user); err != nil {
		return err
	}
	byTarget := map[string]Grant{}
	for _, ug := range grants {
		i := slices.IndexFunc(c.Targets, func(t Target) bool { return t.Name == ug.Target })
		if i < 0 {
			return fmt.Errorf("unknown device %q", ug.Target)
		}
		if _, dup := byTarget[ug.Target]; dup {
			return fmt.Errorf("device %q: two grants; give the user one per device", ug.Target)
		}
		g := Grant{User: user, Level: strings.ToLower(strings.TrimSpace(ug.Level)), Consoles: slices.Clone(ug.Consoles)}
		if err := checkGrant(&c.Targets[i], g); err != nil {
			return fmt.Errorf("device %q: %w", ug.Target, err)
		}
		if err := c.checkAgentLevel(user, g.Level); err != nil {
			return fmt.Errorf("device %q: %w", ug.Target, err)
		}
		byTarget[ug.Target] = g
	}
	for i := range c.Targets {
		t := &c.Targets[i]
		c.dropGrants(t, user)
		if g, ok := byTarget[t.Name]; ok {
			if t.Access == nil {
				t.Access = &Access{}
			}
			t.Access.Grants = append(t.Access.Grants, g)
		}
	}
	return nil
}

// dropGrants removes user's grants from t, and t's access when nothing is
// left of it.
func (c *Config) dropGrants(t *Target, user string) {
	if t.Access == nil {
		return
	}
	a := *t.Access
	a.Grants = slices.DeleteFunc(slices.Clone(a.Grants), func(g Grant) bool { return g.User == user })
	if len(a.Grants) == 0 {
		a.Grants = nil
		if a.Default == "" && a.Mesh == "" {
			t.Access = nil
			return
		}
	}
	t.Access = &a
}

// RemoveUser deletes a user and the user's grants on every board.
func (c *Config) RemoveUser(name string) error {
	i := slices.IndexFunc(c.Users, func(u User) bool { return u.Name == name })
	if i < 0 {
		return fmt.Errorf("unknown user %q", name)
	}
	c.Users = slices.Delete(slices.Clone(c.Users), i, i+1)
	for j := range c.Targets {
		c.dropGrants(&c.Targets[j], name)
	}
	return nil
}

// RenameUser renames the user called from to to, and moves the user's
// grants on every board to the new name. Token, password and SSH keys
// stay. to is trimmed and must follow the rule for names, must not be
// reserved and must not be another user's. No plain grant may name it
// either: whoever added that grant meant someone else, and the renamed
// user would get it. Grants to name@hub are users of other hubs and
// never clash. The rename is added to mesh.renames, so that other hubs
// move their grants to name@<this hub> along. Renaming a user to the
// name they have changes nothing. Nothing changes when the rename is
// refused.
func (c *Config) RenameUser(from, to string) error {
	i := slices.IndexFunc(c.Users, func(u User) bool { return u.Name == from })
	if i < 0 {
		return fmt.Errorf("unknown user %q", from)
	}
	to = strings.TrimSpace(to)
	if to == from {
		return nil
	}
	if err := CheckUserName(to); err != nil {
		return err
	}
	if _, taken := c.User(to); taken {
		return fmt.Errorf("the user name %q is taken; choose another", to)
	}
	for _, t := range c.Targets {
		if t.Access == nil {
			continue
		}
		if slices.ContainsFunc(t.Access.Grants, func(g Grant) bool { return g.User == to }) {
			return fmt.Errorf("device %q has a grant for %q, which is no user of this hub; remove it or choose another name", t.Name, to)
		}
	}
	// A link's users are users of the other hub; one of this hub of the
	// same name would be taken for them.
	if c.Mesh != nil {
		for _, l := range c.Mesh.Links {
			if slices.Contains(l.Users, to) {
				return fmt.Errorf("a link to hub %s speaks for a user %q of that hub; choose another name", FormatHubID(l.ID), to)
			}
		}
	}
	seq, err := c.nextRenameSeq()
	if err != nil {
		return err
	}
	c.Users = slices.Clone(c.Users)
	c.Users[i].Name = to
	c.recordRename(seq, from, to)
	for j := range c.Targets {
		t := &c.Targets[j]
		if t.Access == nil || !slices.ContainsFunc(t.Access.Grants, func(g Grant) bool { return g.User == from }) {
			continue
		}
		a := t.Access.Clone()
		for k := range a.Grants {
			if a.Grants[k].User == from {
				a.Grants[k].User = to
			}
		}
		t.Access = a
	}
	return nil
}

// Revision is a short fingerprint of a, nil included. An editor sends
// back the revision of the access it loaded, so a save does not undo a
// change someone else made meanwhile.
func (a *Access) Revision() string {
	b, err := json.Marshal(a)
	if err != nil {
		// An Access is strings only; it always marshals.
		panic(err)
	}
	sum := sha256.Sum256(b)
	return hex.EncodeToString(sum[:8])
}

// GrantsRevision is a short fingerprint of a user's grants, as GrantsOf
// returns them. Like Access.Revision, it lets an editor of the grants
// notice that someone changed them meanwhile.
func GrantsRevision(g []UserGrant) string {
	b, err := json.Marshal(g)
	if err != nil {
		// A UserGrant is strings only; it always marshals.
		panic(err)
	}
	sum := sha256.Sum256(b)
	return hex.EncodeToString(sum[:8])
}

// Clone returns a deep copy of a; nil stays nil.
func (a *Access) Clone() *Access {
	if a == nil {
		return nil
	}
	out := *a
	out.Grants = make([]Grant, len(a.Grants))
	for i, g := range a.Grants {
		g.Consoles = slices.Clone(g.Consoles)
		out.Grants[i] = g
	}
	if a.Grants == nil {
		out.Grants = nil
	}
	return &out
}
