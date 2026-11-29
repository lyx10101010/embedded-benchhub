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
	var serial, probe, power, serialFlash, bluetooth bool
	for _, t := range cfg.Targets {
		for _, c := range t.Consoles {
			if c.Driver == "" || c.Driver == config.DriverSerial {
				serial = true
				serialFlash = serialFlash || c.Flash != nil
			}
		}
		probe = probe || t.Probe != nil
		power = power || t.Power != nil
		bluetooth = bluetooth || t.BLE != nil
	}
	need := map[string]struct {
		have bool
		why  string
	}{
		mcpserver.GroupLine:        {serial, "no device has a serial console"},
		mcpserver.GroupTransfer:    {serial, "no device has a serial console"},
		mcpserver.GroupProbe:       {probe, "no device has a debug probe"},
		mcpserver.GroupFlash:       {probe, "no device has a debug probe"},
		mcpserver.GroupSerialFlash: {serialFlash, "no serial console has a flashing tool"},
		mcpserver.GroupPower:       {power, "no device has a power switch"},
		mcpserver.GroupBLE:         {bluetooth, "no device has Bluetooth set up"},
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

// mcpGroups returns the tool groups agents are offered right now.
func (a *App) mcpGroups() []string {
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
