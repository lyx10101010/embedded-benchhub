//go:build !windows

package app

import (
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/lyx10101010/embedded-benchhub/internal/api"
	"github.com/lyx10101010/embedded-benchhub/internal/audit"
	"github.com/lyx10101010/embedded-benchhub/internal/config"
	"github.com/lyx10101010/embedded-benchhub/internal/fakedev"
	"github.com/lyx10101010/embedded-benchhub/internal/target"
)

const healthPath = "/api/v1/admin/health"

// alwaysRecheck makes a known problem be looked at again on every request.
func alwaysRecheck(t *testing.T) {
	was := recheckFolders
	recheckFolders = 0
	t.Cleanup(func() { recheckFolders = was })
}

// inOneFolder keeps the configuration, logs and uploads in one folder, as
// an unpacked benchhub does.
func inOneFolder(cfg *config.Config, _ *fakedev.Device) {
	cfg.LogDir = "logs"
}

// readOnly takes the right to write from the folders, and gives it back
// with the returned function, or when the test ends.
func readOnly(t *testing.T, dirs ...string) (restore func()) {
	t.Helper()
	if os.Getuid() == 0 {
		t.Skip("root may write anywhere")
	}
	restore = func() {
		for _, d := range dirs {
			_ = os.Chmod(d, 0o700)
		}
	}
	t.Cleanup(restore)
	for _, d := range dirs {
		if err := os.Chmod(d, 0o500); err != nil {
			t.Fatal(err)
		}
	}
	return restore
}

// A copy of benchhub in a folder its account may not write starts and
// shows its devices. The owner is told at once, not when something fails
// to save, and not any more once the folder is put right.
func TestTheOwnerLearnsOfAnUnwritableFolder(t *testing.T) {
	alwaysRecheck(t)
	b := newDisconnectedBench(t, inOneFolder)
	home := filepath.Dir(b.app.cfg.Path)
	if h := b.app.Health(); len(h.Folders) != 0 {
		t.Fatalf("a writable folder: %+v", h)
	}
	if code, raw := b.raw("GET", healthPath, humanSecret); code != http.StatusOK || strings.TrimSpace(raw) != `{"folders":[]}` {
		t.Fatalf("health of a writable folder: %d %s", code, raw)
	}
	restore := readOnly(t, home, filepath.Join(home, "logs"), filepath.Join(home, "uploads"))

	// As a start in such a folder does.
	b.app.checkFolders()
	h := b.app.Health()
	if len(h.Folders) != 1 {
		t.Fatalf("one folder and those inside it are one problem: %+v", h)
	}
	p := h.Folders[0]
	if p.Path != home || !slices.Equal(p.Loses, []string{api.LosesSettings, api.LosesLogs, api.LosesUploads}) || p.Error != "permission denied" {
		t.Fatalf("problem: %+v", p)
	}
	if !strings.Contains(b.log.String(), "cannot write") {
		t.Fatalf("the run log does not say it: %s", b.log.String())
	}
	if code, raw := b.raw("GET", healthPath, agentSecret); code != http.StatusForbidden || strings.Contains(raw, home) {
		t.Fatalf("health for an agent: %d %s", code, raw)
	}

	restore()
	if h := b.app.Health(); len(h.Folders) != 0 {
		t.Fatalf("after the folder is put right: %+v", h)
	}
}

// A benchhub that cannot write anywhere still starts, with its devices:
// the page is where the owner reads what is wrong.
func TestBenchhubStartsInAnUnwritableFolder(t *testing.T) {
	alwaysRecheck(t)
	home := t.TempDir()
	cfg := &config.Config{Path: filepath.Join(home, "benchhub.yaml"), Listen: "127.0.0.1:0", LogDir: "logs", Owner: benchOwner(), Agents: benchAgents()}
	cfg.Targets = []config.Target{{Name: "board-01", Consoles: []config.Console{{Name: "uart0", Driver: "serial", Port: "/dev/none", Baud: 115200}}}}
	restore := readOnly(t, home)
	a, err := New(cfg, "test", nil)
	if err != nil {
		t.Fatalf("benchhub does not start: %v", err)
	}
	t.Cleanup(a.Close)
	if h := a.Health(); len(h.Folders) != 1 || h.Folders[0].Path != home || len(h.Folders[0].Loses) != 3 {
		t.Fatalf("health: %+v", h)
	}
	tg, _ := a.Registry.Get("board-01")
	restore()
	tg.Events().Add(target.Event{Kind: "note", Detail: "written"})
	if entries, err := a.LogFor("board-01").Read(audit.Query{}); err != nil || len(entries) != 1 {
		t.Fatalf("the log after the folder is put right: %+v, %v", entries, err)
	}
	if h := a.Health(); len(h.Folders) != 0 {
		t.Fatalf("health after the folder is put right: %+v", h)
	}
}

// A save that fails says that the bench is at fault, and has the folders
// checked, although they were fine at the start.
func TestAFailedSaveSaysTheFolderCannotBeWritten(t *testing.T) {
	alwaysRecheck(t)
	b := newDisconnectedBench(t, inOneFolder)
	home := filepath.Dir(b.app.cfg.Path)
	restore := readOnly(t, home, filepath.Join(home, "uploads"))
	want := "benchhub cannot write to its own folder " + home

	code, raw := setNotes(t, b, "a note", humanSecret)
	if code != http.StatusInternalServerError || !strings.Contains(raw, `"code":"folder_not_writable"`) || !strings.Contains(raw, "saving configuration: "+want) {
		t.Fatalf("saving notes: %d %s", code, raw)
	}
	if h := b.app.Health(); len(h.Folders) != 1 || h.Folders[0].Path != home || !slices.Equal(h.Folders[0].Loses, []string{api.LosesSettings, api.LosesUploads}) {
		t.Fatalf("health after a failed save: %+v", h)
	}
	code, raw = b.do("POST", "/api/v1/targets/board-01/files?name=fw.bin", agentSecret, []byte("firmware"))
	if code != http.StatusInternalServerError || !strings.Contains(raw, `"code":"folder_not_writable"`) {
		t.Fatalf("an agent's upload: %d %s", code, raw)
	}

	restore()
	if code, raw := setNotes(t, b, "a note", humanSecret); code != http.StatusOK {
		t.Fatalf("saving notes after the folder is put right: %d %s", code, raw)
	}
	if h := b.app.Health(); len(h.Folders) != 0 {
		t.Fatalf("after the folder is put right: %+v", h)
	}
}

// Whoever reads a log that is not being written learns so: otherwise a
// missing line passes for a silent board.
func TestReadingALogThatCannotBeWritten(t *testing.T) {
	alwaysRecheck(t)
	b := newDisconnectedBench(t, inOneFolder)
	logs := filepath.Join(filepath.Dir(b.app.cfg.Path), "logs")
	if err := os.MkdirAll(filepath.Join(logs, "board-01"), 0o700); err != nil {
		t.Fatal(err)
	}
	restore := readOnly(t, filepath.Join(logs, "board-01"))
	tg, _ := b.app.Registry.Get("board-01")
	tg.Events().Add(target.Event{Kind: "note", Detail: "not written"})

	const warning = "warning: the session log is not being written, so entries are missing: "
	cs := b.mcp(agentSecret)
	if out, isErr := call(t, cs, "get_log", nil); isErr || !strings.HasPrefix(out, warning) || !strings.HasSuffix(out, "\nno entries") {
		t.Fatalf("get_log: %v %s", isErr, out)
	}
	// The folder of all logs can be written, so only the log's own error
	// tells.
	if h := b.app.Health(); len(h.Folders) != 1 || h.Folders[0].Path != filepath.Join(logs, "board-01") || !slices.Equal(h.Folders[0].Loses, []string{api.LosesLogs}) {
		t.Fatalf("health: %+v", h)
	}

	restore()
	tg.Events().Add(target.Event{Kind: "note", Detail: "written"})
	if out, isErr := call(t, cs, "get_log", nil); isErr || strings.Contains(out, "warning") || !strings.Contains(out, "written") {
		t.Fatalf("get_log after the folder is put right: %v %s", isErr, out)
	}
	if h := b.app.Health(); len(h.Folders) != 0 {
		t.Fatalf("health after the folder is put right: %+v", h)
	}
}
