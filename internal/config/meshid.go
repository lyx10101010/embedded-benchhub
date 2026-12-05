package config

import (
	"crypto/ed25519"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"errors"
	"fmt"
	"os"
	"strings"
)

// MaxIgnored is the most hub IDs a hub may keep as ignored.
const MaxIgnored = 256

// Hostname is the host name the default hub name is made from. Tests
// replace it.
var Hostname = os.Hostname

// ErrNoLink is returned, wrapped, by FindLink when nothing matches.
var ErrNoLink = errors.New("no such link")

// errBadKey refuses a mesh key. It never shows the key, not even a part
// of it.
var errBadKey = errors.New("mesh: the key is not valid (want the base64url of a 32-byte seed); remove it and benchhub makes a new one, which changes this hub's ID")

// NewMeshKey returns a new hub key: the base64url, without padding, of
// the 32-byte seed of an Ed25519 key.
func NewMeshKey() string {
	seed := make([]byte, ed25519.SeedSize)
	if _, err := rand.Read(seed); err != nil {
		panic(err)
	}
	return base64.RawURLEncoding.EncodeToString(seed)
}

// Identity returns the private key stored in m.Key and the hub ID it
// gives. The error never shows the key.
func (m *Mesh) Identity() (ed25519.PrivateKey, string, error) {
	if m == nil || strings.TrimSpace(m.Key) == "" {
		return nil, "", errors.New("mesh: this hub has no key yet")
	}
	// Strict: a key with stray bits in its last character is not the one
	// benchhub wrote.
	seed, err := base64.RawURLEncoding.Strict().DecodeString(strings.TrimSpace(m.Key))
	if err != nil || len(seed) != ed25519.SeedSize {
		return nil, "", errBadKey
	}
	priv := ed25519.NewKeyFromSeed(seed)
	return priv, HubIDOf(priv.Public().(ed25519.PublicKey)), nil
}

// HubIDOf returns the hub ID of a public key: the first 16 bytes of its
// SHA-256, as 32 lower-case hex digits.
func HubIDOf(pub ed25519.PublicKey) string {
	sum := sha256.Sum256(pub)
	return hex.EncodeToString(sum[:16])
}

// ParseHubID reads a hub ID as a person writes it: dashes, spaces and
// upper case are accepted. It returns the 32 lower-case hex digits.
func ParseHubID(s string) (string, error) {
	t := strings.ToLower(idSeparators.Replace(s))
	if !hubID.MatchString(t) {
		return "", fmt.Errorf("hub ID %s: want 32 hex digits, which may be grouped with dashes", shownID(s))
	}
	return t, nil
}

// idSeparators are what a person may put between the digits of a hub ID.
var idSeparators = strings.NewReplacer("-", "", " ", "", "\t", "", "\r", "", "\n", "")

// shownID is pasted text that should have been a hub ID, as an error may
// show it: quoted when it looks like one (hex digits and separators), so
// a typo can be found, and otherwise only its length. Anything else may
// be a key pasted into the wrong field.
func shownID(s string) string {
	t := idSeparators.Replace(s)
	hex := t != ""
	for _, r := range t {
		if !(r >= '0' && r <= '9' || r >= 'a' && r <= 'f' || r >= 'A' && r <= 'F') {
			hex = false
			break
		}
	}
	if hex {
		return fmt.Sprintf("%q", clip(s))
	}
	return fmt.Sprintf("(%d characters)", len([]rune(s)))
}

// clip keeps an error message about pasted text short.
func clip(s string) string {
	if r := []rune(s); len(r) > 48 {
		return string(r[:48]) + "..."
	}
	return s
}

// FormatHubID groups a hub ID in fours for display: 3f9c-0e12-... . Any
// other string is returned as it is.
func FormatHubID(id string) string {
	if !hubID.MatchString(id) {
		return id
	}
	parts := make([]string, 0, 8)
	for i := 0; i < len(id); i += 4 {
		parts = append(parts, id[i:i+4])
	}
	return strings.Join(parts, "-")
}

// ShortHubID is the part of a hub ID that people compare: its first 8
// digits.
func ShortHubID(id string) string {
	if len(id) > 8 {
		return id[:8]
	}
	return id
}

// DefaultHubName derives a hub name from a host name: lower-cased, cut at
// the first dot, anything outside a-z, 0-9 and "-" turned into "-", runs
// of "-" collapsed, at most 32 characters and no "-" at either end. A
// host name with nothing usable gives "hub".
func DefaultHubName(host string) string {
	host = strings.ToLower(host)
	if i := strings.IndexByte(host, '.'); i >= 0 {
		host = host[:i]
	}
	var b strings.Builder
	for _, r := range host {
		if r >= 'a' && r <= 'z' || r >= '0' && r <= '9' {
			b.WriteRune(r)
		} else {
			b.WriteByte('-')
		}
	}
	name := collapseDashes(b.String())
	name = strings.Trim(name, "-")
	if len(name) > 32 {
		name = strings.TrimRight(name[:32], "-")
	}
	if name == "" {
		return "hub"
	}
	return name
}

func collapseDashes(s string) string {
	for strings.Contains(s, "--") {
		s = strings.ReplaceAll(s, "--", "-")
	}
	return s
}

// EnsureMeshIdentity makes sure the mesh section exists and has a key and
// a name, and that Mesh.ID is the ID the key gives. It reports whether it
// changed anything, so that the caller saves the file. It is called by
// LoadOrCreate and by the commands that edit the file, never by Load: a
// read must not invent a key that nothing saves.
func (c *Config) EnsureMeshIdentity() bool {
	changed := false
	if c.Mesh == nil {
		c.Mesh = &Mesh{}
		changed = true
	}
	m := c.Mesh
	if strings.TrimSpace(m.Key) == "" {
		m.Key = NewMeshKey()
		changed = true
	}
	if strings.TrimSpace(m.Name) == "" {
		host, _ := Hostname()
		m.Name = DefaultHubName(host)
		changed = true
	}
	if m.syncID() {
		changed = true
	}
	return changed
}

// syncID sets m.ID to the ID m.Key gives, and reports a change. The old
// code that needs an ID whenever a name is set then already uses the
// final one. A missing or bad key leaves ID alone.
func (m *Mesh) syncID() bool {
	_, id, err := m.Identity()
	if err != nil || m.ID == id {
		return false
	}
	m.ID = id
	return true
}

// LinkByID returns the link to the hub with this ID, given in any of the
// spellings ParseHubID accepts.
func (m *Mesh) LinkByID(id string) (*Link, bool) {
	if m == nil {
		return nil, false
	}
	if p, err := ParseHubID(id); err == nil {
		id = p
	}
	for i := range m.Links {
		if m.Links[i].ID != "" && m.Links[i].ID == id {
			return &m.Links[i], true
		}
	}
	return nil, false
}

// FindLink returns the link a person means by nameOrID. An ID wins over a
// name; a name several links present is an error, so that nothing is
// changed on a guess.
func (m *Mesh) FindLink(nameOrID string) (*Link, error) {
	if l, ok := m.LinkByID(nameOrID); ok {
		return l, nil
	}
	if m != nil {
		var found *Link
		for i := range m.Links {
			if m.Links[i].Name == nameOrID && nameOrID != "" {
				if found != nil {
					return nil, fmt.Errorf("more than one link is named %q; use the hub ID", nameOrID)
				}
				found = &m.Links[i]
			}
		}
		if found != nil {
			return found, nil
		}
	}
	shown := shownID(nameOrID)
	if CheckHubName(nameOrID) == nil {
		shown = fmt.Sprintf("%q", nameOrID)
	}
	return nil, fmt.Errorf("%w: %s is neither a linked hub's name nor its ID", ErrNoLink, shown)
}

// DiscoveryOn reports whether this hub announces itself on the LAN and
// listens for others. It is on unless the config turns it off.
func (m *Mesh) DiscoveryOn() bool {
	return m == nil || m.Discovery == nil || *m.Discovery
}
