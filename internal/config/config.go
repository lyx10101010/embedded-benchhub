// Package config loads, creates and saves benchhub's YAML configuration.
//
// A missing configuration is not an error: LoadOrCreate writes a default one
// with fresh access tokens and no devices, so the program works the first
// time it is started. Devices and settings changed in the web UI are written
// back with Save.
package config

import (
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"time"

	"gopkg.in/yaml.v3"
)

// DefaultListen accepts connections from the LAN. Every request that does
// not come from the machine itself must carry an access token.
const DefaultListen = "0.0.0.0:7300"

// DefaultSSHListen is where the SSH server listens unless configured.
const DefaultSSHListen = "0.0.0.0:7322"

// DefaultIdleRelease is how long a human may hold control without typing
// before it is released for agents.
const DefaultIdleRelease = 10 * time.Minute

// Token roles.
const (
	RoleHuman  = "human"
	RoleAgent  = "agent"
	RoleViewer = "viewer"
)

// Config is the whole configuration file.
type Config struct {
	// Listen is the HTTP address, for example "0.0.0.0:7300".
	Listen string `yaml:"listen"`
	// LogDir holds session logs. Relative paths are resolved against the
	// directory of the configuration file.
	LogDir string `yaml:"log_dir"`
	// IdleRelease releases a human's control after this long without
	// activity, for example "10m". "0" turns it off; empty means the default.
	IdleRelease string `yaml:"idle_release,omitempty"`
	// SSHListen is where people's own terminals connect ("ssh -p 7322
	// <device>@<bench-pc>"). Empty means DefaultSSHListen; "off" disables it.
	SSHListen string `yaml:"ssh_listen,omitempty"`
	// SSHHostKey is the server's private host key file, created on first
	// start; relative paths are resolved against the configuration file.
	SSHHostKey string `yaml:"ssh_host_key,omitempty"`
	// Tokens grant access to everyone except the local administrator.
	Tokens []Token `yaml:"tokens"`
	// Targets are the boards (devices) on this bench.
	Targets []Target `yaml:"targets"`

	// Path is the file the configuration was loaded from.
	Path string `yaml:"-"`
}

// Token is one access credential.
type Token struct {
	Name string `yaml:"name"`
	// Role is human, agent or viewer.
	Role   string `yaml:"role"`
	Secret string `yaml:"secret"`
}

// Target is one board.
type Target struct {
	Name        string    `yaml:"name" json:"name"`
	Description string    `yaml:"description,omitempty" json:"description,omitempty"`
	Consoles    []Console `yaml:"consoles" json:"consoles"`
}

// Console is one console resource of a target.
type Console struct {
	Name string `yaml:"name" json:"name"`
	// Driver selects the implementation; only "serial" exists today.
	Driver   string `yaml:"driver" json:"driver"`
	Port     string `yaml:"port,omitempty" json:"port,omitempty"`
	Baud     int    `yaml:"baud,omitempty" json:"baud,omitempty"`
	DataBits int    `yaml:"data_bits,omitempty" json:"data_bits,omitempty"`
	Parity   string `yaml:"parity,omitempty" json:"parity,omitempty"`
	StopBits string `yaml:"stop_bits,omitempty" json:"stop_bits,omitempty"`
	// Newline is what exec sends after a command, with C-style escapes
	// (default "\r").
	Newline string `yaml:"newline,omitempty" json:"newline,omitempty"`
	// Prompt is the default prompt regexp for exec.
	Prompt string `yaml:"prompt,omitempty" json:"prompt,omitempty"`
	// BufferSize is the ring size in bytes (default 4 MiB).
	BufferSize int `yaml:"buffer_size,omitempty" json:"buffer_size,omitempty"`

	// SSH consoles (driver "ssh"): a shell on the board over the network.
	// Address is host or host:port.
	Address  string `yaml:"address,omitempty" json:"address,omitempty"`
	User     string `yaml:"user,omitempty" json:"user,omitempty"`
	Password string `yaml:"password,omitempty" json:"password,omitempty"`
	// KeyFile is a private key file on the bench machine.
	KeyFile string `yaml:"key_file,omitempty" json:"key_file,omitempty"`
	// HostKey pins the board's SSH key ("SHA256:..."). benchhub fills it in
	// on the first connection; clear it after reinstalling the board.
	HostKey string `yaml:"host_key,omitempty" json:"host_key,omitempty"`
	// PasswordSet tells the web UI a password is saved without revealing
	// it. It is never stored.
	PasswordSet bool `yaml:"-" json:"password_set,omitempty"`
}

// Console drivers.
const (
	DriverSerial = "serial"
	DriverSSH    = "ssh"
)

// Load reads and validates a configuration file without changing it.
func Load(path string) (*Config, error) {
	c, _, err := parse(path)
	return c, err
}

// parse reads path and normalizes it. changed reports defaults that were
// filled in and should be saved.
func parse(path string) (c *Config, changed bool, err error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, false, err
	}
	c = &Config{}
	dec := yaml.NewDecoder(strings.NewReader(string(data)))
	dec.KnownFields(true)
	if err := dec.Decode(c); err != nil && !errors.Is(err, io.EOF) {
		return nil, false, fmt.Errorf("%s: %w", path, err)
	}
	c.Path = path
	changed, err = c.normalize()
	if err != nil {
		return nil, false, fmt.Errorf("%s: %w", path, err)
	}
	return c, changed, nil
}

// LoadOrCreate loads path, or creates it with defaults when it does not
// exist. It also saves the file when defaults had to be filled in (for
// example missing tokens). created reports whether the file was new.
func LoadOrCreate(path string) (cfg *Config, created bool, err error) {
	if _, statErr := os.Stat(path); errors.Is(statErr, os.ErrNotExist) {
		c := Default()
		c.Path = path
		if err := c.Save(); err != nil {
			return nil, false, err
		}
		return c, true, nil
	}
	c, changed, err := parse(path)
	if err != nil {
		return nil, false, err
	}
	if changed {
		if err := c.Save(); err != nil {
			return nil, false, err
		}
	}
	return c, false, nil
}

// Default returns a configuration with fresh tokens and no devices.
func Default() *Config {
	c := &Config{Listen: DefaultListen, LogDir: "logs"}
	c.ensureTokens()
	return c
}

// ensureTokens adds a token for every role that has none. It reports whether
// anything was added.
func (c *Config) ensureTokens() bool {
	have := map[string]bool{}
	for _, t := range c.Tokens {
		have[t.Role] = true
	}
	added := false
	for _, role := range []string{RoleHuman, RoleAgent, RoleViewer} {
		if have[role] {
			continue
		}
		name := map[string]string{RoleHuman: "share", RoleAgent: "agent", RoleViewer: "viewer"}[role]
		for c.tokenNamed(name) {
			name += "-1"
		}
		c.Tokens = append(c.Tokens, Token{Name: name, Role: role, Secret: NewSecret()})
		added = true
	}
	return added
}

func (c *Config) tokenNamed(name string) bool {
	for _, t := range c.Tokens {
		if t.Name == name {
			return true
		}
	}
	return false
}

// normalize fills in defaults and validates. It reports whether defaults
// were added that should be saved.
func (c *Config) normalize() (bool, error) {
	if c.Listen == "" {
		c.Listen = DefaultListen
	}
	if c.LogDir == "" {
		c.LogDir = "logs"
	}
	if _, err := c.IdleReleaseDuration(); err != nil {
		return false, err
	}
	changed := c.ensureTokens()
	seen := map[string]bool{}
	secrets := map[string]bool{}
	for i, t := range c.Tokens {
		if t.Name == "" {
			return false, fmt.Errorf("tokens[%d]: name is required", i)
		}
		if seen[t.Name] {
			return false, fmt.Errorf("duplicate token name %q", t.Name)
		}
		seen[t.Name] = true
		switch t.Role {
		case RoleHuman, RoleAgent, RoleViewer:
		default:
			return false, fmt.Errorf("token %q: role must be human, agent or viewer", t.Name)
		}
		if len(t.Secret) < 16 {
			return false, fmt.Errorf("token %q: secret must be at least 16 characters", t.Name)
		}
		if secrets[t.Secret] {
			return false, fmt.Errorf("token %q reuses another token's secret", t.Name)
		}
		secrets[t.Secret] = true
	}
	names := map[string]bool{}
	for i := range c.Targets {
		if err := NormalizeTarget(&c.Targets[i]); err != nil {
			return false, fmt.Errorf("targets[%d]: %w", i, err)
		}
		if names[c.Targets[i].Name] {
			return false, fmt.Errorf("duplicate target name %q", c.Targets[i].Name)
		}
		names[c.Targets[i].Name] = true
	}
	return changed, nil
}

var targetName = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._-]{0,63}$`)

// NormalizeTarget fills in defaults for t and validates it. The web UI uses
// it before adding or updating a device.
func NormalizeTarget(t *Target) error {
	t.Name = strings.TrimSpace(t.Name)
	if !targetName.MatchString(t.Name) {
		return fmt.Errorf("name %q: use 1-64 letters, digits, '.', '_' or '-', starting with a letter or digit", t.Name)
	}
	if len(t.Consoles) == 0 {
		return fmt.Errorf("target %q has no consoles", t.Name)
	}
	names := map[string]bool{}
	for j := range t.Consoles {
		con := &t.Consoles[j]
		if con.Name == "" {
			con.Name = fmt.Sprintf("console%d", j)
		}
		if names[con.Name] {
			return fmt.Errorf("target %q: duplicate console %q", t.Name, con.Name)
		}
		names[con.Name] = true
		if con.Driver == "" {
			con.Driver = DriverSerial
		}
		con.PasswordSet = false
		switch con.Driver {
		case DriverSerial:
			con.Port = strings.TrimSpace(con.Port)
			if con.Port == "" {
				return fmt.Errorf("target %q console %q: port is required", t.Name, con.Name)
			}
			if con.Baud < 0 || con.Baud > 20_000_000 {
				return fmt.Errorf("target %q console %q: invalid baud rate %d", t.Name, con.Name, con.Baud)
			}
		case DriverSSH:
			con.Address = strings.TrimSpace(con.Address)
			con.User = strings.TrimSpace(con.User)
			con.KeyFile = strings.TrimSpace(con.KeyFile)
			if con.Address == "" || con.User == "" {
				return fmt.Errorf("target %q console %q: SSH needs an address and a user", t.Name, con.Name)
			}
			if con.Password == "" && con.KeyFile == "" {
				return fmt.Errorf("target %q console %q: SSH needs a password or a key file", t.Name, con.Name)
			}
		default:
			return fmt.Errorf("target %q console %q: unknown driver %q", t.Name, con.Name, con.Driver)
		}
		if con.Newline == "" {
			con.Newline = `\r`
		}
		if con.Prompt != "" {
			if _, err := regexp.Compile(con.Prompt); err != nil {
				return fmt.Errorf("target %q console %q: bad prompt: %w", t.Name, con.Name, err)
			}
		}
	}
	return nil
}

// IdleReleaseDuration parses IdleRelease. Zero means "never".
func (c *Config) IdleReleaseDuration() (time.Duration, error) {
	switch strings.TrimSpace(c.IdleRelease) {
	case "":
		return DefaultIdleRelease, nil
	case "0", "off", "never":
		return 0, nil
	}
	d, err := time.ParseDuration(c.IdleRelease)
	if err != nil || d < 0 {
		return 0, fmt.Errorf("idle_release %q: use a duration such as 10m, or 0 to turn it off", c.IdleRelease)
	}
	return d, nil
}

// SSHAddress returns the SSH listen address, or "" when SSH is off.
func (c *Config) SSHAddress() string {
	switch strings.TrimSpace(c.SSHListen) {
	case "":
		return DefaultSSHListen
	case "off", "none", "0":
		return ""
	}
	return c.SSHListen
}

// ResolvedSSHHostKey returns the host key path, resolved against the
// configuration file's directory when relative.
func (c *Config) ResolvedSSHHostKey() string {
	p := c.SSHHostKey
	if p == "" {
		p = "ssh_host_ed25519_key"
	}
	if filepath.IsAbs(p) || c.Path == "" {
		return p
	}
	return filepath.Join(filepath.Dir(c.Path), p)
}

// ResolvedLogDir returns LogDir, resolved against the configuration file's
// directory when relative.
func (c *Config) ResolvedLogDir() string {
	if filepath.IsAbs(c.LogDir) || c.Path == "" {
		return c.LogDir
	}
	return filepath.Join(filepath.Dir(c.Path), c.LogDir)
}

// Secret returns the secret of the first token with the given role.
func (c *Config) Secret(role string) string {
	for _, t := range c.Tokens {
		if t.Role == role {
			return t.Secret
		}
	}
	return ""
}

// RotateSecret gives every token of role a new secret.
func (c *Config) RotateSecret(role string) error {
	found := false
	for i := range c.Tokens {
		if c.Tokens[i].Role == role {
			c.Tokens[i].Secret = NewSecret()
			found = true
		}
	}
	if !found {
		return fmt.Errorf("no %s token", role)
	}
	return nil
}

// Clone returns a deep copy, so callers can change it and save only when
// everything succeeded.
func (c *Config) Clone() *Config {
	out := *c
	out.Tokens = append([]Token(nil), c.Tokens...)
	out.Targets = make([]Target, len(c.Targets))
	for i, t := range c.Targets {
		t.Consoles = append([]Console(nil), t.Consoles...)
		out.Targets[i] = t
	}
	return &out
}

const fileHeader = `# benchhub configuration. benchhub edits this file when you change devices or
# settings in the web UI; you may also edit it by hand while benchhub is stopped.
#
# Keep it private: the secrets below give control of your boards.
#   human  - share link for people on the LAN; can always take control
#   agent  - AI agents (MCP); must acquire control, loses it to humans
#   viewer - watch only
# The browser on this machine needs no token.

`

// Save writes the configuration to Path atomically with private
// permissions.
func (c *Config) Save() error {
	if c.Path == "" {
		return errors.New("configuration has no file path")
	}
	body, err := yaml.Marshal(c)
	if err != nil {
		return err
	}
	dir := filepath.Dir(c.Path)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return err
	}
	tmp, err := os.CreateTemp(dir, ".benchhub-*.yaml")
	if err != nil {
		return err
	}
	_ = tmp.Chmod(0o600)
	if _, err := tmp.WriteString(fileHeader + string(body)); err != nil {
		_ = tmp.Close()
		_ = os.Remove(tmp.Name())
		return err
	}
	if err := tmp.Close(); err != nil {
		_ = os.Remove(tmp.Name())
		return err
	}
	if err := os.Rename(tmp.Name(), c.Path); err != nil {
		_ = os.Remove(tmp.Name())
		return err
	}
	return nil
}

// NewSecret returns a random token secret.
func NewSecret() string {
	b := make([]byte, 24)
	if _, err := rand.Read(b); err != nil {
		panic(err)
	}
	return "bh_" + hex.EncodeToString(b)
}

// WriteStarter creates path with a default configuration and, when port is
// given, one device on that serial port. It refuses to overwrite a file.
func WriteStarter(path, port string) error {
	if _, err := os.Stat(path); err == nil {
		return fmt.Errorf("%s: %w", path, os.ErrExist)
	}
	c := Default()
	c.Path = path
	if port != "" {
		c.Targets = append(c.Targets, Target{
			Name:     "board-01",
			Consoles: []Console{{Name: "uart0", Driver: "serial", Port: port, Baud: 115200, Newline: `\r`, Prompt: `\S*[#$>] $`}},
		})
	}
	return c.Save()
}
