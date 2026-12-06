//go:build !windows

package app

import (
	"context"
	"net/http"
	"sort"
	"strings"
	"testing"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/lyx10101010/embedded-benchhub/internal/config"
	"github.com/lyx10101010/embedded-benchhub/internal/fakedev"
)

// toolNames lists what an agent that connects now is offered, and the
// instructions it gets.
func (b *bench) toolNames() (names []string, instructions string) {
	b.t.Helper()
	return b.toolNamesAs(agentSecret)
}

// toolNamesAs is toolNames for a given token.
func (b *bench) toolNamesAs(secret string) (names []string, instructions string) {
	b.t.Helper()
	cs := b.mcp(secret)
	res, err := cs.ListTools(context.Background(), nil)
	if err != nil {
		b.t.Fatal(err)
	}
	for _, tool := range res.Tools {
		names = append(names, tool.Name)
	}
	sort.Strings(names)
	return names, cs.InitializeResult().Instructions
}

func has(names []string, prefix string) bool {
	for _, n := range names {
		if strings.HasPrefix(n, prefix) {
			return true
		}
	}
	return false
}

// Every tool an agent is offered costs it context. A bench without a
// debug probe or a power relay must not offer the tools for them.
func TestAgentIsOfferedOnlyToolsTheBenchCanUse(t *testing.T) {
	b := newBench(t)
	names, instructions := b.toolNames()
	for _, want := range []string{"list_targets", "console_exec", "console_expect_send", "console_break", "console_send_file", "get_log"} {
		if !has(names, want) {
			t.Errorf("%s is missing: %v", want, names)
		}
	}
	for _, gone := range []string{"probe_", "power_"} {
		if has(names, gone) {
			t.Errorf("%s tools are offered on a bench without that hardware: %v", gone, names)
		}
		if strings.Contains(instructions, gone) {
			t.Errorf("the instructions mention %s tools that are not offered", gone)
		}
	}
	if len(names) != 16 {
		t.Errorf("%d tools offered, want 16: %v", len(names), names)
	}
	cs := b.mcp(agentSecret)
	if _, err := cs.CallTool(context.Background(), &mcp.CallToolParams{Name: "power_status"}); err == nil {
		t.Error("a tool that is not offered could be called")
	}

	// Hardware that is added brings its tools.
	withPower := newBench(t, withRelay(t))
	names, instructions = withPower.toolNames()
	if !has(names, "power_cycle") || !strings.Contains(instructions, "power_cycle") {
		t.Errorf("a bench with a relay does not offer the power tools: %v", names)
	}
	if has(names, "probe_") {
		t.Errorf("probe tools without a probe: %v", names)
	}
}

// An SSH-only bench has no serial line to break, reconfigure or send
// files over.
func TestSerialToolsNeedASerialConsole(t *testing.T) {
	b := newDisconnectedBench(t, func(cfg *config.Config, _ *fakedev.Device) {
		cfg.Targets[0].Consoles[0] = config.Console{Name: "shell", Driver: "ssh", Address: "127.0.0.1:1", User: "root"}
	})
	names, _ := b.toolNames()
	for _, gone := range []string{"console_break", "console_set_lines", "console_config", "console_send_file"} {
		if has(names, gone) {
			t.Errorf("%s is offered without a serial console: %v", gone, names)
		}
	}
	if !has(names, "console_exec") {
		t.Errorf("the basic console tools are gone: %v", names)
	}
}

// The bench's owner can keep tool groups from agents, to save their
// context or to keep them away from the power switch.
func TestOwnerTurnsToolGroupsOff(t *testing.T) {
	b := newBench(t, withRelay(t))
	settings := "/api/v1/admin/settings"
	off := map[string]any{"mcp_tools_off": []string{"power", "log"}}
	if code, _ := b.rest("PATCH", settings, agentSecret, off); code != http.StatusForbidden {
		t.Fatalf("an agent changed the settings: %d", code)
	}
	if code, got := b.admin("PATCH", settings, map[string]any{"mcp_tools_off": []string{"everything"}}); code != http.StatusBadRequest {
		t.Fatalf("an unknown group: %d %v", code, got)
	}
	if code, got := b.admin("PATCH", settings, map[string]any{"mcp_tools_off": []string{"base"}}); code != http.StatusBadRequest {
		t.Fatalf("the basic tools were turned off: %d %v", code, got)
	}
	code, got := b.admin("PATCH", settings, off)
	if code != http.StatusOK {
		t.Fatalf("settings: %d %v", code, got)
	}
	groups := map[string]map[string]any{}
	for _, g := range got["mcp_tools"].([]any) {
		m := g.(map[string]any)
		groups[m["name"].(string)] = m
	}
	if g := groups["power"]; g["on"] != false || g["available"] != true {
		t.Errorf("power group: %v", g)
	}
	if g := groups["probe"]; g["on"] != true || g["available"] != false || g["why"] == "" {
		t.Errorf("probe group: %v", g)
	}
	if g := groups["transfer"]; g["on"] != true || g["available"] != true {
		t.Errorf("transfer group: %v", g)
	}
	names, instructions := b.toolNames()
	if has(names, "power_") || has(names, "get_log") || strings.Contains(instructions, "power_cycle") {
		t.Errorf("turned-off groups are still offered: %v", names)
	}
	cs := b.mcp(agentSecret)
	if _, err := cs.CallTool(context.Background(), &mcp.CallToolParams{Name: "power_off"}); err == nil {
		t.Error("a tool of a turned-off group could be called")
	}
	// The switch itself still works for people: only agents lost the tool.
	if code, _ := b.rest("GET", "/api/v1/targets/board-01/power", humanSecret, nil); code != http.StatusOK {
		t.Errorf("REST power status: %d", code)
	}
	// It is saved, and it can be turned on again.
	b.app.mu.Lock()
	saved := append([]string{}, b.app.cfg.MCPToolsOff...)
	b.app.mu.Unlock()
	if strings.Join(saved, ",") != "log,power" {
		t.Errorf("saved %v", saved)
	}
	if code, _ := b.admin("PATCH", settings, map[string]any{"mcp_tools_off": []string{}}); code != http.StatusOK {
		t.Fatal("turning the groups on again failed")
	}
	if names, _ := b.toolNames(); !has(names, "power_cycle") || !has(names, "get_log") {
		t.Errorf("the groups did not come back: %v", names)
	}
}
