//go:build !windows

package app

import (
	"encoding/json"
	"net/http"
	"strings"
	"testing"

	"github.com/lyx10101010/embedded-benchhub/internal/target"
)

// labABoard is lab-a's board-01 as lab-b's REST API names it.
const labABoard = "/api/v1/targets/lab-a%2Fboard-01"

// setGrants replaces the grants of b's board-01, as the device editor's
// Access tab does, and fails the test unless the save gives want.
func setGrants(t *testing.T, b *bench, grants []map[string]any, want int) string {
	t.Helper()
	code, raw := b.do("GET", "/api/v1/admin/targets/board-01", "", nil)
	var device map[string]any
	if err := json.Unmarshal([]byte(raw), &device); code != http.StatusOK || err != nil {
		t.Fatalf("device: %d %s", code, raw)
	}
	acc, _ := device["access"].(map[string]any)
	acc["grants"] = grants
	code, raw = b.do("PUT", "/api/v1/admin/targets/board-01", "", device)
	if code != want {
		t.Fatalf("saving grants %v: %d %s", grants, code, raw)
	}
	return raw
}

// Both hubs have an administrator of the same name, ada. A grant names
// the hub of its user: ada alone is lab-a's ada, and lab-b's ada gets
// the board only through a grant to ada@lab-b (or ada@*).
func TestMeshGrantNamesTheUsersHub(t *testing.T) {
	mb := newMeshBenches(t, [][2]string{{"lab-a", "lab-b"}}, nil)
	a, b := mb.hub("lab-a"), mb.hub("lab-b")
	seen := func() int {
		code, _ := b.rest("GET", labABoard, adminSecret, nil)
		return code
	}

	// The owner's case: manage for ada on lab-a is lab-a's ada only.
	setGrants(t, a, []map[string]any{{"user": adminName, "level": "manage"}}, http.StatusOK)
	if code := seen(); code != http.StatusNotFound {
		t.Fatalf("lab-b's ada sees lab-a/board-01 through lab-a's ada's grant: %d", code)
	}
	// Another hub's ada gets nothing either.
	setGrants(t, a, []map[string]any{{"user": adminName + "@lab-c", "level": "manage"}}, http.StatusOK)
	if code := seen(); code != http.StatusNotFound {
		t.Fatalf("lab-b's ada sees lab-a/board-01 through lab-c's ada's grant: %d", code)
	}
	// name@<this hub> is refused: this hub's ada is granted as ada.
	raw := setGrants(t, a, []map[string]any{{"user": adminName + "@lab-a", "level": "manage"}}, http.StatusBadRequest)
	if !strings.Contains(raw, "is a user of this hub") {
		t.Fatalf("grant to ada@lab-a: %s", raw)
	}

	// Granted as ada@lab-b with manage, lab-b's ada sees, disconnects
	// and connects the board.
	setGrants(t, a, []map[string]any{{"user": adminName + "@lab-b", "level": "manage"}}, http.StatusOK)
	eventually(t, "lab-b's ada sees lab-a/board-01", func() bool { return seen() == http.StatusOK })
	if code, body := b.rest("POST", labABoard+"/disconnect", adminSecret, nil); code != http.StatusOK || body["connected"] != false {
		t.Fatalf("disconnect: %d %v", code, body)
	}
	if code, body := b.rest("POST", labABoard+"/connect", adminSecret, nil); code != http.StatusOK || body["connected"] != true {
		t.Fatalf("connect: %d %v", code, body)
	}
	a.waitConnected()
	if _, body := b.rest("GET", labABoard, adminSecret, nil); body["operate_board"] != true {
		t.Fatalf("status with a whole-board grant: %v", body)
	}

	// A grant limited to consoles makes the board visible but does not
	// let its user connect it; the refusal says why.
	setGrants(t, a, []map[string]any{{"user": adminName + "@lab-b", "level": "manage", "consoles": []string{"uart0"}}}, http.StatusOK)
	code, body := b.rest("POST", labABoard+"/disconnect", adminSecret, nil)
	if msg, _ := body["error"].(string); code != http.StatusForbidden ||
		!strings.Contains(msg, "your grant covers only the consoles uart0; connecting, power and flashing need the whole board") {
		t.Fatalf("console-limited grant disconnects: %d %v", code, body)
	}
	if _, body := b.rest("GET", labABoard, adminSecret, nil); body["operate_board"] != false || body["your_level"] != "manage" {
		t.Fatalf("status with a console-limited grant: %v", body)
	}
	// So does a grant to view.
	setGrants(t, a, []map[string]any{{"user": adminName + "@*", "level": "view"}}, http.StatusOK)
	code, body = b.rest("POST", labABoard+"/disconnect", adminSecret, nil)
	if msg, _ := body["error"].(string); code != http.StatusForbidden ||
		!strings.Contains(msg, "you may only view this device; connecting needs operate on the whole board") {
		t.Fatalf("view grant disconnects: %d %v", code, body)
	}
}

// Connecting with take_over disconnects another profile of the same port;
// when the caller may not operate that one, the refusal is about it, not
// about the board the caller may operate.
func TestMeshTakeOverOfADeviceTheCallerMayNotOperate(t *testing.T) {
	mb := newMeshBenches(t, [][2]string{{"lab-a", "lab-b"}}, nil)
	a, b := mb.hub("lab-a"), mb.hub("lab-b")
	setGrants(t, a, []map[string]any{{"user": adminName + "@lab-b", "level": "manage"}}, http.StatusOK)
	if code, raw := a.do("POST", "/api/v1/admin/targets", "", map[string]any{"name": "board-02", "consoles": []map[string]any{{
		"name": "uart0", "driver": "serial", "port": a.dev.Path, "baud": 57600,
	}}, "access": map[string]any{"default": "view"}}); code != http.StatusOK && code != http.StatusCreated {
		t.Fatalf("adding board-02: %d %s", code, raw)
	}
	ada := target.Actor{Kind: target.KindHuman, Name: adminName, Admin: true}
	if err := board(t, a).Disconnect(t.Context(), ada); err != nil {
		t.Fatal(err)
	}
	other, err := a.app.Registry.Get("board-02")
	if err != nil {
		t.Fatal(err)
	}
	if err := other.Connect(t.Context(), ada, false); err != nil {
		t.Fatal(err)
	}
	eventually(t, "lab-b's ada sees lab-a/board-01", func() bool {
		code, _ := b.rest("GET", labABoard, adminSecret, nil)
		return code == http.StatusOK
	})
	if code, body := b.rest("POST", labABoard+"/connect", adminSecret, nil); code != http.StatusConflict || body["code"] != "in_use" {
		t.Fatalf("connect: %d %v", code, body)
	}
	code, body := b.rest("POST", labABoard+"/connect", adminSecret, map[string]any{"take_over": true})
	if msg, _ := body["error"].(string); code != http.StatusForbidden || !strings.Contains(msg, "which you may not operate; ask someone who may to disconnect it") {
		t.Fatalf("take over: %d %v", code, body)
	}
	if !other.Connected() {
		t.Fatal("board-02 was disconnected")
	}
}
