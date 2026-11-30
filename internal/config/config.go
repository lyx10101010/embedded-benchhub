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
	"net"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"time"

	"golang.org/x/crypto/ssh"
	"gopkg.in/yaml.v3"
)

// DefaultListen accepts connections from the LAN. Every request that does
// not come from the machine itself must carry an access token.
const DefaultListen = "0.0.0.0:7300"

// DefaultSSHPort is the SSH server's port when it is turned on without
// one. The SSH server is off until it is turned on.
const DefaultSSHPort = 7322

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
	// <device>@<bench-pc>"), for example "0.0.0.0:7322". Empty or "off"
	// keeps the SSH server off, the default.
	SSHListen string `yaml:"ssh_listen,omitempty"`
	// SSHAuthorizedKeys are public keys, one authorized_keys line each
	// ("ssh-ed25519 AAAA... alice@laptop"). Their owners log in over SSH
	// without a token and have the share link's rights.
	SSHAuthorizedKeys []string `yaml:"ssh_authorized_keys,omitempty"`
	// SSHHostKey is the server's private host key file, created on first
	// start; relative paths are resolved against the configuration file.
	SSHHostKey string `yaml:"ssh_host_key,omitempty"`
	// MCPToolsOff names the groups of MCP tools that agents are not
	// offered: line, transfer, probe, power, log. Groups for hardware the
	// bench does not have are left out anyway.
	MCPToolsOff []string `yaml:"mcp_tools_off,omitempty"`
	// MCPToolsOn names the groups that are off unless listed here: flash
	// (programming and erasing a chip).
	MCPToolsOn []string `yaml:"mcp_tools_on,omitempty"`
	// UpdateCheck is "off" to stop benchhub from asking GitHub once a day
	// whether a newer release exists. Empty means on. benchhub never
	// installs a release on its own.
	UpdateCheck string `yaml:"update_check,omitempty"`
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
	// Probe is a debug probe attached to the board, if any.
	Probe *Probe `yaml:"probe,omitempty" json:"probe,omitempty"`
	// Power is a switch in the board's supply line, if any.
	Power *Power `yaml:"power,omitempty" json:"power,omitempty"`
	// BLE names the board as a Bluetooth LE peripheral, if it is one.
	BLE *BLE `yaml:"ble,omitempty" json:"ble,omitempty"`
}

// BLE says which advertising Bluetooth LE device is the board. Only that
// device can be connected to: the bench hears many that are not its own.
// At least one of Name and Address is needed; with both, the address
// decides.
type BLE struct {
	// Name is the name the board advertises.
	Name string `yaml:"name,omitempty" json:"name,omitempty"`
	// Address is the board's Bluetooth address, like C0:11:22:33:44:55.
	// A board that changes its address is found by name instead.
	Address string `yaml:"address,omitempty" json:"address,omitempty"`
}

var bleAddress = regexp.MustCompile(`^([0-9A-F]{2}:){5}[0-9A-F]{2}$`)

// normalizeBLE validates t's Bluetooth settings.
func normalizeBLE(t *Target) error {
	b := t.BLE
	b.Name = strings.TrimSpace(b.Name)
	b.Address = strings.ToUpper(strings.ReplaceAll(strings.TrimSpace(b.Address), "-", ":"))
	if b.Name == "" && b.Address == "" {
		return fmt.Errorf("target %q: Bluetooth needs the name the board advertises or its address", t.Name)
	}
	if b.Address != "" && !bleAddress.MatchString(b.Address) {
		return fmt.Errorf("target %q: bad Bluetooth address %q: use the form C0:11:22:33:44:55", t.Name, b.Address)
	}
	// An advertised name fits in one packet.
	if len(b.Name) > 248 {
		return fmt.Errorf("target %q: the Bluetooth name is too long", t.Name)
	}
	return nil
}

// Power is a relay that switches the board's power supply.
type Power struct {
	// Driver is lcus (an LCUS serial relay board) or hid (a USB HID relay
	// board).
	Driver string `yaml:"driver" json:"driver"`
	// Port is the serial port of an LCUS board.
	Port string `yaml:"port,omitempty" json:"port,omitempty"`
	// Serial is the five-character name of a HID board, needed when
	// several are plugged in.
	Serial string `yaml:"serial,omitempty" json:"serial,omitempty"`
	// Channel is the relay on the board, starting at 1 (default 1).
	Channel int `yaml:"channel,omitempty" json:"channel,omitempty"`
	// Contact is the relay contact the supply runs through: nc (normally
	// closed, the default: the board has power while the relay is
	// released, so it stays on when benchhub is not running) or no
	// (normally open).
	Contact string `yaml:"contact,omitempty" json:"contact,omitempty"`
	// CycleMS is how long a power cycle keeps the board off (default
	// 2000).
	CycleMS int `yaml:"cycle_ms,omitempty" json:"cycle_ms,omitempty"`
}

// Power drivers and contacts.
const (
	PowerLCUS = "lcus"
	PowerHID  = "hid"

	ContactNC = "nc"
	ContactNO = "no"

	// DefaultCycleMS and MaxCycleMS bound the off time of a power cycle.
	DefaultCycleMS = 2000
	MaxCycleMS     = 60000
	// MaxRelayChannel is the largest relay board supported.
	MaxRelayChannel = 8
)

// Probe is a debug probe: a SEGGER J-Link driven by SEGGER's software, or
// any probe OpenOCD has an interface script for.
type Probe struct {
	// Driver is jlink (the default) or openocd.
	Driver string `yaml:"driver" json:"driver"`
	// Adapter and Target are OpenOCD's scripts for the probe and the chip,
	// for example "interface/stlink.cfg" and "target/stm32f4x.cfg". A
	// board script as Target ("board/esp32c3-builtin.cfg") names both;
	// Adapter is then empty.
	Adapter string `yaml:"adapter,omitempty" json:"adapter,omitempty"`
	Target  string `yaml:"target,omitempty" json:"target,omitempty"`
	// OpenOCD is the OpenOCD program or its folder; empty searches PATH.
	// ESP32 chips need Espressif's build.
	OpenOCD string `yaml:"openocd,omitempty" json:"openocd,omitempty"`
	// Commands are extra OpenOCD commands, run before "init".
	Commands []string `yaml:"commands,omitempty" json:"commands,omitempty"`
	// Device is the J-Link device name, for example "nRF54L10_M33".
	Device string `yaml:"device" json:"device"`
	// Interface is SWD (default) or JTAG.
	Interface string `yaml:"interface,omitempty" json:"interface,omitempty"`
	// Speed is the interface speed in kHz (default 4000).
	Speed int `yaml:"speed,omitempty" json:"speed,omitempty"`
	// Serial is the probe's USB serial number, needed when several are
	// attached.
	Serial string `yaml:"serial,omitempty" json:"serial,omitempty"`
	// RTT adds the firmware's RTT channel 0 as a console named "rtt"
	// (default on).
	RTT *bool `yaml:"rtt,omitempty" json:"rtt,omitempty"`
	// RTTAddress pins the RTT control block address when the automatic
	// search fails, for example "0x20000000".
	RTTAddress string `yaml:"rtt_address,omitempty" json:"rtt_address,omitempty"`
	// ToolsDir is the J-Link software folder; empty searches the usual
	// install locations.
	ToolsDir string `yaml:"tools_dir,omitempty" json:"tools_dir,omitempty"`
	// Flasher flashes and erases the chip: "jlink" (J-Link Commander),
	// "nrfutil" (Nordic's nrfutil), or empty for nrfutil on Nordic chips
	// when it is installed and J-Link Commander otherwise.
	Flasher string `yaml:"flasher,omitempty" json:"flasher,omitempty"`
	// Nrfutil is the nrfutil program or its folder; empty searches PATH.
	Nrfutil string `yaml:"nrfutil,omitempty" json:"nrfutil,omitempty"`
	// GDBPort is the port on this machine where a person's GDB can attach
	// to the probe while the device is connected. 0 picks a free port
	// from 3331 up; -1 turns it off.
	GDBPort int `yaml:"gdb_port,omitempty" json:"gdb_port,omitempty"`
}

// Probe drivers.
const (
	ProbeJLink   = "jlink"
	ProbeOpenOCD = "openocd"
)

// IsESP tells whether the probe is for an ESP32 chip, which is flashed
// with other OpenOCD commands and has no RTT.
func (p *Probe) IsESP() bool {
	return p.Driver == ProbeOpenOCD && strings.Contains(strings.ToLower(p.Target), "esp32")
}

// Chip names the chip for people: the J-Link device name, or the OpenOCD
// target script without its folder and extension.
func (p *Probe) Chip() string {
	if p.Driver != ProbeOpenOCD {
		return p.Device
	}
	name := p.Target[strings.LastIndexAny(p.Target, `/\`)+1:]
	return strings.TrimSuffix(name, ".cfg")
}

// RTTConsole is the name of the console a probe's RTT channel becomes.
const RTTConsole = "rtt"

// RTTEnabled reports whether the probe's RTT console is on.
func (p *Probe) RTTEnabled() bool {
	if p.RTT == nil {
		return !p.IsESP()
	}
	return *p.RTT
}

// Console is one console resource of a target.
type Console struct {
	Name string `yaml:"name" json:"name"`
	// Driver selects the implementation; only "serial" exists today.
	Driver string `yaml:"driver" json:"driver"`
	Port   string `yaml:"port,omitempty" json:"port,omitempty"`
	// USBSerial is the serial number of the USB-serial adapter. When set,
	// benchhub finds the adapter by it each time it connects, and Port is
	// only the name the adapter had last.
	USBSerial string `yaml:"usb_serial,omitempty" json:"usb_serial,omitempty"`
	Baud      int    `yaml:"baud,omitempty" json:"baud,omitempty"`
	DataBits  int    `yaml:"data_bits,omitempty" json:"data_bits,omitempty"`
	Parity    string `yaml:"parity,omitempty" json:"parity,omitempty"`
	StopBits  string `yaml:"stop_bits,omitempty" json:"stop_bits,omitempty"`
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

	// RenamedFrom is the name the console had before an edit, sent by the
	// web UI when it renames a console so that its history and saved
	// passwords follow it. It is never stored.
	RenamedFrom string `yaml:"-" json:"renamed_from,omitempty"`

	// Login makes benchhub answer the login prompts of a serial console
	// by itself, for a board that asks after every reboot.
	Login *Login `yaml:"login,omitempty" json:"login,omitempty"`

	// Flash names the tool that programs the chip through this serial
	// port, for chips that are flashed over their UART.
	Flash *Flash `yaml:"flash,omitempty" json:"flash,omitempty"`
}

// FlashEsptool is Espressif's esptool, for ESP32 and ESP8266 chips.
const FlashEsptool = "esptool"

// Flash is a flashing tool that works through a console's serial port.
type Flash struct {
	// Tool is the program: "esptool".
	Tool string `yaml:"tool" json:"tool"`
	// Chip is the tool's chip name (esptool: esp32, esp32c3, esp32s3,
	// ...); empty lets the tool detect it.
	Chip string `yaml:"chip,omitempty" json:"chip,omitempty"`
	// Baud is the speed while flashing (esptool: 460800 by default). It
	// is independent of the console's own speed.
	Baud int `yaml:"baud,omitempty" json:"baud,omitempty"`
	// Program is the tool's path; empty searches PATH.
	Program string `yaml:"program,omitempty" json:"program,omitempty"`
}

// normalizeFlash validates a console's flashing tool and drops an empty
// one.
func normalizeFlash(con *Console) error {
	f := con.Flash
	if f == nil {
		return nil
	}
	f.Tool, f.Chip, f.Program = strings.ToLower(strings.TrimSpace(f.Tool)), strings.ToLower(strings.TrimSpace(f.Chip)), strings.TrimSpace(f.Program)
	if f.Tool == "" || f.Tool == "none" {
		con.Flash = nil
		return nil
	}
	if f.Tool != FlashEsptool {
		return fmt.Errorf("unknown flashing tool %q: use %s", f.Tool, FlashEsptool)
	}
	if f.Chip == "auto" {
		f.Chip = ""
	}
	if strings.ContainsAny(f.Chip, " \t/\\") {
		return fmt.Errorf("invalid chip name %q: use the tool's name for it, such as esp32c3", f.Chip)
	}
	if f.Baud < 0 || f.Baud > 4_000_000 {
		return fmt.Errorf("invalid flashing speed %d", f.Baud)
	}
	return nil
}

// Login is an automatic login on a serial console. The prompts are regular
// expressions, matched against the output since benchhub last typed,
// without escape sequences and carriage returns; end them with $ to match
// only a prompt that waits. An empty prompt turns its step off.
type Login struct {
	// WakePrompt is answered with Enter alone, for consoles that print
	// "Please press Enter to activate this console".
	WakePrompt string `yaml:"wake_prompt,omitempty" json:"wake_prompt,omitempty"`
	// UserPrompt is answered with User, for example "login: $".
	UserPrompt string `yaml:"user_prompt,omitempty" json:"user_prompt,omitempty"`
	User       string `yaml:"user,omitempty" json:"user,omitempty"`
	// PasswordPrompt is answered with Password, for example
	// "Password: $". The password may be empty: the answer is then Enter.
	PasswordPrompt string `yaml:"password_prompt,omitempty" json:"password_prompt,omitempty"`
	Password       string `yaml:"password,omitempty" json:"password,omitempty"`
	// PasswordSet tells the web UI a password is saved without revealing
	// it; sent back with an empty Password it means "keep the saved one".
	// It is never stored.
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
	if err := c.CheckAddresses(); err != nil {
		return false, err
	}
	if _, err := c.AuthorizedKeys(); err != nil {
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

// normalizeLogin validates a console's automatic login and drops an empty
// one.
func normalizeLogin(con *Console) error {
	l := con.Login
	if l == nil {
		return nil
	}
	l.User = strings.TrimSpace(l.User)
	if l.WakePrompt == "" && l.UserPrompt == "" && l.PasswordPrompt == "" {
		con.Login = nil
		return nil
	}
	for what, re := range map[string]string{"wake prompt": l.WakePrompt, "user name prompt": l.UserPrompt, "password prompt": l.PasswordPrompt} {
		r, err := regexp.Compile(re)
		if err != nil {
			return fmt.Errorf("automatic login: the %s is not a regular expression: %v", what, err)
		}
		if re != "" && r.MatchString("") {
			return fmt.Errorf("automatic login: the %s %q matches empty output, so it would fire all the time", what, re)
		}
	}
	if l.UserPrompt != "" && l.User == "" {
		return errors.New("automatic login: give the user name to answer the user name prompt with")
	}
	if l.UserPrompt == "" && l.User != "" {
		return errors.New("automatic login: give the prompt the user name answers, for example \"login: $\"")
	}
	if l.PasswordPrompt == "" && l.Password != "" {
		return errors.New("automatic login: give the prompt the password answers, for example \"Password: $\"")
	}
	return nil
}

// normalizePower fills in defaults for t's power switch and validates it.
func normalizePower(t *Target) error {
	p := t.Power
	p.Driver = strings.ToLower(strings.TrimSpace(p.Driver))
	p.Port = strings.TrimSpace(p.Port)
	p.Serial = strings.TrimSpace(p.Serial)
	switch p.Driver {
	case PowerLCUS:
		if p.Port == "" {
			return fmt.Errorf("target %q: the power relay needs its serial port", t.Name)
		}
		p.Serial = ""
		for _, c := range t.Consoles {
			if (c.Driver == "" || c.Driver == DriverSerial) && strings.EqualFold(strings.TrimSpace(c.Port), p.Port) {
				return fmt.Errorf("target %q: the power relay and console %q cannot both use %s", t.Name, c.Name, p.Port)
			}
		}
	case PowerHID:
		p.Port = ""
	default:
		return fmt.Errorf("target %q: unknown power driver %q (use lcus or hid)", t.Name, p.Driver)
	}
	if p.Channel == 0 {
		p.Channel = 1
	}
	if p.Channel < 1 || p.Channel > MaxRelayChannel {
		return fmt.Errorf("target %q: relay %d: use 1 to %d", t.Name, p.Channel, MaxRelayChannel)
	}
	switch strings.ToLower(strings.TrimSpace(p.Contact)) {
	case "", ContactNC:
		p.Contact = ContactNC
	case ContactNO:
		p.Contact = ContactNO
	default:
		return fmt.Errorf("target %q: the relay contact must be nc or no", t.Name)
	}
	if p.CycleMS == 0 {
		p.CycleMS = DefaultCycleMS
	}
	if p.CycleMS < 100 || p.CycleMS > MaxCycleMS {
		return fmt.Errorf("target %q: the power cycle time must be 100 to %d ms", t.Name, MaxCycleMS)
	}
	return nil
}

var targetName = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._-]{0,63}$`)

// NormalizeTarget fills in defaults for t and validates it. The web UI uses
// it before adding or updating a device.
func NormalizeTarget(t *Target) error {
	t.Name = strings.TrimSpace(t.Name)
	if !targetName.MatchString(t.Name) {
		return fmt.Errorf("name %q: use 1-64 letters, digits, '.', '_' or '-', starting with a letter or digit", t.Name)
	}
	if len(t.Consoles) == 0 && t.Probe == nil {
		return fmt.Errorf("target %q has no consoles", t.Name)
	}
	names := map[string]bool{}
	if t.Probe != nil {
		p := t.Probe
		if p.Driver == "" {
			p.Driver = ProbeJLink
		}
		p.Driver = strings.ToLower(strings.TrimSpace(p.Driver))
		p.Device = strings.TrimSpace(p.Device)
		p.Serial = strings.TrimSpace(p.Serial)
		p.ToolsDir = strings.TrimSpace(p.ToolsDir)
		p.Adapter, p.Target, p.OpenOCD = strings.TrimSpace(p.Adapter), strings.TrimSpace(p.Target), strings.TrimSpace(p.OpenOCD)
		switch p.Driver {
		case ProbeJLink:
			if p.Device == "" {
				return fmt.Errorf("target %q: the J-Link device name is required, for example nRF54L10_M33", t.Name)
			}
			switch strings.ToUpper(p.Interface) {
			case "", "SWD":
				p.Interface = "SWD"
			case "JTAG":
				p.Interface = "JTAG"
			default:
				return fmt.Errorf("target %q: interface must be SWD or JTAG", t.Name)
			}
			p.Adapter, p.Target, p.OpenOCD, p.Commands = "", "", "", nil
		case ProbeOpenOCD:
			if p.Target == "" {
				return fmt.Errorf("target %q: OpenOCD needs the chip's script, for example target/stm32f4x.cfg", t.Name)
			}
			var cmds []string
			for _, c := range p.Commands {
				if strings.ContainsAny(c, "\r\n") {
					return fmt.Errorf("target %q: an OpenOCD command contains a line break", t.Name)
				}
				if c = strings.TrimSpace(c); c != "" {
					cmds = append(cmds, c)
				}
			}
			p.Commands = cmds
			// These are the J-Link driver's.
			p.Device, p.Interface, p.ToolsDir, p.Flasher, p.Nrfutil = "", "", "", "", ""
		default:
			return fmt.Errorf("target %q: unknown probe driver %q (use jlink or openocd)", t.Name, p.Driver)
		}
		if p.Speed < 0 || p.Speed > 100000 {
			return fmt.Errorf("target %q: invalid speed %d kHz", t.Name, p.Speed)
		}
		p.Flasher = strings.ToLower(strings.TrimSpace(p.Flasher))
		switch p.Flasher {
		case "auto":
			p.Flasher = ""
		case "", "jlink", "nrfutil":
		default:
			return fmt.Errorf("target %q: flasher must be jlink or nrfutil", t.Name)
		}
		p.Nrfutil = strings.TrimSpace(p.Nrfutil)
		if p.GDBPort < -1 || p.GDBPort > 65535 || (p.GDBPort > 0 && p.GDBPort < 1024) {
			return fmt.Errorf("target %q: the GDB port must be 1024 to 65535, 0 for a free one, or -1 for none", t.Name)
		}
		if p.RTTAddress != "" {
			if _, err := strconv.ParseUint(p.RTTAddress, 0, 64); err != nil {
				return fmt.Errorf("target %q: RTT address %q is not a number", t.Name, p.RTTAddress)
			}
		}
		if p.RTTEnabled() {
			names[RTTConsole] = true
		}
	}
	if t.Power != nil {
		if err := normalizePower(t); err != nil {
			return err
		}
	}
	if t.BLE != nil {
		if err := normalizeBLE(t); err != nil {
			return err
		}
	}
	serialPorts := map[string]string{}
	for j := range t.Consoles {
		con := &t.Consoles[j]
		if con.Name == "" {
			con.Name = fmt.Sprintf("console%d", j)
		}
		if names[con.Name] {
			if con.Name == RTTConsole && t.Probe != nil {
				return fmt.Errorf("target %q: the console name %q is taken by the probe's RTT console", t.Name, con.Name)
			}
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
			con.USBSerial = strings.TrimSpace(con.USBSerial)
			if con.Port == "" && con.USBSerial == "" {
				return fmt.Errorf("target %q console %q: port is required", t.Name, con.Name)
			}
			if con.Baud < 0 || con.Baud > 20_000_000 {
				return fmt.Errorf("target %q console %q: invalid baud rate %d", t.Name, con.Name, con.Baud)
			}
			if con.Port != "" {
				if other, taken := serialPorts[strings.ToLower(con.Port)]; taken {
					return fmt.Errorf("target %q: consoles %q and %q both use %s; a serial port serves one console", t.Name, other, con.Name, con.Port)
				}
				serialPorts[strings.ToLower(con.Port)] = con.Name
			}
			if err := normalizeLogin(con); err != nil {
				return fmt.Errorf("target %q console %q: %w", t.Name, con.Name, err)
			}
			if err := normalizeFlash(con); err != nil {
				return fmt.Errorf("target %q console %q: %w", t.Name, con.Name, err)
			}
		case DriverSSH:
			if con.Flash != nil {
				return fmt.Errorf("target %q console %q: a flashing tool needs a serial console", t.Name, con.Name)
			}
			if con.Login != nil {
				return fmt.Errorf("target %q console %q: automatic login is for serial consoles; an SSH console logs in with its user and password", t.Name, con.Name)
			}
			con.Address = strings.TrimSpace(con.Address)
			con.User = strings.TrimSpace(con.User)
			con.KeyFile = strings.TrimSpace(con.KeyFile)
			if con.Address == "" || con.User == "" {
				return fmt.Errorf("target %q console %q: SSH needs an address and a user", t.Name, con.Name)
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

// DailyUpdateCheck reports whether benchhub asks GitHub once a day for a
// newer release.
func (c *Config) DailyUpdateCheck() bool {
	switch strings.ToLower(strings.TrimSpace(c.UpdateCheck)) {
	case "off", "never", "no", "false", "0":
		return false
	}
	return true
}

// SSHAddress returns the SSH listen address, or "" when SSH is off.
func (c *Config) SSHAddress() string {
	switch strings.TrimSpace(c.SSHListen) {
	case "", "off", "none", "0":
		return ""
	}
	return c.SSHListen
}

// SSHPort returns the SSH server's port, or DefaultSSHPort when it is off.
func (c *Config) SSHPort() int {
	if p, err := portOf("ssh_listen", c.SSHAddress()); err == nil && c.SSHAddress() != "" {
		return p
	}
	return DefaultSSHPort
}

// AuthorizedKey is a public key that may log in over SSH.
type AuthorizedKey struct {
	Key ssh.PublicKey
	// Name is the key's comment, or its fingerprint when it has none.
	Name string
}

// AuthorizedKeys parses SSHAuthorizedKeys.
func (c *Config) AuthorizedKeys() ([]AuthorizedKey, error) {
	var out []AuthorizedKey
	for i, line := range c.SSHAuthorizedKeys {
		key, comment, _, _, err := ssh.ParseAuthorizedKey([]byte(line))
		if err != nil {
			return nil, fmt.Errorf("ssh_authorized_keys: key %d is not an OpenSSH public key (paste the content of a .pub file, such as id_ed25519.pub)", i+1)
		}
		name := strings.Join(strings.Fields(comment), "_")
		if name == "" {
			name = ssh.FingerprintSHA256(key)[:15]
		}
		out = append(out, AuthorizedKey{Key: key, Name: name})
	}
	return out, nil
}

// CheckAddresses validates the web and SSH listen addresses.
func (c *Config) CheckAddresses() error {
	web, err := portOf("listen", c.Listen)
	if err != nil {
		return err
	}
	if addr := c.SSHAddress(); addr != "" {
		ssh, err := portOf("ssh_listen", addr)
		if err != nil {
			return err
		}
		if ssh != 0 && ssh == web {
			return fmt.Errorf("ssh_listen: port %d is already the web port; choose another", ssh)
		}
	}
	return nil
}

// portOf returns the port of a host:port address. Port 0 picks a free port.
func portOf(key, addr string) (int, error) {
	if _, p, err := net.SplitHostPort(addr); err == nil {
		if n, err := strconv.Atoi(p); err == nil && n >= 0 && n <= 65535 {
			return n, nil
		}
	}
	return 0, fmt.Errorf("%s %q: use host:port, for example 0.0.0.0:7300", key, addr)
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

// ResolvedUploadDir returns the folder for uploaded firmware: "uploads"
// next to the configuration file.
func (c *Config) ResolvedUploadDir() string {
	if c.Path == "" {
		return "uploads"
	}
	return filepath.Join(filepath.Dir(c.Path), "uploads")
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
	out.SSHAuthorizedKeys = append([]string(nil), c.SSHAuthorizedKeys...)
	out.Targets = make([]Target, len(c.Targets))
	for i, t := range c.Targets {
		t.Consoles = append([]Console(nil), t.Consoles...)
		if t.Probe != nil {
			p := *t.Probe
			if p.RTT != nil {
				v := *p.RTT
				p.RTT = &v
			}
			t.Probe = &p
		}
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
