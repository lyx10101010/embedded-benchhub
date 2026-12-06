package config

import (
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"regexp"
	"slices"
	"strings"
	"time"
	"unicode"

	"golang.org/x/crypto/ssh"

	"github.com/lyx10101010/embedded-benchhub/internal/target"
)

// DefaultAgentIdleRelease is how long an agent may hold control without
// doing anything before it is released for others. Agents forget to
// release control more often than people do.
const DefaultAgentIdleRelease = 10 * time.Minute

// Owner is the one person this hub belongs to. The owner manages every
// board of the hub, signs in to the web page with the password, and uses
// the token from scripts and the command line.
type Owner struct {
	// Name is what the owner is called in timelines and on other hubs;
	// empty means the hub's name (OwnerName).
	Name string `yaml:"name,omitempty" json:"name"`
	// PasswordHash is the bcrypt hash of the owner's password, for the
	// web page and SSH. It is empty until setup sets it.
	PasswordHash string `yaml:"password_hash,omitempty" json:"-"`
	// Token is the owner's bearer token for REST and the command line.
	Token string `yaml:"token,omitempty" json:"-"`
	// SSHKeys are public keys, one authorized_keys line each, that log in
	// over SSH as the owner.
	SSHKeys []string `yaml:"ssh_keys,omitempty" json:"ssh_keys"`
	// KeepTokenAtSetup keeps Token when the setup code sets the first
	// password. Setup replaces the token otherwise, because nobody who
	// set up the hub knows it; a file converted from before the owner,
	// whose administrator had a token and no password, gives the owner
	// that administrator's token, which scripts may use.
	KeepTokenAtSetup bool `yaml:"keep_token_at_setup,omitempty" json:"-"`
}

// Agent is an AI agent that uses the hub with its own token. Its ID is
// who it is; its name is only shown, and may change.
type Agent struct {
	// ID is random, made when the agent is added, and never changes.
	ID string `yaml:"id" json:"id"`
	// Name is unique among this hub's agents.
	Name string `yaml:"name" json:"name"`
	// Token is the agent's bearer token for MCP, REST and SSH.
	Token string `yaml:"token" json:"-"`
}

// Share is who of other hubs may use a board: the hubs named in Hubs at
// their level, every other hub at Others. A hub's owner gets the level;
// its agents get at most operate.
type Share struct {
	Hubs []HubShare `yaml:"hubs,omitempty" json:"hubs"`
	// Others is the level of every hub not in Hubs: none (the default),
	// view, operate or manage.
	Others string `yaml:"others,omitempty" json:"others,omitempty"`
}

// HubShare is the level one other hub has on a board.
type HubShare struct {
	// Hub is the other hub's ID, which is who it is.
	Hub string `yaml:"hub" json:"hub"`
	// Name is the hub's name as last seen, a label only: benchhub
	// updates it when the hub is renamed.
	Name  string `yaml:"name,omitempty" json:"name,omitempty"`
	Level string `yaml:"level" json:"level"`
}

// Actor kinds, as the configuration and the API write them.
const (
	KindHuman = string(target.KindHuman)
	KindAgent = string(target.KindAgent)
)

// agentName keeps agent names free of "+", "/" and "@", which SSH login
// names and timelines use as separators.
var agentName = regexp.MustCompile(`^[a-z0-9][a-z0-9._-]{0,31}$`)

// agentID is an agent's ID: 16 random bytes in lower-case hex.
var agentID = regexp.MustCompile(`^[0-9a-f]{32}$`)

// reservedNames are taken by the person on a loopback GDB port and by
// benchhub itself in logs and events.
var reservedNames = []string{"local", "benchhub"}

// MinTokenLength is the shortest token accepted, so a token cannot be
// guessed.
const MinTokenLength = 16

// maxOwnerName bounds the owner's display name.
const maxOwnerName = 64

var (
	errOldTokens  = errors.New(`tokens: this file is from before benchhub had an owner and agents; delete the tokens section, then set the owner's password with "benchhub password" and add agents with "benchhub agent add" (docs/linux-service.md)`)
	errOldSSHKeys = errors.New(`ssh_authorized_keys: SSH keys now belong to the owner; move each key to owner.ssh_keys in this file (docs/linux-service.md)`)
)

// CheckAgentName checks an agent's name against the rule for names.
func CheckAgentName(name string) error {
	if !agentName.MatchString(name) {
		return fmt.Errorf("agent name %q: use 1-32 lower-case letters, digits, '.', '_' or '-', starting with a letter or digit", name)
	}
	if slices.Contains(reservedNames, name) {
		return fmt.Errorf("the agent name %q is reserved", name)
	}
	return nil
}

// CheckAgentID checks an agent ID: 32 lower-case hex digits.
func CheckAgentID(id string) error {
	if !agentID.MatchString(id) {
		return fmt.Errorf("agent ID %q: want 32 lower-case hex digits", clip(id))
	}
	return nil
}

// NewAgentID returns a random agent ID.
func NewAgentID() string {
	b := make([]byte, 16)
	if _, err := rand.Read(b); err != nil {
		panic(err)
	}
	return hex.EncodeToString(b)
}

// CheckOwnerName checks the owner's display name: printable, at most 64
// characters, without '@' or '/', and not one of the reserved names.
// Timelines write a caller of another hub as name@hub, and boards of
// another hub as hub/board: a name holding either could pass for someone
// else.
func CheckOwnerName(name string) error {
	if name != strings.TrimSpace(name) || len([]rune(name)) > maxOwnerName {
		return fmt.Errorf("owner name %q: use at most %d characters, without spaces at the ends", clip(name), maxOwnerName)
	}
	if strings.ContainsAny(name, "@/") {
		return fmt.Errorf("owner name %q: '@' and '/' are not allowed", clip(name))
	}
	for _, r := range name {
		if !unicode.IsPrint(r) {
			return fmt.Errorf("owner name %q: use printable characters", clip(name))
		}
	}
	if slices.Contains(reservedNames, name) {
		return fmt.Errorf("the owner name %q is reserved", name)
	}
	return nil
}

// OwnerName is the name the owner is shown with: Owner.Name, or else the
// hub's name, or else "owner".
func (c *Config) OwnerName() string {
	if c.Owner.Name != "" {
		return c.Owner.Name
	}
	if c.Mesh != nil && c.Mesh.Name != "" {
		return c.Mesh.Name
	}
	return "owner"
}

// HasOwnerPassword reports whether the owner's password is set, so the
// hub is set up.
func (c *Config) HasOwnerPassword() bool { return c.Owner.PasswordHash != "" }

// checkPeople validates the owner and the agents, for example after an
// agent was added or changed. It trims names in place.
func (c *Config) checkPeople() error {
	o := &c.Owner
	o.Name = strings.TrimSpace(o.Name)
	if o.Name != "" {
		if err := CheckOwnerName(o.Name); err != nil {
			return fmt.Errorf("owner: %w", err)
		}
	}
	if o.PasswordHash != "" && !strings.HasPrefix(o.PasswordHash, "$2") {
		return errors.New(`owner: password_hash is not a bcrypt hash; set the password with "benchhub password"`)
	}
	tokens := map[string]bool{}
	if o.Token != "" {
		if len(o.Token) < MinTokenLength {
			return fmt.Errorf("owner: the token must be at least %d characters", MinTokenLength)
		}
		tokens[o.Token] = true
	}
	names := map[string]bool{}
	ids := map[string]bool{}
	for i := range c.Agents {
		ag := &c.Agents[i]
		ag.Name = strings.TrimSpace(ag.Name)
		ag.ID = strings.ToLower(strings.TrimSpace(ag.ID))
		if err := CheckAgentName(ag.Name); err != nil {
			return fmt.Errorf("agents[%d]: %w", i, err)
		}
		where := fmt.Sprintf("agent %q", ag.Name)
		if err := CheckAgentID(ag.ID); err != nil {
			return fmt.Errorf("%s: %w", where, err)
		}
		if names[ag.Name] {
			return fmt.Errorf("two agents are called %q; give each its own name", ag.Name)
		}
		names[ag.Name] = true
		if ids[ag.ID] {
			return fmt.Errorf("%s: another agent has the same ID", where)
		}
		ids[ag.ID] = true
		if len(ag.Token) < MinTokenLength {
			return fmt.Errorf("%s: the token must be at least %d characters", where, MinTokenLength)
		}
		if tokens[ag.Token] {
			return fmt.Errorf("%s: the token is the owner's or another agent's", where)
		}
		tokens[ag.Token] = true
	}
	_, err := c.OwnerKeys()
	return err
}

// CheckPeople validates the owner and the agents; see checkPeople.
func (c *Config) CheckPeople() error { return c.checkPeople() }

// Agent returns the agent with the given ID.
func (c *Config) Agent(id string) (*Agent, bool) {
	for i := range c.Agents {
		if c.Agents[i].ID == id {
			return &c.Agents[i], true
		}
	}
	return nil, false
}

// AgentNamed returns the agent with the given name.
func (c *Config) AgentNamed(name string) (*Agent, bool) {
	for i := range c.Agents {
		if c.Agents[i].Name == name {
			return &c.Agents[i], true
		}
	}
	return nil, false
}

// FindAgent returns the agent a person means by nameOrID: its ID, or its
// name.
func (c *Config) FindAgent(nameOrID string) (*Agent, error) {
	if a, ok := c.Agent(strings.ToLower(strings.TrimSpace(nameOrID))); ok {
		return a, nil
	}
	if a, ok := c.AgentNamed(strings.TrimSpace(nameOrID)); ok {
		return a, nil
	}
	return nil, fmt.Errorf("no agent is called %q", clip(nameOrID))
}

// AddAgent adds an agent called name with a new ID and token, and
// returns it. Nothing changes when name is invalid or taken.
func (c *Config) AddAgent(name string) (Agent, error) {
	name = strings.TrimSpace(name)
	if err := CheckAgentName(name); err != nil {
		return Agent{}, err
	}
	if _, taken := c.AgentNamed(name); taken {
		return Agent{}, fmt.Errorf("an agent is already called %q; choose another name", name)
	}
	ag := Agent{ID: NewAgentID(), Name: name, Token: NewToken()}
	c.Agents = append(slices.Clone(c.Agents), ag)
	return ag, nil
}

// RenameAgent renames the agent with the ID id. Its ID and token stay,
// and so does anything it holds. Nothing changes when to is invalid or
// another agent's name.
func (c *Config) RenameAgent(id, to string) error {
	i := slices.IndexFunc(c.Agents, func(a Agent) bool { return a.ID == id })
	if i < 0 {
		return fmt.Errorf("unknown agent %q", clip(id))
	}
	to = strings.TrimSpace(to)
	if to == c.Agents[i].Name {
		return nil
	}
	if err := CheckAgentName(to); err != nil {
		return err
	}
	if _, taken := c.AgentNamed(to); taken {
		return fmt.Errorf("an agent is already called %q; choose another name", to)
	}
	c.Agents = slices.Clone(c.Agents)
	c.Agents[i].Name = to
	return nil
}

// NewAgentToken gives the agent with the ID id a new token and returns
// it. The old one stops working.
func (c *Config) NewAgentToken(id string) (string, error) {
	i := slices.IndexFunc(c.Agents, func(a Agent) bool { return a.ID == id })
	if i < 0 {
		return "", fmt.Errorf("unknown agent %q", clip(id))
	}
	c.Agents = slices.Clone(c.Agents)
	c.Agents[i].Token = NewToken()
	return c.Agents[i].Token, nil
}

// RemoveAgent deletes the agent with the ID id.
func (c *Config) RemoveAgent(id string) error {
	i := slices.IndexFunc(c.Agents, func(a Agent) bool { return a.ID == id })
	if i < 0 {
		return fmt.Errorf("unknown agent %q", clip(id))
	}
	c.Agents = slices.Delete(slices.Clone(c.Agents), i, i+1)
	return nil
}

// OwnerKeys parses the owner's SSH keys.
func (c *Config) OwnerKeys() ([]AuthorizedKey, error) {
	var out []AuthorizedKey
	seen := map[string]bool{}
	for i, line := range c.Owner.SSHKeys {
		key, comment, _, _, err := ssh.ParseAuthorizedKey([]byte(line))
		if err != nil {
			return nil, fmt.Errorf("owner: ssh_keys: key %d is not an OpenSSH public key (paste the content of a .pub file, such as id_ed25519.pub)", i+1)
		}
		id := string(key.Marshal())
		if seen[id] {
			return nil, fmt.Errorf("owner: ssh_keys: key %d is listed twice", i+1)
		}
		seen[id] = true
		name := strings.Join(strings.Fields(comment), "_")
		if name == "" {
			name = ssh.FingerprintSHA256(key)[:15]
		}
		out = append(out, AuthorizedKey{Key: key, Name: name})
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

// AgentLevel is the level of this hub's agents on t: none, view or
// operate. Empty means operate.
func (t *Target) AgentLevel() string {
	if t.Agents == "" {
		return target.LevelOperate.String()
	}
	return t.Agents
}

// normalizeShare validates t's agent level and share, which need nothing
// but the target, and drops a share that gives nothing.
func normalizeShare(t *Target) error {
	t.Agents = strings.ToLower(strings.TrimSpace(t.Agents))
	if t.Agents != "" {
		l, err := target.ParseLevel(t.Agents)
		if err != nil {
			return fmt.Errorf("agents: %w", err)
		}
		if l > target.LevelOperate {
			return errors.New("agents: agents may operate a board at most; use none, view or operate")
		}
		if l == target.LevelOperate {
			// The default; not written.
			t.Agents = ""
		}
	}
	s := t.Share
	if s == nil {
		return nil
	}
	s.Others = strings.ToLower(strings.TrimSpace(s.Others))
	if s.Others != "" {
		if _, err := target.ParseLevel(s.Others); err != nil {
			return fmt.Errorf("share: others: %w", err)
		}
		if s.Others == target.LevelNone.String() {
			s.Others = ""
		}
	}
	seen := map[string]bool{}
	for i := range s.Hubs {
		h := &s.Hubs[i]
		id, err := ParseHubID(h.Hub)
		if err != nil {
			return fmt.Errorf("share: hub %d: %w", i+1, err)
		}
		h.Hub = id
		if seen[id] {
			return fmt.Errorf("share: hub %s is listed twice; give each hub one level", FormatHubID(id))
		}
		seen[id] = true
		h.Name = strings.TrimSpace(h.Name)
		if h.Name != "" && CheckHubName(h.Name) != nil {
			// Only a label: a bad one is dropped, not refused.
			h.Name = ""
		}
		h.Level = strings.ToLower(strings.TrimSpace(h.Level))
		if _, err := target.ParseLevel(h.Level); err != nil {
			return fmt.Errorf("share: hub %s: %w", FormatHubID(id), err)
		}
	}
	if len(s.Hubs) == 0 {
		s.Hubs = nil
		if s.Others == "" {
			t.Share = nil
		}
	}
	return nil
}

// CheckShare fails when t's share names this hub itself. t must have been
// normalized.
func (c *Config) CheckShare(t *Target) error {
	if t.Share == nil || c.Mesh == nil || strings.TrimSpace(c.Mesh.Key) == "" {
		return nil
	}
	_, own, err := c.Mesh.Identity()
	if err != nil {
		return nil
	}
	for _, h := range t.Share.Hubs {
		if h.Hub == own {
			return errors.New("share: a board is not shared with its own hub")
		}
	}
	return nil
}

// RelabelShares sets the label of every share of the hub id to name, and
// reports whether any changed. Shares follow a hub by its ID; the label
// is only what people see.
func (c *Config) RelabelShares(id, name string) bool {
	if CheckHubName(name) != nil {
		return false
	}
	changed := false
	for i := range c.Targets {
		s := c.Targets[i].Share
		if s == nil {
			continue
		}
		j := slices.IndexFunc(s.Hubs, func(h HubShare) bool { return h.Hub == id && h.Name != name })
		if j < 0 {
			continue
		}
		// Copied: a clone of the configuration shares nothing else.
		s = s.Clone()
		s.Hubs[j].Name = name
		c.Targets[i].Share = s
		changed = true
	}
	return changed
}

// Revision is a short fingerprint of a board's sharing: its agent level
// and its share, nil included, but not the hubs' labels, which follow
// renames by themselves (RelabelShares). An editor sends back the
// revision it loaded, so a save does not undo a change someone else made
// meanwhile.
func (t *Target) Revision() string {
	var s *Share
	if t.Share != nil {
		s = t.Share.Clone()
		for i := range s.Hubs {
			s.Hubs[i].Name = ""
		}
	}
	b, err := json.Marshal(struct {
		Agents string `json:"agents"`
		Share  *Share `json:"share"`
	}{t.Agents, s})
	if err != nil {
		// Strings only; it always marshals.
		panic(err)
	}
	sum := sha256.Sum256(b)
	return hex.EncodeToString(sum[:8])
}

// Clone returns a deep copy of s; nil stays nil.
func (s *Share) Clone() *Share {
	if s == nil {
		return nil
	}
	out := *s
	out.Hubs = slices.Clone(s.Hubs)
	return &out
}
