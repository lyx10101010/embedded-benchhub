// Package app assembles a running benchhub from a configuration: consoles,
// targets, session logs, authentication and the HTTP handler. It also
// implements api.Manager, so the web UI can add, change and remove devices
// while the server runs; every change is saved to the configuration file.
package app

import (
	"context"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"reflect"
	"regexp"
	"slices"
	"sort"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"golang.org/x/crypto/ssh"

	"github.com/lyx10101010/embedded-benchhub/internal/api"
	"github.com/lyx10101010/embedded-benchhub/internal/audit"
	"github.com/lyx10101010/embedded-benchhub/internal/auth"
	"github.com/lyx10101010/embedded-benchhub/internal/bluetooth"
	"github.com/lyx10101010/embedded-benchhub/internal/config"
	"github.com/lyx10101010/embedded-benchhub/internal/crash"
	"github.com/lyx10101010/embedded-benchhub/internal/drivers/esptool"
	"github.com/lyx10101010/embedded-benchhub/internal/drivers/relay"
	"github.com/lyx10101010/embedded-benchhub/internal/drivers/serial"
	"github.com/lyx10101010/embedded-benchhub/internal/mcpserver"
	"github.com/lyx10101010/embedded-benchhub/internal/mesh"
	"github.com/lyx10101010/embedded-benchhub/internal/stream"
	"github.com/lyx10101010/embedded-benchhub/internal/target"
	"github.com/lyx10101010/embedded-benchhub/internal/uploads"
	"github.com/lyx10101010/embedded-benchhub/internal/webui"
)

// App is a configured benchhub instance.
type App struct {
	Registry *target.Registry
	Auth     *auth.Auth

	version   string
	logger    *slog.Logger
	handler   http.Handler
	page      *pageWatch
	idle      atomic.Int64                              // people's idle release in nanoseconds; 0 = never
	agentIdle atomic.Int64                              // agents' idle release in nanoseconds; 0 = never
	idleSet   chan struct{}                             // wakes the idle loop when a setting changes
	sshKeys   atomic.Pointer[map[string]auth.Principal] // public key → owner

	mu       sync.Mutex
	cfg      *config.Config
	logs     map[string]*audit.Log
	consoles map[string][]*stream.Console
	probes   map[string]*probe
	// switches are the power relays in use, by relayKey.
	switches map[string]*relay.Switch
	// editMu makes changes of one device's settings wait for each other
	// until the device runs with them. It is taken before mu.
	editMu  sync.Mutex
	runners map[string]*runner
	uploads *uploads.Store
	health  folderHealth
	ctx     context.Context // set by Start
	net     ports
	upd     *selfUpdate
	ble     *bluetooth.Hub
	bleLog  *audit.Log

	// setupCode is the code that sets the owner's first password while
	// setup is needed, else "" (setup.go). announce is where a new one is
	// printed, besides the log: stdout once AnnounceSetup was called.
	setupCode string
	announce  io.Writer
	// setupMu makes setups wait for each other, so only one wins.
	setupMu sync.Mutex

	// node is this hub's place in the mesh; it is in no mesh when its
	// name is empty.
	node *mesh.Node
	// meshEvents is the mesh activity: links, refusals, conflicts and
	// holders released by the grace. meshLog writes it to disk.
	meshEvents *target.EventLog
	meshLog    *audit.Log
}

// runner stops the consoles of one target and waits for them to let go of
// their ports, so a reconfigured device can reopen the same port at once.
type runner struct {
	cancel context.CancelFunc
	wg     sync.WaitGroup
}

func (r *runner) stop() {
	r.cancel()
	done := make(chan struct{})
	go func() { r.wg.Wait(); close(done) }()
	select {
	case <-done:
	case <-time.After(6 * time.Second):
	}
}

// listPorts lists the serial ports of this machine; tests replace it.
var listPorts = serial.List

// New builds an App. Consoles do not touch the hardware until Start.
func New(cfg *config.Config, version string, logger *slog.Logger) (*App, error) {
	if logger == nil {
		logger = slog.Default()
	}
	idle, err := cfg.IdleReleaseDuration()
	if err != nil {
		return nil, err
	}
	agentIdle, err := cfg.AgentIdleReleaseDuration()
	if err != nil {
		return nil, err
	}
	a := &App{
		version:  version,
		logger:   logger,
		cfg:      cfg,
		logs:     make(map[string]*audit.Log),
		consoles: make(map[string][]*stream.Console),
		probes:   make(map[string]*probe),
		switches: make(map[string]*relay.Switch),
		runners:  make(map[string]*runner),
		Registry: target.NewRegistry(),
		idleSet:  make(chan struct{}, 1),
		upd:      newSelfUpdate(version),
	}
	a.idle.Store(int64(idle))
	a.agentIdle.Store(int64(agentIdle))
	if err := a.setSSHKeys(cfg); err != nil {
		return nil, err
	}
	a.uploads = uploads.New(cfg.ResolvedUploadDir())
	if bleSupported {
		a.ble, a.bleLog = a.newBluetooth()
	}
	for _, tc := range cfg.Targets {
		t, err := a.build(tc, nil, nil, nil)
		if err != nil {
			a.Close()
			return nil, err
		}
		if err := a.Registry.Add(t); err != nil {
			a.Close()
			return nil, err
		}
	}
	a.Auth = auth.New(peopleOf(cfg))
	a.Auth.SetLogger(logger)
	a.mu.Lock()
	if path := a.besideConfigLocked(sessionsFile); path != "" {
		a.Auth.KeepSessionsIn(path)
	}
	a.syncSetupLocked(false)
	a.mu.Unlock()
	if a.node, err = a.newMesh(cfg); err != nil {
		a.Close()
		return nil, err
	}
	remote := meshRemote{a.node}
	fanout := api.NewFanout(remote)

	srv := &api.Server{
		Registry:     a.Registry,
		Auth:         a.Auth,
		LogFor:       a.LogFor,
		ListPorts:    func() (any, error) { return listPorts() },
		ListRelays:   func() (any, error) { return relay.ListHID() },
		Manager:      a,
		Updater:      a,
		MeshAdmin:    a,
		Uploads:      a.uploads,
		AgentsMayUse: a.agentsMayUse,
		Bluetooth:    a.ble,
		Remote:       remote,
		Fanout:       fanout,
		MCP: mcpserver.Handler(mcpserver.Options{
			Registry: a.Registry, Auth: a.Auth, LogFor: a.LogFor, Uploads: a.uploads, Version: version,
			Groups: a.mcpGroups, Bluetooth: a.ble, Remote: remote, Fanout: fanout,
		}),
		// The MCP server of callers of other hubs, which the mesh
		// dispatcher reaches through MeshHandler only. It offers what
		// this hub's own hardware offers, and sends nothing on.
		MeshMCP: mcpserver.Handler(mcpserver.Options{
			Registry: a.Registry, Auth: a.Auth, LogFor: a.LogFor, Uploads: a.uploads, Version: version,
			Groups: a.localGroups, Hub: a.node.Self, FromContext: true,
		}),
		MeshLink: http.HandlerFunc(a.node.Accept),
		Setup:    a,
		Web:      webui.Handler(),
		Version:  version,
	}
	a.node.SetInbound(srv.MeshHandler())
	a.page = newPageWatch()
	a.handler = a.page.wrap(srv.Handler())
	a.checkFolders()
	return a, nil
}

// peopleOf returns the configured owner and agents for authentication.
func peopleOf(cfg *config.Config) (auth.Owner, []auth.Agent) {
	owner := auth.Owner{Name: cfg.OwnerName(), PasswordHash: cfg.Owner.PasswordHash, Token: cfg.Owner.Token}
	// Keys that do not parse are refused when the file loads or the key
	// is added; here they would only match no login.
	keys, _ := cfg.OwnerKeys()
	for _, k := range keys {
		owner.Keys = append(owner.Keys, ssh.FingerprintSHA256(k.Key))
	}
	agents := make([]auth.Agent, 0, len(cfg.Agents))
	for _, ag := range cfg.Agents {
		agents = append(agents, auth.Agent{ID: ag.ID, Name: ag.Name, Token: ag.Token})
	}
	return owner, agents
}

// accessOf returns who may do what on a configured board: this hub's
// agents at its agent level, and the hubs it is shared with at theirs.
// The levels were validated when the configuration was loaded or the
// device saved.
func accessOf(tc config.Target) target.Access {
	acc := target.Access{Agents: target.LevelOperate}
	if l, err := target.ParseLevel(tc.AgentLevel()); err == nil {
		acc.Agents = l
	}
	s := tc.Share
	if s == nil {
		return acc
	}
	// An empty level for the other hubs leaves them at LevelNone.
	if l, err := target.ParseLevel(s.Others); err == nil {
		acc.Others = l
	}
	for _, h := range s.Hubs {
		if l, err := target.ParseLevel(h.Level); err == nil {
			if acc.Hubs == nil {
				acc.Hubs = map[string]target.Level{}
			}
			acc.Hubs[h.Hub] = l
		}
	}
	return acc
}

// refreshHolders takes control from holders who are gone, such as a
// removed agent. It needs the agents in a.Auth to be current.
func (a *App) refreshHolders() {
	current := func(actor target.Actor) bool {
		_, ok := a.Auth.Current(auth.Principal{Actor: actor})
		return ok
	}
	for _, t := range a.Registry.All() {
		t.RefreshHolder(current)
	}
}

// build creates a target and its consoles from configuration. events and lg
// are reused when a device is reconfigured, so its timeline and session log
// carry on; nil creates new ones. The consoles are not started.
func (a *App) build(tc config.Target, events *target.EventLog, lg *audit.Log, rings map[string]*stream.Ring) (*target.Target, error) {
	if lg == nil {
		lg = audit.Open(a.cfg.ResolvedLogDir(), tc.Name)
	}
	if events == nil {
		events = target.NewEventLog(0)
	}
	var (
		specs    []target.ConsoleSpec
		consoles []*stream.Console
		probe    *probe
	)
	for _, cc := range tc.Consoles {
		spec, err := a.newConsole(tc.Name, cc, lg, events, rings[cc.Name], nil)
		if err != nil {
			return nil, err
		}
		specs = append(specs, spec)
		consoles = append(consoles, spec.Console)
	}
	if tc.Probe != nil {
		p, rtts, err := a.newProbe(tc)
		if err != nil {
			return nil, err
		}
		probe = p
		for _, r := range rtts {
			spec, err := a.newConsole(tc.Name, r.spec, lg, events, rings[r.spec.Name], r.core)
			if err != nil {
				return nil, err
			}
			specs = append(specs, spec)
			consoles = append(consoles, spec.Console)
		}
	}
	t := target.New(tc.Name, tc.Description, specs, events)
	t.SetNotes(tc.Notes)
	t.SetConnector(&connector{a: a, name: tc.Name})
	if probe != nil {
		t.SetProbe(probe)
	}
	if tc.Power != nil {
		t.SetPower(relayPower{sw: a.relaySwitch(*tc.Power), driver: tc.Power.Driver}, time.Duration(tc.Power.CycleMS)*time.Millisecond)
	}
	lg.Attach(t)
	t.SetAccess(accessOf(tc))
	a.mu.Lock()
	a.logs[tc.Name] = lg
	a.consoles[tc.Name] = consoles
	if probe != nil {
		a.probes[tc.Name] = probe
	} else {
		delete(a.probes, tc.Name)
	}
	a.mu.Unlock()
	return t, nil
}

// newConsole creates a console; probe is set for a probe's RTT console.
// linesLow says whether a serial console keeps DTR and RTS off. esptool
// drives a chip's reset and boot pins through them, so a console flashed
// with it is wired that way, and raising them on open would reset the chip.
func linesLow(cc config.Console) bool {
	return cc.Flash != nil && cc.Flash.Tool == config.FlashEsptool
}

func (a *App) newConsole(targetName string, cc config.Console, lg *audit.Log, events *target.EventLog, ring *stream.Ring, probe *probe) (target.ConsoleSpec, error) {
	fail := func(err error) (target.ConsoleSpec, error) {
		return target.ConsoleSpec{}, fmt.Errorf("device %s console %s: %w", targetName, cc.Name, err)
	}
	var (
		open  stream.Opener
		err   error
		where string
		baud  = cc.Baud
	)
	switch {
	case probe != nil:
		open = probe.dev.RTTOpener()
		where = probe.rttWhere
		baud = 0
	default:
		open, where, err = a.opener(targetName, cc)
		switch {
		case cc.Driver == config.DriverSSH:
			baud = 0
		case baud == 0:
			baud = 115200
		}
	}
	if err != nil {
		return fail(err)
	}
	newline, err := stream.DecodeEscapes(cc.Newline)
	if err != nil {
		return fail(fmt.Errorf("newline: %w", err))
	}
	var prompt *regexp.Regexp
	if cc.Prompt != "" {
		if prompt, err = regexp.Compile(cc.Prompt); err != nil {
			return fail(fmt.Errorf("prompt: %w", err))
		}
	}
	name := cc.Name
	var (
		wasConnected bool
		lastErr      string
		// opened is where the open port is: when the console has just been
		// moved, place is already the new one.
		opened string
	)
	place := func() string {
		if t, err := a.Registry.Get(targetName); err == nil {
			if p := t.ConsolePort(name); p != "" {
				return p
			}
		}
		return where
	}
	logger := a.logger
	onRX := lg.RX(cc.Name)
	if cc.Driver != config.DriverSSH {
		// Not in an SSH session: what is printed there is more often an old
		// log that somebody reads than a crash.
		crashes := crash.New(func(line string) {
			events.Add(target.Event{Kind: target.KindCrash, Console: name, Detail: line})
			logger.Warn("the firmware crashed", "device", targetName, "console", name, "output", line)
		})
		toLog := onRX
		onRX = func(p []byte) {
			toLog(p)
			_, _ = crashes.Write(p)
		}
	}
	c := stream.NewConsole(stream.ConsoleOptions{
		Name:       cc.Name,
		Open:       open,
		BufferSize: cc.BufferSize,
		Ring:       ring,
		OnRX:       onRX,
		// OnState runs on the console's own goroutine, so the captured
		// variables need no locking.
		OnState: func(st stream.ConsoleStatus) {
			switch {
			case st.Connected && !wasConnected:
				events.Add(target.Event{Kind: "port", Console: name, Detail: "port opened"})
				opened = place()
				logger.Info("port opened", "device", targetName, "port", opened)
			case !st.Connected && wasConnected && st.LastError == "":
				logger.Info("port closed", "device", targetName, "port", opened)
			case !st.Connected && wasConnected:
				events.Add(target.Event{Kind: "port", Console: name, Detail: "port closed: " + st.LastError})
				logger.Warn("port closed", "device", targetName, "port", opened, "error", st.LastError)
			case !st.Connected && st.LastError != "" && st.LastError != lastErr:
				logger.Warn("port unavailable, retrying", "device", targetName, "port", place(), "error", st.LastError)
			}
			wasConnected, lastErr = st.Connected, st.LastError
		},
	})
	spec := target.ConsoleSpec{Console: c, Newline: string(newline), Prompt: prompt, Driver: cc.Driver, Port: where, Baud: baud}
	if l := cc.Login; l != nil && probe == nil {
		login := &target.Login{User: l.User, Password: l.Password}
		for _, p := range []struct {
			src string
			dst **regexp.Regexp
		}{{l.WakePrompt, &login.WakePrompt}, {l.UserPrompt, &login.UserPrompt}, {l.PasswordPrompt, &login.PasswordPrompt}} {
			if p.src == "" {
				continue
			}
			if *p.dst, err = regexp.Compile(p.src); err != nil {
				return fail(fmt.Errorf("automatic login: %w", err))
			}
		}
		spec.Login = login
	}
	if f := cc.Flash; f != nil && probe == nil && cc.Driver != config.DriverSSH {
		spec.Flasher = &espFlasher{cfg: esptool.Config{Program: f.Program, Chip: f.Chip, Baud: f.Baud}, port: cc.Port, usbSerial: cc.USBSerial}
	}
	return spec, nil
}

// Start runs the idle-release loop and the other background work until
// ctx is cancelled. It connects no device: ConnectAtStart connects those
// set to connect at start.
func (a *App) Start(ctx context.Context) {
	a.mu.Lock()
	a.ctx = ctx
	a.mu.Unlock()
	go a.idleLoop(ctx)
	go a.updateLoop(ctx)
	go a.node.Run(ctx)
	go a.graceLoop(ctx)
	go a.labelLoop(ctx)
}

// startTargetLocked runs the consoles and probe of a target if the app has
// been started.
func (a *App) startTargetLocked(name string) {
	if a.ctx == nil || a.runners[name] != nil {
		return
	}
	ctx, cancel := context.WithCancel(a.ctx)
	r := &runner{cancel: cancel}
	if p := a.probes[name]; p != nil {
		for _, c := range p.all() {
			r.wg.Add(1)
			go func() {
				defer r.wg.Done()
				c.dev.Run(ctx)
			}()
		}
	}
	for _, c := range a.consoles[name] {
		r.wg.Add(1)
		c.Starting()
		go func(c *stream.Console) {
			defer r.wg.Done()
			c.Run(ctx)
		}(c)
	}
	if t, err := a.Registry.Get(name); err == nil {
		// A serial flash runs on without its caller, but not past
		// benchhub's end.
		t.SetLifetime(a.ctx)
		t.SetFlashGate(a.flashGate)
		r.wg.Add(1)
		go func() {
			defer r.wg.Done()
			t.RunLogin(ctx)
		}()
		if a.probes[name] != nil {
			// One port per core, the main core's first.
			type gdbPort struct {
				core string
				want int
			}
			ports := []gdbPort{{"", 0}}
			if tc, ok := a.targetConfigLocked(name); ok && tc.Probe != nil {
				ports[0].want = tc.Probe.GDBPort
				for _, c := range tc.Probe.Cores {
					ports = append(ports, gdbPort{c.Name, c.GDBPort})
				}
			}
			for _, gp := range ports {
				if gp.want < 0 {
					continue
				}
				ln, err := listenGDB(gp.want)
				if err != nil {
					where := ""
					if gp.core != "" {
						where = " on core " + gp.core
					}
					t.Events().Add(target.Event{Kind: "probe", Detail: fmt.Sprintf("no GDB port for people%s: %v", where, err)})
					continue
				}
				r.wg.Add(1)
				go func() {
					defer r.wg.Done()
					a.serveGDB(ctx, t, gp.core, ln)
				}()
			}
		}
	}
	a.runners[name] = r
}

// stopRunner stops the consoles and probe of a target, which can be
// started again.
func (a *App) stopRunner(name string) {
	a.mu.Lock()
	r := a.runners[name]
	delete(a.runners, name)
	a.mu.Unlock()
	if r != nil {
		r.stop()
	}
}

// stopTarget stops the consoles of a target and forgets them.
func (a *App) stopTarget(name string) {
	a.stopRunner(name)
	a.mu.Lock()
	delete(a.consoles, name)
	delete(a.probes, name)
	a.mu.Unlock()
}

func (a *App) idleLoop(ctx context.Context) {
	for {
		d, agent := time.Duration(a.idle.Load()), time.Duration(a.agentIdle.Load())
		// Check often enough to release within about half the idle time.
		interval := 5 * time.Second
		for _, limit := range []time.Duration{d, agent} {
			if limit > 0 && limit/2 < interval {
				interval = max(limit/2, 100*time.Millisecond)
			}
		}
		select {
		case <-ctx.Done():
			return
		case <-a.idleSet:
			continue
		case <-time.After(interval):
		}
		if d > 0 || agent > 0 {
			for _, t := range a.Registry.All() {
				t.ReleaseIdle(d, agent)
			}
		}
	}
}

// Handler returns the HTTP handler serving the web UI, REST, WebSocket and
// MCP endpoints.
func (a *App) Handler() http.Handler { return a.handler }

// LogFor returns the session log of a target, or nil.
func (a *App) LogFor(name string) *audit.Log {
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.logs[name]
}

// Close closes the links to other hubs, stops all consoles, closes the
// session logs and, when Serve is not running, the ports opened by
// Listen.
func (a *App) Close() {
	// Links go first: nothing reaches the boards from other hubs while
	// they stop, and the link events are logged before the log closes.
	if a.node != nil {
		a.node.Close()
	}
	a.mu.Lock()
	if a.net.srv == nil {
		if a.net.web != nil {
			_ = a.net.web.Listener.Close()
		}
		a.stopSSHLocked()
	}
	names := make([]string, 0, len(a.runners))
	for n := range a.runners {
		names = append(names, n)
	}
	a.mu.Unlock()
	for _, n := range names {
		a.stopTarget(n)
	}
	if a.ble != nil {
		a.ble.Close()
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	for _, l := range a.logs {
		_ = l.Close()
	}
	if a.bleLog != nil {
		_ = a.bleLog.Close()
	}
	if a.meshLog != nil {
		_ = a.meshLog.Close()
	}
}

// ---- api.Manager ----------------------------------------------------------

// errConfig marks problems with user input so the API reports them as 400s.
type errConfig struct{ error }

// TargetConfig returns the saved configuration of a device.
// Saved passwords are not returned; PasswordSet says one exists.
func (a *App) TargetConfig(name string) (config.Target, error) {
	a.mu.Lock()
	defer a.mu.Unlock()
	for _, t := range a.cfg.Targets {
		if t.Name == name {
			return savedTarget(t), nil
		}
	}
	return config.Target{}, fmt.Errorf("%w: unknown device %q", target.ErrUnknown, name)
}

// savedTarget is tc as an editor gets it back after a save: masked, with
// the revision of its sharing for the next save.
func savedTarget(tc config.Target) config.Target {
	out := masked(tc)
	out.ShareRevision = tc.Revision()
	return out
}

// masked returns tc with passwords replaced by PasswordSet. Consoles is
// never nil, so a probe-only device lists them as [] rather than null.
func masked(tc config.Target) config.Target {
	tc.Consoles = append([]config.Console{}, tc.Consoles...)
	for i := range tc.Consoles {
		tc.Consoles[i].RenamedFrom = ""
		if tc.Consoles[i].Password != "" {
			tc.Consoles[i].Password = ""
			tc.Consoles[i].PasswordSet = true
		}
		if l := tc.Consoles[i].Login; l != nil {
			c := *l
			c.PasswordSet, c.Password = c.Password != "", ""
			tc.Consoles[i].Login = &c
		}
	}
	return tc
}

// keepPasswords copies saved passwords into consoles of tc that were sent
// without one, since the web UI never sees them.
func (a *App) keepPasswords(name string, tc *config.Target, was map[string]string) {
	a.mu.Lock()
	defer a.mu.Unlock()
	for _, old := range a.cfg.Targets {
		if old.Name != name {
			continue
		}
		for i := range tc.Consoles {
			c := &tc.Consoles[i]
			before := was[c.Name]
			if l := c.Login; l != nil && l.PasswordSet && l.Password == "" {
				for _, oc := range old.Consoles {
					if oc.Name == before && oc.Login != nil {
						l.Password = oc.Login.Password
					}
				}
			}
			if c.Password != "" || c.Driver != config.DriverSSH {
				continue
			}
			for _, oc := range old.Consoles {
				if oc.Name == before && oc.Driver == config.DriverSSH {
					c.Password = oc.Password
				}
			}
		}
	}
}

// keepShare gives an edited device that was sent without share_revision
// the agent level and share it has, so an editor that does not know
// about sharing keeps them. With share_revision, the agents and share
// sent replace them, an absent share removing it. It returns the
// revision the save must find unchanged: the one sent, or the one of the
// sharing kept. Sharing sent without its revision is refused.
func (a *App) keepShare(name string, tc *config.Target) (string, error) {
	rev := tc.ShareRevision
	tc.ShareRevision = ""
	if rev != "" {
		return rev, nil
	}
	if tc.Share != nil || tc.Agents != "" {
		return "", api.ErrShareRevisionMissing
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	for _, old := range a.cfg.Targets {
		if old.Name == name {
			tc.Agents, tc.Share = old.Agents, old.Share.Clone()
		}
	}
	return tc.Revision(), nil
}

// consoleOrigins tells for each console of an edited device which console
// of the saved device it was: the one of the same name, or the one named
// in RenamedFrom, which it clears. A console that is new has no entry,
// also when it takes the name another console just gave up.
func (a *App) consoleOrigins(name string, tc *config.Target) (map[string]string, error) {
	a.mu.Lock()
	defer a.mu.Unlock()
	saved := map[string]bool{}
	for _, old := range a.cfg.Targets {
		if old.Name == name {
			for _, c := range old.Consoles {
				saved[c.Name] = true
			}
		}
	}
	was := map[string]string{}
	claimed := map[string]string{}
	for i := range tc.Consoles {
		c := &tc.Consoles[i]
		from := c.RenamedFrom
		c.RenamedFrom = ""
		if from == "" || from == c.Name {
			continue
		}
		if !saved[from] {
			return nil, fmt.Errorf("console %q cannot be renamed from %q: this device has no such console", c.Name, from)
		}
		if other := claimed[from]; other != "" {
			return nil, fmt.Errorf("consoles %q and %q cannot both be the former %q", other, c.Name, from)
		}
		claimed[from] = c.Name
		was[c.Name] = from
	}
	for _, c := range tc.Consoles {
		if was[c.Name] == "" && saved[c.Name] && claimed[c.Name] == "" {
			was[c.Name] = c.Name
		}
	}
	return was, nil
}

// pinHostKey saves the SSH host key learned on the first connection of a
// console to address, so later connections require the same key. A console
// that was given another address meanwhile keeps none of the old one.
func (a *App) pinHostKey(targetName, consoleName, address, fingerprint string) {
	a.mu.Lock()
	defer a.mu.Unlock()
	next := a.cfg.Clone()
	changed := false
	for i := range next.Targets {
		if next.Targets[i].Name != targetName {
			continue
		}
		for j := range next.Targets[i].Consoles {
			c := &next.Targets[i].Consoles[j]
			if c.Name == consoleName && c.Driver == config.DriverSSH && c.Address == address && c.HostKey == "" {
				c.HostKey = fingerprint
				changed = true
			}
		}
	}
	if !changed {
		return
	}
	if err := a.saveLocked(next); err != nil {
		a.logger.Warn("could not save the SSH host key", "device", targetName, "error", err)
		return
	}
	a.cfg = next
	a.logger.Info("pinned SSH host key", "device", targetName, "fingerprint", fingerprint)
}

// movePort records the port name under which a console's USB adapter,
// usbSerial, was found, when it is not last, the name it had before. A
// console that was moved to another port meanwhile stays there: adapters
// may share a serial number.
func (a *App) movePort(targetName, consoleName, usbSerial, last, port string) {
	a.mu.Lock()
	next := a.cfg.Clone()
	var was, usb string
	changed := false
	for i := range next.Targets {
		if next.Targets[i].Name != targetName {
			continue
		}
		for j := range next.Targets[i].Consoles {
			c := &next.Targets[i].Consoles[j]
			if c.Name == consoleName && c.Driver == config.DriverSerial && c.USBSerial != "" && c.USBSerial == usbSerial &&
				(c.Port == last || serial.SameName(c.Port, last)) && !serial.SameName(c.Port, port) {
				was, usb, c.Port, changed = c.Port, c.USBSerial, port, true
			}
		}
	}
	if !changed {
		a.mu.Unlock()
		return
	}
	// The new name is kept in memory even if it cannot be saved: it is
	// what the status shows and what the next device is checked against.
	if err := a.saveLocked(next); err != nil {
		a.logger.Warn("could not save the new port name", "device", targetName, "error", err)
	}
	a.cfg = next
	a.mu.Unlock()
	a.logger.Info("USB serial adapter found on another port", "device", targetName, "adapter", usb, "port", port, "was", was)
	t, err := a.Registry.Get(targetName)
	if err != nil {
		return
	}
	t.SetConsolePort(consoleName, port)
	detail := fmt.Sprintf("USB adapter %s is now %s", usb, port)
	if was != "" {
		detail += " (was " + was + ")"
	}
	t.Events().Add(target.Event{Kind: "port", Console: consoleName, Detail: detail})
}

// AddTarget creates, saves and starts a device.
func (a *App) AddTarget(tc config.Target) (config.Target, error) {
	tc.ShareRevision = ""
	if err := config.NormalizeTarget(&tc); err != nil {
		return config.Target{}, errConfig{err}
	}
	if err := a.checkShare(&tc); err != nil {
		return config.Target{}, errConfig{err}
	}
	if _, err := a.Registry.Get(tc.Name); err == nil {
		return config.Target{}, errConfig{fmt.Errorf("a device named %q already exists", tc.Name)}
	}
	t, err := a.build(tc, nil, nil, nil)
	if err != nil {
		return config.Target{}, errConfig{err}
	}
	if err := a.Registry.Add(t); err != nil {
		a.dropBuilt(tc.Name)
		return config.Target{}, errConfig{err}
	}
	a.mu.Lock()
	next := a.cfg.Clone()
	next.Targets = append(next.Targets, tc)
	err = a.saveLocked(next)
	if err == nil {
		a.cfg = next
	}
	a.mu.Unlock()
	if err != nil {
		_, _ = a.Registry.Remove(tc.Name)
		t.Close()
		a.dropBuilt(tc.Name)
		return config.Target{}, fmt.Errorf("saving configuration: %w", err)
	}
	a.logger.Info("device added", "device", tc.Name)
	return savedTarget(tc), nil
}

// checkShare checks that a device is not shared with this hub itself.
func (a *App) checkShare(tc *config.Target) error {
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.cfg.CheckShare(tc)
}

// dropBuilt forgets a target that was built but never started.
func (a *App) dropBuilt(name string) {
	a.mu.Lock()
	lg := a.logs[name]
	delete(a.logs, name)
	delete(a.consoles, name)
	delete(a.probes, name)
	a.mu.Unlock()
	if lg != nil {
		_ = lg.Close()
	}
}

// UpdateTarget reconfigures a device, possibly renaming it. Its timeline
// carries over; whoever held control loses it.
func (a *App) UpdateTarget(name string, tc config.Target) (config.Target, error) {
	a.editMu.Lock()
	defer a.editMu.Unlock()
	// A device that does not exist is not found, before anything about
	// the body is checked.
	old, err := a.Registry.Get(name)
	if err != nil || name == "" {
		return config.Target{}, fmt.Errorf("%w: unknown device %q", target.ErrUnknown, name)
	}
	// A serial flash's tool has the port; a reconfigured console would
	// open it under the tool.
	undo, err := old.BeginClose()
	if err != nil {
		return config.Target{}, err
	}
	saved := false
	defer func() {
		if !saved {
			undo()
		}
	}()
	was, err := a.consoleOrigins(name, &tc)
	if err != nil {
		return config.Target{}, errConfig{err}
	}
	a.keepPasswords(name, &tc, was)
	rev, err := a.keepShare(name, &tc)
	if err != nil {
		return config.Target{}, err
	}
	if err := config.NormalizeTarget(&tc); err != nil {
		return config.Target{}, errConfig{err}
	}
	if err := a.checkShare(&tc); err != nil {
		return config.Target{}, errConfig{err}
	}
	if tc.Name != name {
		if _, err := a.Registry.Get(tc.Name); err == nil {
			return config.Target{}, errConfig{fmt.Errorf("a device named %q already exists", tc.Name)}
		}
	}
	a.mu.Lock()
	idx := -1
	for i, t := range a.cfg.Targets {
		if t.Name == name {
			idx = i
		}
	}
	// The sharing may have changed since the editor loaded the device;
	// saving the old one would bring back what was taken away. The check
	// and the save are under one lock.
	if idx >= 0 && a.cfg.Targets[idx].Revision() != rev {
		a.mu.Unlock()
		return config.Target{}, api.ErrShareChanged
	}
	// A change of who may use the board, which the editor's sharing
	// section makes, of its notes, or of whether it connects at start,
	// keeps the device running: its ports stay open and its streams go on,
	// each as its caller may now.
	settingsOnly := idx >= 0 && sameButSettings(a.cfg.Targets[idx], tc)
	next := a.cfg.Clone()
	if idx >= 0 {
		next.Targets[idx] = tc
	}
	err = a.saveLocked(next)
	if err == nil {
		a.cfg = next
	}
	oldLog := a.logs[name]
	a.mu.Unlock()
	if err != nil {
		return config.Target{}, fmt.Errorf("saving configuration: %w", err)
	}
	if settingsOnly {
		old.SetNotes(tc.Notes)
		old.SetAccess(accessOf(tc))
		// Open streams check what their callers may do now.
		a.Auth.Touch()
		a.logger.Info("device sharing, notes or start-up setting changed", "device", tc.Name)
		return savedTarget(tc), nil
	}
	saved = true

	// Release the port before the new console opens it.
	a.mu.Lock()
	wasConnected := a.runners[name] != nil
	a.mu.Unlock()
	a.stopTarget(name)
	old.Close()
	reuse := oldLog
	if tc.Name != name {
		reuse = nil
	}
	// Each console keeps its history, also under a new name.
	history := map[string]*stream.Ring{}
	for _, c := range old.Consoles() {
		history[c.Name()] = c.Ring()
	}
	rings := map[string]*stream.Ring{}
	for now, before := range was {
		if r := history[before]; r != nil {
			rings[now] = r
		}
	}
	// The probe's RTT console is not in the configuration.
	if r := history[config.RTTConsole]; r != nil && rings[config.RTTConsole] == nil {
		rings[config.RTTConsole] = r
	}
	t, err := a.build(tc, old.Events(), reuse, rings)
	if err != nil {
		return config.Target{}, err
	}
	if _, err := a.Registry.Replace(name, t); err != nil {
		return config.Target{}, err
	}
	if tc.Name != name {
		a.mu.Lock()
		delete(a.logs, name)
		a.mu.Unlock()
		if oldLog != nil {
			_ = oldLog.Close()
		}
	}
	t.Events().Add(target.Event{Kind: "config", Detail: "device settings changed"})
	for _, c := range tc.Consoles {
		if before := was[c.Name]; before != "" && before != c.Name {
			t.Events().Add(target.Event{Kind: "config", Console: c.Name, Detail: fmt.Sprintf("console %s is now %s", before, c.Name)})
		}
	}
	if wasConnected {
		a.reconnect(t, tc)
	}
	a.logger.Info("device updated", "device", tc.Name)
	return savedTarget(tc), nil
}

// sameButSettings reports whether a and b differ only in settings that
// need no restart of the device: the agents' level, the share, the notes
// and whether it connects at start.
func sameButSettings(a, b config.Target) bool {
	a.Agents, a.Share, a.ShareRevision, a.Notes, a.AutoConnect = "", nil, "", "", false
	b.Agents, b.Share, b.ShareRevision, b.Notes, b.AutoConnect = "", nil, "", "", false
	return reflect.DeepEqual(a.Effective(), b.Effective())
}

// RemoveTarget stops and deletes a device. Its session logs stay on disk.
func (a *App) RemoveTarget(name string) error {
	a.editMu.Lock()
	defer a.editMu.Unlock()
	t, err := a.Registry.Get(name)
	if err != nil || name == "" {
		return fmt.Errorf("%w: unknown device %q", target.ErrUnknown, name)
	}
	undo, err := t.BeginClose()
	if err != nil {
		return err
	}
	a.mu.Lock()
	next := a.cfg.Clone()
	next.Targets = next.Targets[:0]
	for _, tc := range a.cfg.Targets {
		if tc.Name != name {
			next.Targets = append(next.Targets, tc)
		}
	}
	err = a.saveLocked(next)
	if err == nil {
		a.cfg = next
	}
	a.mu.Unlock()
	if err != nil {
		undo()
		return fmt.Errorf("saving configuration: %w", err)
	}
	_, _ = a.Registry.Remove(name)
	a.stopTarget(name)
	t.Close()
	a.mu.Lock()
	lg := a.logs[name]
	delete(a.logs, name)
	a.mu.Unlock()
	if lg != nil {
		_ = lg.Close()
	}
	a.logger.Info("device removed", "device", name)
	return nil
}

// Settings describes how to reach this bench.
func (a *App) Settings() api.Settings {
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.settingsLocked()
}

func (a *App) settingsLocked() api.Settings {
	idle, _ := a.cfg.IdleReleaseDuration()
	agentIdle, _ := a.cfg.AgentIdleReleaseDuration()
	listen := a.webAddrLocked()
	if a.net.web != nil {
		// As configured ("0.0.0.0", not the "[::]" Go reports for it),
		// with the port that is open.
		listen = net.JoinHostPort(hostOf(listen), strconv.Itoa(listenerPort(a.net.web)))
	}
	st := api.Settings{
		Version:          a.version,
		ConfigPath:       a.cfg.Path,
		Listen:           listen,
		IdleRelease:      idle.String(),
		AgentIdleRelease: agentIdle.String(),
		Addresses:        []api.Address{},
		Host:             hostOf(a.webAddrLocked()),
		SSH:              a.cfg.SSHAddress() != "",
		SSHPort:          a.cfg.SSHPort(),
	}
	st.MCPTools = toolGroups(a.cfg)
	st.UpdateCheck = a.cfg.DailyUpdateCheck()
	st.LANAddresses = []api.LANAddress{}
	for _, la := range lanAddresses() {
		st.LANAddresses = append(st.LANAddresses, api.LANAddress{IP: la.ip, Interface: la.iface})
	}
	if a.net.ssh != nil {
		st.SSHPort = listenerPort(a.net.ssh.ln)
	} else if st.SSH && a.net.sshErr != nil {
		st.SSHError = a.net.sshErr.Error()
	}
	host, port, err := net.SplitHostPort(listen)
	if err != nil {
		return st
	}
	st.Port, _ = strconv.Atoi(port)
	ip := net.ParseIP(host)
	if host == "localhost" || (ip != nil && ip.IsLoopback()) {
		st.LocalOnly = true
		return st
	}
	add := func(addr, iface string) {
		base := "http://" + net.JoinHostPort(addr, port)
		st.Addresses = append(st.Addresses, api.Address{
			Base:      base,
			Interface: iface,
			MCPURL:    base + "/mcp",
		})
	}
	if ip != nil && !ip.IsUnspecified() {
		add(host, "")
		return st
	}
	for _, la := range lanAddresses() {
		add(la.ip, la.iface)
	}
	return st
}

type lanAddr struct{ ip, iface string }

// lanAddresses lists the IPv4 addresses other machines can probably reach,
// private ranges first.
func lanAddresses() []lanAddr {
	var out []lanAddr
	ifaces, err := net.Interfaces()
	if err != nil {
		return nil
	}
	for _, ifc := range ifaces {
		if ifc.Flags&net.FlagUp == 0 || ifc.Flags&net.FlagLoopback != 0 || isVirtual(ifc.Name) {
			continue
		}
		addrs, _ := ifc.Addrs()
		for _, ad := range addrs {
			ipn, ok := ad.(*net.IPNet)
			if !ok {
				continue
			}
			ip4 := ipn.IP.To4()
			if ip4 == nil || ip4.IsLinkLocalUnicast() {
				continue
			}
			out = append(out, lanAddr{ip: ip4.String(), iface: ifc.Name})
		}
	}
	sort.SliceStable(out, func(i, j int) bool {
		return net.ParseIP(out[i].ip).IsPrivate() && !net.ParseIP(out[j].ip).IsPrivate()
	})
	return out
}

// virtualPrefixes name interfaces of containers and virtual machines, which
// other computers on the LAN cannot reach.
var virtualPrefixes = []string{
	"docker", "br-", "veth", "virbr", "vmnet", "vboxnet", "lxc", "lxd", "cni", "flannel", "kube",
	"vethernet", "vmware", "virtualbox", "hyper-v", "wsl",
}

func isVirtual(name string) bool {
	n := strings.ToLower(name)
	for _, p := range virtualPrefixes {
		if strings.HasPrefix(n, p) {
			return true
		}
	}
	return false
}

// UpdateSettings changes settings; all of them apply without a restart. A
// new web or SSH port is opened before anything is saved, so a port that is
// taken changes nothing.
func (a *App) UpdateSettings(u api.SettingsUpdate) (api.Settings, error) {
	a.mu.Lock()
	defer a.mu.Unlock()
	next := a.cfg.Clone()
	if u.IdleRelease != nil {
		next.IdleRelease = minutes(*u.IdleRelease)
	}
	idle, err := next.IdleReleaseDuration()
	if err != nil {
		return api.Settings{}, errConfig{err}
	}
	if u.AgentIdleRelease != nil {
		next.AgentIdleRelease = minutes(*u.AgentIdleRelease)
	}
	agentIdle, err := next.AgentIdleReleaseDuration()
	if err != nil {
		return api.Settings{}, errConfig{err}
	}
	if u.MCPToolsOff != nil {
		off := []string{}
		for _, g := range *u.MCPToolsOff {
			if !slices.Contains(mcpserver.Groups, g) {
				return api.Settings{}, errConfig{fmt.Errorf("unknown tool group %q: use %s", g, strings.Join(mcpserver.Groups, ", "))}
			}
			// A group that is off by default is turned on, not off.
			if !slices.Contains(off, g) && !slices.Contains(mcpserver.DefaultOff, g) {
				off = append(off, g)
			}
		}
		slices.Sort(off)
		next.MCPToolsOff = off
	}
	if u.MCPToolsOn != nil {
		on := []string{}
		for _, g := range *u.MCPToolsOn {
			if !slices.Contains(mcpserver.DefaultOff, g) {
				return api.Settings{}, errConfig{fmt.Errorf("tool group %q is not off by default: only %s can be turned on", g, strings.Join(mcpserver.DefaultOff, ", "))}
			}
			if !slices.Contains(on, g) {
				on = append(on, g)
			}
		}
		slices.Sort(on)
		next.MCPToolsOn = on
	}
	if u.UpdateCheck != nil {
		next.UpdateCheck = ""
		if !*u.UpdateCheck {
			next.UpdateCheck = "off"
		}
	}
	move, err := a.planPortsLocked(next, u)
	if err != nil {
		return api.Settings{}, err
	}
	if err := a.saveLocked(next); err != nil {
		move.abort()
		return api.Settings{}, fmt.Errorf("saving configuration: %w", err)
	}
	a.cfg = next
	a.commitLocked(move)
	a.idle.Store(int64(idle))
	a.agentIdle.Store(int64(agentIdle))
	select {
	case a.idleSet <- struct{}{}:
	default:
	}
	return a.settingsLocked(), nil
}

// minutes turns a plain number, as the web page sends it, into minutes.
func minutes(v string) string {
	if m, err := strconv.Atoi(v); err == nil {
		if m == 0 {
			return "0"
		}
		return strconv.Itoa(m) + "m"
	}
	return v
}

// setSSHKeys installs the public keys that may log in over SSH: the
// owner's, each logging in as the owner.
func (a *App) setSSHKeys(cfg *config.Config) error {
	keys, err := cfg.OwnerKeys()
	if err != nil {
		return err
	}
	owner, _ := peopleOf(cfg)
	m := map[string]auth.Principal{}
	for _, k := range keys {
		m[string(k.Key.Marshal())] = owner.KeyPrincipal(ssh.FingerprintSHA256(k.Key))
	}
	a.sshKeys.Store(&m)
	return nil
}

// sshKeyOwner tells who a public key belongs to.
func (a *App) sshKeyOwner(key ssh.PublicKey) (auth.Principal, bool) {
	p, ok := (*a.sshKeys.Load())[string(key.Marshal())]
	return p, ok
}
