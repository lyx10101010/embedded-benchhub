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
	var serial, probe, power bool
	for _, t := range cfg.Targets {
		for _, c := range t.Consoles {
			if c.Driver == "" || c.Driver == config.DriverSerial {
				serial = true
			}
		}
		probe = probe || t.Probe != nil
		power = power || t.Power != nil
	}
	need := map[string]struct {
		have bool
		why  string
	}{
		mcpserver.GroupLine:     {serial, "no device has a serial console"},
		mcpserver.GroupTransfer: {serial, "no device has a serial console"},
		mcpserver.GroupProbe:    {probe, "no device has a debug probe"},
		mcpserver.GroupPower:    {power, "no device has a power switch"},
		mcpserver.GroupLog:      {true, ""},
	}
	out := make([]api.ToolGroup, 0, len(mcpserver.Groups))
	for _, g := range mcpserver.Groups {
		tg := api.ToolGroup{Name: g, Tools: mcpserver.GroupTools[g], On: !slices.Contains(cfg.MCPToolsOff, g), Available: need[g].have}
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
