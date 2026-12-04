//go:build !windows

package app

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/lyx10101010/embedded-benchhub/internal/fakedev"
	"github.com/lyx10101010/embedded-benchhub/internal/update"
	"github.com/lyx10101010/embedded-benchhub/internal/update/updatetest"
)

// updateBench is a bench that runs release v0.1.0 from a program file in a
// temporary folder, with GitHub replaced by a fake that has v0.2.0.
type updateBench struct {
	*emptyBench
	gh        *updatetest.Server
	exe       string
	restarted chan []string
}

func newUpdateBench(t *testing.T, version string) *updateBench {
	t.Helper()
	b := &updateBench{emptyBench: newEmptyBenchVersion(t, version), restarted: make(chan []string, 1)}
	b.gh = updatetest.New(t, "v0.2.0", []byte("benchhub v0.2.0"))
	b.exe = filepath.Join(t.TempDir(), "benchhub")
	if err := os.WriteFile(b.exe, []byte("benchhub "+version), 0o755); err != nil {
		t.Fatal(err)
	}
	b.app.upd.mu.Lock()
	b.app.upd.client = b.gh.Client()
	b.app.upd.mu.Unlock()
	b.app.EnableSelfUpdate(b.exe, func(reconnect []string) { b.restarted <- reconnect })
	return b
}

func (b *updateBench) program() string {
	data, err := os.ReadFile(b.exe)
	if err != nil {
		return "<" + err.Error() + ">"
	}
	return string(data)
}

func TestUpdateToTheLatestRelease(t *testing.T) {
	b := newUpdateBench(t, "v0.1.0")
	dev, err := fakedev.New(0)
	if err != nil {
		t.Skipf("no pty: %v", err)
	}
	defer dev.Close()
	b.json("POST", "/api/v1/admin/targets", "", map[string]any{"name": "router-01", "consoles": []map[string]any{{
		"name": "uart0", "port": dev.Path, "baud": 115200,
	}}}, 201)
	b.json("POST", "/api/v1/admin/targets", "", map[string]any{"name": "spare", "consoles": []map[string]any{{
		"name": "uart0", "port": "/dev/null-spare", "baud": 115200,
	}}}, 201)
	b.json("POST", "/api/v1/targets/router-01/connect", "", nil, 200)

	st := b.json("GET", "/api/v1/admin/update", "", nil, 200)
	if st["version"] != "v0.1.0" || st["newer"] != false || st["daily"] != true || st["checked"] != nil {
		t.Fatalf("before a check: %v", st)
	}
	st = b.json("POST", "/api/v1/admin/update/check", "", nil, 200)
	if st["latest"] != "v0.2.0" || st["newer"] != true || st["can_install"] != true ||
		st["release_url"] != "https://example.invalid/releases/v0.2.0" || st["checked"] == nil {
		t.Fatalf("after a check: %v", st)
	}

	st = b.json("POST", "/api/v1/admin/update/install", "", nil, 200)
	if st["installing"] != true {
		t.Fatalf("install: %v", st)
	}
	if got := b.program(); got != "benchhub v0.2.0" {
		t.Errorf("the program is %q after the update", got)
	}
	if old, _ := os.ReadFile(update.OldPath(b.exe)); string(old) != "benchhub v0.1.0" {
		t.Errorf("the old program is %q", old)
	}
	select {
	case names := <-b.restarted:
		if !slices.Equal(names, []string{"router-01"}) {
			t.Errorf("restart reconnects %v, want the connected device only", names)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("benchhub did not restart after the update")
	}
	if status, body := b.call("POST", "/api/v1/admin/update/install", "", nil); status != 409 {
		t.Errorf("a second install while restarting: %d %s", status, body)
	}
}

// TestUpdateIsRefused covers the denial paths: only administrators (the
// bench PC's own browser or an admin user) may check or install, a
// development build and a release that fails its checksum are not
// installed, and nothing restarts then.
func TestUpdateIsRefused(t *testing.T) {
	b := newUpdateBench(t, "v0.1.0")
	// None of the harness users is an administrator.
	for role, secret := range map[string]string{"agent": agentSecret, "human": humanSecret, "viewer": viewerSecret} {
		for _, ep := range []struct{ method, path string }{
			{"GET", "/api/v1/admin/update"}, {"POST", "/api/v1/admin/update/check"}, {"POST", "/api/v1/admin/update/install"},
		} {
			if status, _ := b.call(ep.method, ep.path, secret, nil); status != 403 {
				t.Errorf("%s: %s %s answered %d, want 403", role, ep.method, ep.path, status)
			}
		}
	}
	if status, _ := b.call("POST", "/api/v1/admin/update/install", "not-a-token", nil); status != 401 {
		t.Errorf("unknown token: install answered %d, want 401", status)
	}

	// Installing needs a check that found a newer release.
	if status, body := b.call("POST", "/api/v1/admin/update/install", "", nil); status != 409 || !strings.Contains(string(body), "cannot_update") {
		t.Errorf("install before a check: %d %s", status, body)
	}

	// A download that does not match SHA256SUMS changes nothing.
	b.gh.SetSums(strings.Repeat("0", 64) + "  " + update.AssetName("v0.2.0", runtime.GOOS, runtime.GOARCH) + "\n")
	b.json("POST", "/api/v1/admin/update/check", "", nil, 200)
	status, body := b.call("POST", "/api/v1/admin/update/install", "", nil)
	if status != 502 || !strings.Contains(string(body), "update_failed") {
		t.Errorf("checksum mismatch: %d %s", status, body)
	}
	if got := b.program(); got != "benchhub v0.1.0" {
		t.Errorf("the program is %q after a failed update", got)
	}
	select {
	case <-b.restarted:
		t.Error("benchhub restarted after a failed update")
	case <-time.After(500 * time.Millisecond):
	}
	if st := b.json("GET", "/api/v1/admin/update", "", nil, 200); st["installing"] == true || st["can_install"] != true {
		t.Errorf("after a failed update the next try is not offered: %v", st)
	}
}

func TestADevelopmentBuildDoesNotInstallReleases(t *testing.T) {
	b := newUpdateBench(t, "fd92771-dirty")
	st := b.json("POST", "/api/v1/admin/update/check", "", nil, 200)
	why, _ := st["why_not"].(string)
	if st["latest"] != "v0.2.0" || st["can_install"] != false || !strings.Contains(why, "development build") {
		t.Fatalf("development build: %v", st)
	}
	if status, _ := b.call("POST", "/api/v1/admin/update/install", "", nil); status != 409 {
		t.Errorf("install on a development build answered %d, want 409", status)
	}
	if got := b.program(); got != "benchhub fd92771-dirty" {
		t.Errorf("the program is %q", got)
	}
}

// A build made locally from a release, such as one being tried out before
// it is released, updates to the next release like that release would.
func TestALocalBuildUpdatesToTheNextRelease(t *testing.T) {
	b := newUpdateBench(t, "v0.1.0-2-gabc1234")
	st := b.json("POST", "/api/v1/admin/update/check", "", nil, 200)
	if st["latest"] != "v0.2.0" || st["newer"] != true || st["can_install"] != true {
		t.Fatalf("a local build of v0.1.0: %v", st)
	}
	b.json("POST", "/api/v1/admin/update/install", "", nil, 200)
	if got := b.program(); got != "benchhub v0.2.0" {
		t.Errorf("the program is %q after the update", got)
	}

	// One made after the latest release is not replaced by it.
	b = newUpdateBench(t, "v0.2.0-1-gabc1234")
	st = b.json("POST", "/api/v1/admin/update/check", "", nil, 200)
	if st["newer"] != false || st["can_install"] != false {
		t.Fatalf("a local build of v0.2.0: %v", st)
	}
	if status, _ := b.call("POST", "/api/v1/admin/update/install", "", nil); status != 409 {
		t.Errorf("install over a later local build answered %d, want 409", status)
	}
}

func TestUpdateNeedsAWayToRestart(t *testing.T) {
	b := newEmptyBenchVersion(t, "v0.1.0")
	gh := updatetest.New(t, "v0.2.0", []byte("x"))
	b.app.upd.mu.Lock()
	b.app.upd.client = gh.Client()
	b.app.upd.mu.Unlock()
	st := b.json("POST", "/api/v1/admin/update/check", "", nil, 200)
	if why, _ := st["why_not"].(string); st["can_install"] != false || why == "" {
		t.Errorf("without EnableSelfUpdate: %v", st)
	}
}

// TestDailyUpdateCheck checks that benchhub asks GitHub in the background
// unless Settings turned it off.
func TestDailyUpdateCheck(t *testing.T) {
	b := newUpdateBench(t, "v0.1.0")
	b.app.upd.mu.Lock()
	b.app.upd.first, b.app.upd.every = 10*time.Millisecond, 20*time.Millisecond
	b.app.upd.mu.Unlock()
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	go b.app.updateLoop(ctx)
	deadline := time.Now().Add(3 * time.Second)
	for b.gh.Asked() == 0 && time.Now().Before(deadline) {
		time.Sleep(10 * time.Millisecond)
	}
	if st := b.json("GET", "/api/v1/admin/update", "", nil, 200); st["newer"] != true {
		t.Fatalf("after the background check: %v", st)
	}

	st := b.json("PATCH", "/api/v1/admin/settings", "", map[string]any{"update_check": false}, 200)
	if st["update_check"] != false {
		t.Fatalf("settings after turning the check off: %v", st)
	}
	if saved, err := os.ReadFile(b.path); err != nil || !strings.Contains(string(saved), "update_check: \"off\"") && !strings.Contains(string(saved), "update_check: off") {
		t.Errorf("not saved: %s", saved)
	}
	time.Sleep(50 * time.Millisecond)
	before := b.gh.Asked()
	time.Sleep(200 * time.Millisecond)
	if after := b.gh.Asked(); after != before {
		t.Errorf("benchhub asked GitHub %d more times with the check off", after-before)
	}
	var upd map[string]any
	_, data := b.call("GET", "/api/v1/admin/update", "", nil)
	_ = json.Unmarshal(data, &upd)
	if upd["daily"] != false {
		t.Errorf("status says the daily check is on: %v", upd)
	}
}

func TestDevicesConnectAgainAfterARestart(t *testing.T) {
	b := newEmptyBench(t)
	dev, err := fakedev.New(0)
	if err != nil {
		t.Skipf("no pty: %v", err)
	}
	defer dev.Close()
	b.json("POST", "/api/v1/admin/targets", "", map[string]any{"name": "router-01", "consoles": []map[string]any{{
		"name": "uart0", "port": dev.Path, "baud": 115200,
	}}}, 201)
	b.app.ConnectAgain([]string{"router-01", "removed-since"})
	tg, err := b.app.Registry.Get("router-01")
	if err != nil {
		t.Fatal(err)
	}
	waitConnected(t, tg.Status)
}
