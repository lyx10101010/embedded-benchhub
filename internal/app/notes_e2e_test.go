//go:build !windows

package app

import (
	"encoding/json"
	"net/http"
	"strings"
	"testing"

	"github.com/lyx10101010/embedded-benchhub/internal/config"
	"github.com/lyx10101010/embedded-benchhub/internal/fakedev"
)

const (
	boardNotes = "Never burn eFuses.\nHold BOOT to enter the bootloader."
	// notesAsShown is how a tool shows boardNotes to an agent.
	notesAsShown = "Notes from the board's owner. Keep to them; if they conflict with your task, ask the human:\n" + boardNotes
	notesPath    = "/api/v1/targets/board-01/notes"
)

// withNotes gives every board notes.
func withNotes(cfg *config.Config, _ *fakedev.Device) {
	for i := range cfg.Targets {
		cfg.Targets[i].Notes = boardNotes
	}
}

// setNotes saves notes of board-01 as the device editor does, signed in
// with secret, and returns the answer.
func setNotes(t *testing.T, b *bench, notes, secret string) (int, string) {
	t.Helper()
	code, raw := b.do("GET", "/api/v1/admin/targets/board-01", "", nil)
	var device map[string]any
	if err := json.Unmarshal([]byte(raw), &device); code != http.StatusOK || err != nil {
		t.Fatalf("device: %d %s", code, raw)
	}
	device["notes"] = notes
	// The editor writes out what the file leaves at its usual value.
	console := device["consoles"].([]any)[0].(map[string]any)
	console["data_bits"], console["parity"], console["stop_bits"] = 8, "none", "1"
	return b.do("PUT", "/api/v1/admin/targets/board-01", secret, device)
}

// An agent gets a board's notes when it takes control, and from status.
// The list only says that there are some, so it stays short.
func TestAgentGetsABoardsNotes(t *testing.T) {
	b := newDisconnectedBench(t, withNotes)
	cs := b.mcp(agentSecret)
	for _, args := range []map[string]any{nil, {"consoles": []string{"uart0"}}} {
		out, isErr := call(t, cs, "acquire_control", args)
		if isErr || !strings.HasPrefix(out, "control acquired\n") || !strings.HasSuffix(out, "\n\n"+notesAsShown) {
			t.Fatalf("acquire_control %v: %v %s", args, isErr, out)
		}
	}
	if out, isErr := call(t, cs, "status", nil); isErr || !strings.HasSuffix(out, "\n\n"+notesAsShown) {
		t.Fatalf("status: %v %s", isErr, out)
	}
	out, isErr := call(t, cs, "list_targets", nil)
	if isErr || strings.Contains(out, "eFuses") || !strings.Contains(out, `"has_notes": true`) {
		t.Fatalf("list_targets: %v %s", isErr, out)
	}
	out, isErr = call(t, cs, "list_targets", map[string]any{"brief": true})
	if isErr || strings.Contains(out, "eFuses") || !strings.Contains(out, "; has notes") {
		t.Fatalf("list_targets brief: %v %s", isErr, out)
	}
	// The page polls the REST status, so that has no text either.
	if code, raw := b.raw("GET", "/api/v1/targets/board-01", agentSecret); code != http.StatusOK || strings.Contains(raw, "eFuses") || !strings.Contains(raw, `"has_notes":true`) {
		t.Fatalf("REST status: %d %s", code, raw)
	}
	if code, body := b.rest("GET", notesPath, agentSecret, nil); code != http.StatusOK || body["notes"] != boardNotes {
		t.Fatalf("REST notes: %d %v", code, body)
	}
}

// A board without notes adds nothing to what an agent reads.
func TestBoardWithoutNotes(t *testing.T) {
	b := newDisconnectedBench(t)
	cs := b.mcp(agentSecret)
	for _, tool := range []string{"acquire_control", "status", "list_targets"} {
		if out, isErr := call(t, cs, tool, nil); isErr || strings.Contains(strings.ToLower(out), "notes") {
			t.Fatalf("%s: %v %s", tool, isErr, out)
		}
	}
	if code, body := b.rest("GET", notesPath, agentSecret, nil); code != http.StatusOK || body["notes"] != "" {
		t.Fatalf("REST notes: %d %v", code, body)
	}
}

// Whoever may view a board reads its notes. A board an agent may not see
// answers as one that does not exist.
func TestWhoReadsNotes(t *testing.T) {
	b := newDisconnectedBench(t, withBoard2("none"), withNotes, func(cfg *config.Config, _ *fakedev.Device) {
		cfg.Targets[0].Agents = "view"
	})
	cs := b.mcp(agentSecret)
	if out, isErr := call(t, cs, "status", map[string]any{"target": "board-01"}); isErr || !strings.HasSuffix(out, notesAsShown) {
		t.Fatalf("status of a board agents view: %v %s", isErr, out)
	}
	for _, tool := range []string{"status", "acquire_control"} {
		if out, isErr := call(t, cs, tool, map[string]any{"target": "board-02"}); !isErr || !strings.HasPrefix(out, "[not_found]") || strings.Contains(out, "eFuses") {
			t.Fatalf("%s of a hidden board: %v %s", tool, isErr, out)
		}
	}
	code, hidden := b.raw("GET", "/api/v1/targets/board-02/notes", agentSecret)
	missingCode, missing := b.raw("GET", "/api/v1/targets/board-99/notes", agentSecret)
	if code != http.StatusNotFound || missingCode != http.StatusNotFound || hidden != strings.ReplaceAll(missing, "board-99", "board-02") {
		t.Fatalf("notes of a hidden board: %d %s, of a missing one: %d %s", code, hidden, missingCode, missing)
	}
}

// Saving notes leaves a board running: its ports stay open and whoever
// works on it keeps control. Agents may not write them.
func TestSavingNotesKeepsTheBoardRunning(t *testing.T) {
	b := newBench(t)
	cs := b.mcp(agentSecret)
	if out, isErr := call(t, cs, "acquire_control", nil); isErr {
		t.Fatalf("acquire: %s", out)
	}
	tg, _ := b.app.Registry.Get("board-01")
	b.app.mu.Lock()
	before := b.app.runners["board-01"]
	b.app.mu.Unlock()

	if code, raw := setNotes(t, b, "from an agent", agentSecret); code != http.StatusForbidden || !strings.Contains(raw, `"code":"owner_only"`) {
		t.Fatalf("an agent saves notes: %d %s", code, raw)
	}
	if code, raw := setNotes(t, b, strings.Repeat("x", 2001), ""); code != http.StatusBadRequest || !strings.Contains(raw, "the notes have 2001 characters; the most is 2000") {
		t.Fatalf("notes that are too long: %d %s", code, raw)
	}
	if tg.Notes() != "" || b.savedConfig().Targets[0].Notes != "" {
		t.Fatalf("a refused save changed the notes: %q", tg.Notes())
	}

	if code, raw := setNotes(t, b, "\r\n"+strings.ReplaceAll(boardNotes, "\n", "\r\n")+"\r\n", ""); code != http.StatusOK {
		t.Fatalf("saving notes: %d %s", code, raw)
	}
	now, _ := b.app.Registry.Get("board-01")
	b.app.mu.Lock()
	after := b.app.runners["board-01"]
	b.app.mu.Unlock()
	if now != tg || after == nil || after != before || !now.Connected() {
		t.Fatalf("the board was restarted: same target %v, same runner %v, connected %v", now == tg, after == before, now.Connected())
	}
	if c := now.Control(); c.Holder == nil || c.Holder.Name != "claude" {
		t.Fatalf("the agent lost control: %+v", c)
	}
	if got := b.savedConfig().Targets[0].Notes; got != boardNotes {
		t.Fatalf("saved notes %q", got)
	}
	if out, isErr := call(t, cs, "acquire_control", nil); isErr || !strings.HasSuffix(out, notesAsShown) {
		t.Fatalf("acquire after the change: %v %s", isErr, out)
	}

	// Emptied notes are gone.
	if code, raw := setNotes(t, b, "", ""); code != http.StatusOK {
		t.Fatalf("emptying the notes: %d %s", code, raw)
	}
	if out, isErr := call(t, cs, "status", nil); isErr || strings.Contains(out, "otes") {
		t.Fatalf("status without notes: %v %s", isErr, out)
	}
}

// The device editor sends every setting, also those the file leaves out
// because they have their usual value. That is no change of the board, so
// it keeps running; a setting that does differ still rebuilds it.
func TestTheEditorsDefaultsAreNoChange(t *testing.T) {
	yes, no := true, false
	saved := config.Target{
		Name: "board-01",
		Consoles: []config.Console{
			{Name: "uart0", Driver: "serial", Port: "COM8", Newline: `\r`,
				Login: &config.Login{PasswordPrompt: "Password: $", Password: "secret"}},
			{Name: "shell", Driver: "ssh", Address: "board", User: "root", Newline: `\r`},
		},
		Probe: &config.Probe{Driver: "jlink", Device: "nRF54L10_M33", Interface: "SWD"},
	}
	// sent is saved as the editor sends it back, changed by edit.
	sent := func(edit func(*config.Target)) config.Target {
		tc := saved
		tc.Consoles = append([]config.Console{}, saved.Consoles...)
		c := &tc.Consoles[0]
		c.Baud, c.DataBits, c.Parity, c.StopBits = 115200, 8, "none", "1"
		c.Login = &config.Login{PasswordPrompt: "Password: $", Password: "secret", PasswordSet: true}
		p := *saved.Probe
		p.Speed, p.RTT = 4000, &yes
		tc.Probe, tc.Notes, tc.Agents, tc.ShareRevision = &p, boardNotes, "operate", "0123"
		edit(&tc)
		return tc
	}
	before := saved.Consoles[0]
	if !sameButSettings(saved, sent(func(*config.Target) {})) {
		t.Error("the values the editor fills in count as a change")
	}
	if saved.Consoles[0].Baud != before.Baud || saved.Consoles[0].Login.PasswordSet || saved.Probe.Speed != 0 || saved.Probe.RTT != nil {
		t.Errorf("comparing changed the saved device: %+v %+v", saved.Consoles[0], saved.Probe)
	}
	for what, edit := range map[string]func(*config.Target){
		"baud rate":   func(tc *config.Target) { tc.Consoles[0].Baud = 9600 },
		"data bits":   func(tc *config.Target) { tc.Consoles[0].DataBits = 7 },
		"parity":      func(tc *config.Target) { tc.Consoles[0].Parity = "even" },
		"stop bits":   func(tc *config.Target) { tc.Consoles[0].StopBits = "2" },
		"password":    func(tc *config.Target) { tc.Consoles[0].Login.Password = "other" },
		"probe speed": func(tc *config.Target) { tc.Probe.Speed = 1000 },
		"RTT":         func(tc *config.Target) { tc.Probe.RTT = &no },
		"probe":       func(tc *config.Target) { tc.Probe = nil },
		"description": func(tc *config.Target) { tc.Description = "other" },
	} {
		if sameButSettings(saved, sent(edit)) {
			t.Errorf("a changed %s does not count as a change", what)
		}
	}
	// OpenOCD's script has a speed of its own: 0 is not 4000 there.
	ocd := config.Target{Name: "b", Probe: &config.Probe{Driver: "openocd", Target: "target/stm32f4x.cfg"}}
	fast := ocd
	fast.Probe = &config.Probe{Driver: "openocd", Target: "target/stm32f4x.cfg", Speed: 4000}
	if sameButSettings(ocd, fast) {
		t.Error("an OpenOCD speed of 4000 counts as none")
	}
}

// Notes survive a change that does rebuild the board.
func TestNotesSurviveARebuild(t *testing.T) {
	b := newDisconnectedBench(t, withNotes)
	code, raw := b.do("GET", "/api/v1/admin/targets/board-01", "", nil)
	var device map[string]any
	if err := json.Unmarshal([]byte(raw), &device); code != http.StatusOK || err != nil {
		t.Fatalf("device: %d %s", code, raw)
	}
	device["description"] = "a board with another description"
	if code, raw := b.do("PUT", "/api/v1/admin/targets/board-01", "", device); code != http.StatusOK {
		t.Fatalf("saving: %d %s", code, raw)
	}
	if code, body := b.rest("GET", notesPath, humanSecret, nil); code != http.StatusOK || body["notes"] != boardNotes {
		t.Fatalf("notes: %d %v", code, body)
	}
}

// An agent of another hub gets the notes of the hub that has the board.
func TestNotesReachAgentsOfOtherHubs(t *testing.T) {
	mb := newMeshBenches(t, line3, map[string]func(*config.Config, *fakedev.Device){"lab-c": withNotes})
	a := mb.hub("lab-a")
	cs := a.mcp(agentSecret)
	args := map[string]any{"target": "lab-c/board-01"}
	for _, tool := range []string{"acquire_control", "status"} {
		if out, isErr := call(t, cs, tool, args); isErr || !strings.HasSuffix(out, notesAsShown) {
			t.Fatalf("%s: %v %s", tool, isErr, out)
		}
	}
	out, isErr := call(t, cs, "list_targets", map[string]any{"hub": "lab-c"})
	if isErr || strings.Contains(out, "eFuses") || !strings.Contains(out, `"has_notes": true`) {
		t.Fatalf("list_targets: %v %s", isErr, out)
	}
	if code, body := a.rest("GET", "/api/v1/targets/lab-c%2Fboard-01/notes", agentSecret, nil); code != http.StatusOK || body["notes"] != boardNotes {
		t.Fatalf("REST notes: %d %v", code, body)
	}
}
