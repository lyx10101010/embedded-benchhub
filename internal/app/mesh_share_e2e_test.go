//go:build !windows

package app

import (
	"encoding/json"
	"net/http"
	"strings"
	"testing"
)

// labABoard is lab-a's board-01 as lab-b's REST API names it.
const labABoard = "/api/v1/targets/lab-a%2Fboard-01"

// setShare replaces the agents' level and the share of b's board-01, as
// the device editor does, and fails the test unless the save gives want.
// A nil share shares the board with no other hub.
func setShare(t *testing.T, b *bench, agents string, share map[string]any, want int) string {
	t.Helper()
	code, raw := b.do("GET", "/api/v1/admin/targets/board-01", "", nil)
	var device map[string]any
	if err := json.Unmarshal([]byte(raw), &device); code != http.StatusOK || err != nil {
		t.Fatalf("device: %d %s", code, raw)
	}
	if device["share_revision"] == "" || device["share_revision"] == nil {
		t.Fatalf("no share_revision in %s", raw)
	}
	device["agents"] = agents
	if share == nil {
		delete(device, "share")
	} else {
		device["share"] = share
	}
	code, raw = b.do("PUT", "/api/v1/admin/targets/board-01", "", device)
	if code != want {
		t.Fatalf("saving share %v: %d %s", share, code, raw)
	}
	return raw
}

// A board is shared by hub ID. Unshared, another hub's owner and agents
// do not see it at all; shared with lab-b, lab-b's owner gets the level
// and lab-b's agents get at most operate; shared with lab-c only, lab-b
// sees nothing.
func TestMeshShareByHub(t *testing.T) {
	mb := newMeshBenches(t, [][2]string{{"lab-a", "lab-b"}}, nil)
	a, b := mb.hub("lab-a"), mb.hub("lab-b")
	idB := hubIDOf(t, mb.hubs["lab-b"].cfg)
	status := func(secret string) (int, map[string]any) { return b.rest("GET", labABoard, secret, nil) }

	setShare(t, a, "", nil, http.StatusOK)
	for _, secret := range []string{humanSecret, agentSecret} {
		if code, body := status(secret); code != http.StatusNotFound {
			t.Fatalf("an unshared board is visible on lab-b: %d %v", code, body)
		}
	}
	if _, raw := b.do("GET", "/api/v1/targets", humanSecret, nil); strings.Contains(raw, "lab-a/board-01") {
		t.Fatalf("an unshared board is listed on lab-b: %s", raw)
	}

	setShare(t, a, "", map[string]any{"hubs": []map[string]any{{"hub": idB, "level": "manage"}}}, http.StatusOK)
	eventually(t, "lab-b's owner sees lab-a/board-01", func() bool { code, _ := status(humanSecret); return code == http.StatusOK })
	if _, body := status(humanSecret); body["your_level"] != "manage" {
		t.Fatalf("lab-b's owner on a board shared at manage: %v", body)
	}
	if _, body := status(agentSecret); body["your_level"] != "operate" {
		t.Fatalf("lab-b's agent on a board shared at manage: %v", body)
	}
	// The owner of lab-b connects and disconnects the board.
	if code, body := b.rest("POST", labABoard+"/disconnect", humanSecret, nil); code != http.StatusOK || body["connected"] != false {
		t.Fatalf("disconnect: %d %v", code, body)
	}
	if code, body := b.rest("POST", labABoard+"/connect", humanSecret, nil); code != http.StatusOK || body["connected"] != true {
		t.Fatalf("connect: %d %v", code, body)
	}
	a.waitConnected()
	// The share keeps the hub's name as a label, which benchhub fills in.
	eventually(t, "the share is labelled lab-b", func() bool {
		_, raw := a.do("GET", "/api/v1/admin/targets/board-01", "", nil)
		return strings.Contains(raw, `"name":"lab-b"`)
	})

	// At view, lab-b's owner may look and not connect.
	setShare(t, a, "", map[string]any{"hubs": []map[string]any{{"hub": idB, "level": "view"}}}, http.StatusOK)
	code, body := b.rest("POST", labABoard+"/disconnect", humanSecret, nil)
	if msg, _ := body["error"].(string); code != http.StatusForbidden || !strings.Contains(msg, "you may only view this device") {
		t.Fatalf("a view share disconnects: %d %v", code, body)
	}

	// Shared with another hub only, lab-b sees nothing.
	other := "00000000000000000000000000000009"
	setShare(t, a, "", map[string]any{"hubs": []map[string]any{{"hub": other, "level": "manage"}}}, http.StatusOK)
	if code, body := status(humanSecret); code != http.StatusNotFound {
		t.Fatalf("lab-b sees a board shared with another hub: %d %v", code, body)
	}
	// Others covers every hub not named.
	setShare(t, a, "", map[string]any{"others": "operate"}, http.StatusOK)
	if code, body := status(humanSecret); code != http.StatusOK || body["your_level"] != "operate" {
		t.Fatalf("lab-b with others at operate: %d %v", code, body)
	}
	// A share naming this hub itself, or a level that is not one, is
	// refused.
	idA := hubIDOf(t, mb.hubs["lab-a"].cfg)
	setShare(t, a, "", map[string]any{"hubs": []map[string]any{{"hub": idA, "level": "view"}}}, http.StatusBadRequest)
	setShare(t, a, "", map[string]any{"others": "root"}, http.StatusBadRequest)
}

// The agents' level of a board applies to this hub's agents, and caps
// nothing for the owner.
func TestAgentsLevelOfABoard(t *testing.T) {
	b := newBench(t)
	for _, c := range []struct {
		agents     string
		agentCode  int
		agentLevel string
	}{
		{"none", http.StatusNotFound, ""},
		{"view", http.StatusOK, "view"},
		{"", http.StatusOK, "operate"},
	} {
		setShare(t, b, c.agents, nil, http.StatusOK)
		code, body := b.rest("GET", "/api/v1/targets/board-01", agentSecret, nil)
		if code != c.agentCode || (c.agentLevel != "" && body["your_level"] != c.agentLevel) {
			t.Fatalf("agents %q: %d %v", c.agents, code, body)
		}
		if _, body := b.rest("GET", "/api/v1/targets/board-01", humanSecret, nil); body["your_level"] != "manage" {
			t.Fatalf("agents %q: the owner is at %v", c.agents, body["your_level"])
		}
	}
	setShare(t, b, "manage", nil, http.StatusBadRequest)
}

// A save without share_revision keeps the share; one that sends a share
// with a stale revision is refused, so two editors do not undo each
// other.
func TestShareRevision(t *testing.T) {
	b := newBench(t)
	code, raw := b.do("GET", "/api/v1/admin/targets/board-01", "", nil)
	var device map[string]any
	if err := json.Unmarshal([]byte(raw), &device); code != http.StatusOK || err != nil {
		t.Fatalf("device: %d %s", code, raw)
	}
	stale := map[string]any{}
	for k, v := range device {
		stale[k] = v
	}
	setShare(t, b, "view", map[string]any{"others": "view"}, http.StatusOK)
	// The old form, with its old revision, sends the old share.
	stale["agents"] = ""
	if code, body := b.admin("PUT", "/api/v1/admin/targets/board-01", stale); code != http.StatusConflict || body["code"] != "conflict" {
		t.Fatalf("a stale share: %d %v", code, body)
	}
	// Without a revision and without a share, the share stays.
	delete(stale, "share_revision")
	delete(stale, "agents")
	delete(stale, "share")
	stale["description"] = "edited"
	if code, body := b.admin("PUT", "/api/v1/admin/targets/board-01", stale); code != http.StatusOK {
		t.Fatalf("an edit without the share: %d %v", code, body)
	}
	if _, body := b.rest("GET", "/api/v1/targets/board-01", agentSecret, nil); body["your_level"] != "view" {
		t.Fatalf("the agents' level after an edit without it: %v", body)
	}
}

// Connecting with take_over disconnects another profile of the same port;
// when the caller may not operate that one, the refusal is about it, not
// about the board the caller may operate.
func TestMeshTakeOverOfADeviceTheCallerMayNotOperate(t *testing.T) {
	mb := newMeshBenches(t, [][2]string{{"lab-a", "lab-b"}}, nil)
	a, b := mb.hub("lab-a"), mb.hub("lab-b")
	// board-02 is not shared.
	if code, raw := a.do("POST", "/api/v1/admin/targets", "", map[string]any{"name": "board-02", "consoles": []map[string]any{{
		"name": "uart0", "driver": "serial", "port": a.dev.Path, "baud": 57600,
	}}}); code != http.StatusOK && code != http.StatusCreated {
		t.Fatalf("adding board-02: %d %s", code, raw)
	}
	owner, ok := a.app.Auth.Lookup(humanSecret)
	if !ok {
		t.Fatal("lab-a's owner")
	}
	if err := board(t, a).Disconnect(t.Context(), owner.Actor); err != nil {
		t.Fatal(err)
	}
	other, err := a.app.Registry.Get("board-02")
	if err != nil {
		t.Fatal(err)
	}
	if err := other.Connect(t.Context(), owner.Actor, false); err != nil {
		t.Fatal(err)
	}
	eventually(t, "lab-b's owner sees lab-a/board-01", func() bool {
		code, _ := b.rest("GET", labABoard, humanSecret, nil)
		return code == http.StatusOK
	})
	if code, body := b.rest("POST", labABoard+"/connect", humanSecret, nil); code != http.StatusConflict || body["code"] != "in_use" {
		t.Fatalf("connect: %d %v", code, body)
	}
	code, body := b.rest("POST", labABoard+"/connect", humanSecret, map[string]any{"take_over": true})
	if msg, _ := body["error"].(string); code != http.StatusForbidden || !strings.Contains(msg, "which you may not operate; ask someone who may to disconnect it") {
		t.Fatalf("take over: %d %v", code, body)
	}
	if !other.Connected() {
		t.Fatal("board-02 was disconnected")
	}
}

// agentsAt sets what the agents of b may do on board-01, as the device
// editor does, which keeps the board running.
func (b *bench) agentsAt(level string) {
	b.t.Helper()
	setShare(b.t, b, level, nil, http.StatusOK)
}
