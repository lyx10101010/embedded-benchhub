// Package config loads benchhub's YAML configuration and creates a starter
// file with fresh access tokens.
package config

import (
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strings"

	"gopkg.in/yaml.v3"
)

// DefaultListen is used when the configuration does not set listen. It only
// accepts local connections; set listen to a LAN address to share the bench.
const DefaultListen = "127.0.0.1:7300"

// Config is the whole configuration file.
type Config struct {
	// Listen is the HTTP address, for example "0.0.0.0:7300".
	Listen string `yaml:"listen"`
	// LogDir holds session logs. Relative paths are resolved against the
	// directory of the configuration file.
	LogDir string `yaml:"log_dir"`
	// Tokens grant access. Every request must carry one as a bearer token.
	Tokens []Token `yaml:"tokens"`
	// Targets are the boards on this bench.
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
	Name        string    `yaml:"name"`
	Description string    `yaml:"description"`
	Consoles    []Console `yaml:"consoles"`
}

// Console is one console resource of a target.
type Console struct {
	Name string `yaml:"name"`
	// Driver selects the implementation; only "serial" exists today.
	Driver   string `yaml:"driver"`
	Port     string `yaml:"port"`
	Baud     int    `yaml:"baud"`
	DataBits int    `yaml:"data_bits"`
	Parity   string `yaml:"parity"`
	StopBits string `yaml:"stop_bits"`
	// Newline is what exec sends after a command, with C-style escapes
	// (default "\r").
	Newline string `yaml:"newline"`
	// Prompt is the default prompt regexp for exec.
	Prompt string `yaml:"prompt"`
	// BufferSize is the ring size in bytes (default 4 MiB).
	BufferSize int `yaml:"buffer_size"`
}

// Load reads and validates a configuration file.
func Load(path string) (*Config, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	var c Config
	dec := yaml.NewDecoder(strings.NewReader(string(data)))
	dec.KnownFields(true)
	if err := dec.Decode(&c); err != nil {
		return nil, fmt.Errorf("%s: %w", path, err)
	}
	c.Path = path
	if err := c.normalize(); err != nil {
		return nil, fmt.Errorf("%s: %w", path, err)
	}
	return &c, nil
}

func (c *Config) normalize() error {
	if c.Listen == "" {
		c.Listen = DefaultListen
	}
	if c.LogDir == "" {
		c.LogDir = "logs"
	}
	if !filepath.IsAbs(c.LogDir) && c.Path != "" {
		c.LogDir = filepath.Join(filepath.Dir(c.Path), c.LogDir)
	}
	if len(c.Tokens) == 0 {
		return errors.New("no tokens configured; run `benchhub init` to create some")
	}
	seen := map[string]bool{}
	secrets := map[string]bool{}
	for i, t := range c.Tokens {
		if t.Name == "" {
			return fmt.Errorf("tokens[%d]: name is required", i)
		}
		if seen["token:"+t.Name] {
			return fmt.Errorf("duplicate token name %q", t.Name)
		}
		seen["token:"+t.Name] = true
		switch t.Role {
		case "human", "agent", "viewer":
		default:
			return fmt.Errorf("token %q: role must be human, agent or viewer", t.Name)
		}
		if len(t.Secret) < 16 {
			return fmt.Errorf("token %q: secret must be at least 16 characters", t.Name)
		}
		if secrets[t.Secret] {
			return fmt.Errorf("token %q reuses another token's secret", t.Name)
		}
		secrets[t.Secret] = true
	}
	if len(c.Targets) == 0 {
		return errors.New("no targets configured")
	}
	for i := range c.Targets {
		t := &c.Targets[i]
		if t.Name == "" {
			return fmt.Errorf("targets[%d]: name is required", i)
		}
		if seen["target:"+t.Name] {
			return fmt.Errorf("duplicate target name %q", t.Name)
		}
		seen["target:"+t.Name] = true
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
				con.Driver = "serial"
			}
			if con.Driver != "serial" {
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

// Starter returns the text of a new configuration file with fresh tokens and
// one example target on the given serial port.
func Starter(port string) string {
	if port == "" {
		port = "COM3"
	}
	return fmt.Sprintf(`# benchhub configuration.
#
# Keep this file private: the secrets below give full control of your boards.

# Address to listen on. 127.0.0.1 accepts local connections only; use
# 0.0.0.0:7300 (and allow the port in your firewall) to share the bench on
# your LAN. Never expose benchhub to the internet.
listen: 127.0.0.1:7300

# Session logs, relative to this file.
log_dir: logs

# Each client presents one of these secrets as "Authorization: Bearer <secret>".
#   human  - the browser; can always take control, even from an agent
#   agent  - an AI agent; must acquire control and loses it when a human takes it
#   viewer - watch only
tokens:
  - name: me
    role: human
    secret: %s
  - name: agent
    role: agent
    secret: %s
  - name: viewer
    role: viewer
    secret: %s

targets:
  - name: board-01
    description: My first board
    consoles:
      - name: uart0
        driver: serial
        port: %s          # run "benchhub ports" to list ports
        baud: 115200
        # Prompt used by console_exec to tell when a command has finished.
        prompt: '(?m)^\S*[#$>] $'
`, NewSecret(), NewSecret(), NewSecret(), port)
}

// WriteStarter creates path with a starter configuration. It refuses to
// overwrite an existing file.
func WriteStarter(path, port string) error {
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return err
	}
	f, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
	if err != nil {
		return err
	}
	if _, err := f.WriteString(Starter(port)); err != nil {
		_ = f.Close()
		return err
	}
	return f.Close()
}
