package app

import (
	"slices"

	"github.com/lyx10101010/embedded-benchhub/internal/api"
	"github.com/lyx10101010/embedded-benchhub/internal/config"
	"github.com/lyx10101010/embedded-benchhub/internal/mcpserver"
)

// toolGroups says for each group of MCP tools whether the owner left it on
// and whether the bench has the hardware it is for.
func toolGroups(cfg *config.Config) []api.ToolGroup {
	var serial, ssh, probe, power, serialFlash bool
	for _, t := range cfg.Targets {
		for _, c := range t.Consoles {
			if c.Driver == "" || c.Driver == config.DriverSerial {
				serial = true
				serialFlash = serialFlash || c.Flash != nil
			}
			ssh = ssh || c.Driver == config.DriverSSH
		}
		probe = probe || t.Probe != nil
		power = power || t.Power != nil
	}
	need := map[string]struct {
		have bool
		why  string
	}{
		mcpserver.GroupLine:        {serial, "no device has a serial console"},
		mcpserver.GroupAddress:     {serial || ssh, "no device has a serial or SSH console"},
		mcpserver.GroupTransfer:    {serial, "no device has a serial console"},
		mcpserver.GroupFiles:       {ssh, "no device has an SSH console"},
		mcpserver.GroupProbe:       {probe, "no device has a debug probe"},
		mcpserver.GroupFlash:       {probe, "no device has a debug probe"},
		mcpserver.GroupSerialFlash: {serialFlash, "no serial console has a flashing tool"},
		mcpserver.GroupPower:       {power, "no device has a power switch"},
		mcpserver.GroupBLE:         {bleSupported, "benchhub has no Bluetooth support on this system"},
		mcpserver.GroupLog:         {true, ""},
	}
	out := make([]api.ToolGroup, 0, len(mcpserver.Groups))
	for _, g := range mcpserver.Groups {
		tg := api.ToolGroup{Name: g, Tools: mcpserver.GroupTools[g], On: groupOn(cfg, g), Available: need[g].have,
			DefaultOff: slices.Contains(mcpserver.DefaultOff, g)}
		if !tg.Available {
			tg.Why = need[g].why
		}
		out = append(out, tg)
	}
	return out
}

// localGroups returns the tool groups this hub's own hardware offers
// agents right now: on, and with the hardware they are for. The mesh
// announces them to other hubs, and users of other hubs are offered
// them here.
func (a *App) localGroups() []string {
	a.mu.Lock()
	defer a.mu.Unlock()
	out := []string{}
	for _, g := range toolGroups(a.cfg) {
		if g.On && g.Available {
			out = append(out, g.Name)
		}
	}
	return out
}

// mcpGroups returns the tool groups this hub's agents are offered right
// now: this hub's own, and those the hubs it reaches offer for their
// boards, as far as this hub's owner leaves them on. A bench without a
// probe still offers the probe tools for a probe on another hub.
// Bluetooth is always the adapter of the hub the agent is connected to,
// so another hub's does not count.
func (a *App) mcpGroups() []string {
	out := a.localGroups()
	var announced []string
	self := a.node.Self()
	for _, h := range a.node.Hubs() {
		if h.Conflict || h.Name == self {
			continue
		}
		announced = append(announced, h.Groups...)
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	for _, g := range mcpserver.Groups {
		if g != mcpserver.GroupBLE && !slices.Contains(out, g) && slices.Contains(announced, g) && groupOn(a.cfg, g) {
			out = append(out, g)
		}
	}
	return out
}

// groupOn says whether the owner lets agents use a group of tools.
func groupOn(cfg *config.Config, group string) bool {
	if slices.Contains(mcpserver.DefaultOff, group) {
		return slices.Contains(cfg.MCPToolsOn, group)
	}
	return !slices.Contains(cfg.MCPToolsOff, group)
}

// agentsMayUse says whether the owner lets agents use a group of tools.
func (a *App) agentsMayUse(group string) bool {
	a.mu.Lock()
	defer a.mu.Unlock()
	return groupOn(a.cfg, group)
}
