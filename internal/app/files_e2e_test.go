//go:build !windows

package app

import (
	"bytes"
	"crypto/md5"
	"encoding/hex"
	"encoding/json"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/lyx10101010/embedded-benchhub/internal/config"
	"github.com/lyx10101010/embedded-benchhub/internal/fakedev"
	"github.com/lyx10101010/embedded-benchhub/internal/fakessh"
)

// withSSHShell gives board-01 a second console, "shell", reached over SSH
// on a fake Linux board whose commands run in a new directory, which it
// returns.
func withSSHShell(t *testing.T) (func(*config.Config, *fakedev.Device), string) {
	t.Helper()
	dir := t.TempDir()
	srv, err := fakessh.StartWith(fakessh.Options{User: "root", Password: "board-pw", ExecDir: dir})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(srv.Close)
	return func(cfg *config.Config, _ *fakedev.Device) {
		cfg.Targets[0].Consoles = append(cfg.Targets[0].Consoles, config.Console{
			Name: "shell", Driver: config.DriverSSH, Address: srv.Addr, User: "root", Password: "board-pw",
		})
	}, dir
}

// newFilesBench is a connected bench whose board has a serial console
// "uart0" and an SSH console "shell".
func newFilesBench(t *testing.T) (*bench, string) {
	t.Helper()
	setup, dir := withSSHShell(t)
	b := newBench(t, setup)
	tg, _ := b.app.Registry.Get("board-01")
	shell, _ := tg.Console("shell")
	deadline := time.Now().Add(3 * time.Second)
	for !shell.Status().Connected {
		if time.Now().After(deadline) {
			t.Fatalf("the SSH console never connected: %+v", shell.Status())
		}
		time.Sleep(10 * time.Millisecond)
	}
	return b, dir
}

// getFile calls the REST get endpoint and returns the status, the body
// and the md5 header.
func (b *bench) getFile(secret, console string, body any) (int, []byte, string) {
	b.t.Helper()
	j, _ := json.Marshal(body)
	req, _ := http.NewRequest("POST", b.srv.URL+"/api/v1/targets/board-01/consoles/"+console+"/get", bytes.NewReader(j))
	req.Header.Set("Authorization", "Bearer "+secret)
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		b.t.Fatal(err)
	}
	defer resp.Body.Close()
	data, _ := io.ReadAll(resp.Body)
	return resp.StatusCode, data, resp.Header.Get("Benchhub-Md5")
}

// The reason for this feature: an agent that has to put a fixed program
// on a Linux board served it over HTTP for the board to wget.
func TestAgentCopiesFilesToAndFromALinuxBoard(t *testing.T) {
	b, dir := newFilesBench(t)
	agent := b.mcp(agentSecret)
	names, instructions := b.toolNames()
	if !has(names, "console_put_file") || !has(names, "console_get_file") || !strings.Contains(instructions, "console_put_file") {
		t.Fatalf("a bench with an SSH console does not offer the file tools: %v", names)
	}
	path := filepath.Join(dir, "etc", "app.conf")
	if err := os.Mkdir(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}

	// Without control of the console, as console_exec.
	if out, isErr := call(t, agent, "console_put_file", map[string]any{"target": "board-01", "path": path, "content": "x"}); !isErr || !strings.Contains(out, "[not_holder]") {
		t.Fatalf("without control: %s", out)
	}
	if out, isErr := call(t, agent, "acquire_control", map[string]any{"target": "board-01", "consoles": []string{"shell"}}); isErr {
		t.Fatal(out)
	}
	tg, _ := b.app.Registry.Get("board-01")
	uart, _ := tg.Console("uart0")
	shell, _ := tg.Console("shell")
	_, uartEnd := uart.Ring().Bounds()
	_, shellEnd := shell.Ring().Bounds()

	// No console named: the board's SSH console is used.
	out, isErr := call(t, agent, "console_put_file", map[string]any{"target": "board-01", "path": path, "content": "port=1883\n"})
	if isErr || !strings.Contains(out, "wrote "+path+": 10 bytes") {
		t.Fatalf("put: %s", out)
	}
	if got, _ := os.ReadFile(path); string(got) != "port=1883\n" {
		t.Fatalf("on the board: %q", got)
	}
	out, isErr = call(t, agent, "console_get_file", map[string]any{"target": "board-01", "path": path})
	if isErr || !strings.HasSuffix(out, "\nport=1883\n") {
		t.Fatalf("get: %s", out)
	}
	bin := filepath.Join(dir, "app")
	out, isErr = call(t, agent, "console_put_file", map[string]any{"target": "board-01", "console": "shell", "path": bin, "content_base64": "AAH/", "mode": "755"})
	if isErr {
		t.Fatalf("put a binary: %s", out)
	}
	if fi, err := os.Stat(bin); err != nil || fi.Mode().Perm() != 0o755 {
		t.Fatalf("binary: %v %v", fi, err)
	}
	out, isErr = call(t, agent, "console_get_file", map[string]any{"target": "board-01", "path": bin})
	if isErr || !strings.Contains(out, "not text; base64:\nAAH/") {
		t.Fatalf("get a binary: %s", out)
	}

	// Nothing showed on the consoles, and the timeline says what happened.
	if _, end := shell.Ring().Bounds(); end != shellEnd {
		t.Fatalf("the shell got output")
	}
	if _, end := uart.Ring().Bounds(); end != uartEnd {
		t.Fatalf("the serial console got output")
	}
	evs, _ := tg.Events().Since(0)
	var timeline []string
	for _, e := range evs {
		if e.Kind == "transfer" {
			timeline = append(timeline, e.Actor.Name+": "+e.Detail)
		}
	}
	if len(timeline) != 4 || !strings.HasPrefix(timeline[0], "claude: put "+path) || !strings.HasPrefix(timeline[1], "claude: got "+path) {
		t.Fatalf("timeline: %q", timeline)
	}

	// Refusals.
	big := filepath.Join(dir, "big.log")
	if err := os.WriteFile(big, make([]byte, 70<<10), 0o644); err != nil {
		t.Fatal(err)
	}
	for _, c := range []struct {
		tool string
		args map[string]any
		want string
	}{
		{"console_put_file", map[string]any{"console": "uart0", "path": path, "content": "x"}, "[unsupported]"},
		{"console_put_file", map[string]any{"path": "app.conf", "content": "x"}, "absolute path"},
		{"console_put_file", map[string]any{"path": path}, "give the file"},
		{"console_put_file", map[string]any{"path": path, "content": "x", "file_id": "0123456789abcdef"}, "one of"},
		{"console_put_file", map[string]any{"path": filepath.Join(dir, "none", "f"), "content": "x"}, "[file_failed]"},
		{"console_get_file", map[string]any{"path": filepath.Join(dir, "none")}, "no such file"},
		{"console_get_file", map[string]any{"path": big}, "over HTTP"},
		{"console_get_file", map[string]any{"path": big, "max_bytes": 2 << 20}, "at most"},
	} {
		c.args["target"] = "board-01"
		if out, isErr := call(t, agent, c.tool, c.args); !isErr || !strings.Contains(out, c.want) {
			t.Errorf("%s %v: %s", c.tool, c.args, out)
		}
	}
	if out, isErr := call(t, agent, "console_get_file", map[string]any{"target": "board-01", "path": big, "max_bytes": 1 << 20}); isErr || !strings.Contains(out, "71680 bytes") {
		t.Errorf("a raised limit: %.100s", out)
	}
}

// People and scripts copy files over REST: a file uploaded first goes to
// a path, and a file of the board comes back as the body.
func TestFilesOverREST(t *testing.T) {
	b, dir := newFilesBench(t)
	data := append(bytes.Repeat([]byte("app "), 1000), 0, 1, 2)
	sum := md5.Sum(data)
	code, id := b.upload(humanSecret, "app.new", data)
	if code != http.StatusCreated {
		t.Fatalf("upload: %d", code)
	}
	path := filepath.Join(dir, "app")
	// The owner takes the free console on the fly, as typing does.
	code, res := b.rest("POST", "/api/v1/targets/board-01/consoles/shell/put", humanSecret, map[string]any{"file_id": id, "path": path, "mode": "0755"})
	if code != http.StatusOK || res["md5"] != hex.EncodeToString(sum[:]) || res["bytes"] != float64(len(data)) {
		t.Fatalf("put: %d %v", code, res)
	}
	code, body, md := b.getFile(humanSecret, "shell", map[string]any{"path": path})
	if code != http.StatusOK || !bytes.Equal(body, data) || md != hex.EncodeToString(sum[:]) {
		t.Fatalf("get: %d %d bytes, md5 %s", code, len(body), md)
	}
	// An agent that does not hold the console, a file too large, a
	// serial console.
	if code, res := b.rest("POST", "/api/v1/targets/board-01/consoles/shell/put", agentSecret, map[string]any{"file_id": id, "path": path}); code != http.StatusConflict || res["code"] != "held" {
		t.Fatalf("agent put: %d %v", code, res)
	}
	if code, body, _ := b.getFile(humanSecret, "shell", map[string]any{"path": path, "max_bytes": 10}); code != http.StatusBadRequest || !strings.Contains(string(body), "more than 10") {
		t.Fatalf("too large: %d %s", code, body)
	}
	if code, body, _ := b.getFile(humanSecret, "uart0", map[string]any{"path": path}); code != http.StatusNotImplemented || !strings.Contains(string(body), `"unsupported"`) {
		t.Fatalf("serial console: %d %s", code, body)
	}
	if code, res := b.rest("POST", "/api/v1/targets/board-01/consoles/shell/put", humanSecret, map[string]any{"file_id": "0123456789abcdef", "path": path}); code != http.StatusNotFound {
		t.Fatalf("unknown upload: %d %v", code, res)
	}
}

// The file tools are only offered where a board has an SSH console.
func TestFileToolsNeedAnSSHConsole(t *testing.T) {
	b := newBench(t)
	names, instructions := b.toolNames()
	if has(names, "console_put_file") || strings.Contains(instructions, "console_put_file") {
		t.Fatalf("file tools without an SSH console: %v", names)
	}
}

// An agent copies files to and from a Linux board two hubs away, over MCP
// and over REST: the file comes back through both links unchanged.
func TestMeshAgentCopiesFiles(t *testing.T) {
	setup, dir := withSSHShell(t)
	mb := newMeshBenches(t, line3, map[string]func(*config.Config, *fakedev.Device){"lab-c": setup})
	a, c := mb.hub("lab-a"), mb.hub("lab-c")
	cs := a.mcp(agentSecret)
	const tgt = "lab-c/board-01"
	eventually(t, "lab-c's SSH console is open, seen from lab-a", func() bool {
		out, _ := call(t, cs, "status", map[string]any{"target": tgt})
		return strings.Contains(out, `"name": "shell"`) && strings.Contains(out, `"driver": "ssh"`) &&
			strings.Contains(out, `"state": "open"`)
	})
	if out, isErr := call(t, cs, "acquire_control", map[string]any{"target": tgt, "consoles": []string{"shell"}}); isErr {
		t.Fatalf("acquire: %s", out)
	}
	out, isErr := call(t, cs, "console_put_file", map[string]any{"target": tgt, "path": dir + "/motd", "content": "two hops\n"})
	if isErr || !strings.HasPrefix(out, "wrote "+dir+"/motd: 9 bytes") {
		t.Fatalf("put: %s", out)
	}
	if got, err := os.ReadFile(filepath.Join(dir, "motd")); err != nil || string(got) != "two hops\n" {
		t.Fatalf("on the board: %q %v", got, err)
	}
	out, isErr = call(t, cs, "console_get_file", map[string]any{"target": tgt, "path": dir + "/motd"})
	if isErr || !strings.HasSuffix(out, "\ntwo hops\n") {
		t.Fatalf("get: %s", out)
	}

	// Over REST the file is the body, and the md5 a header: both pass the
	// links.
	blob := bytes.Repeat([]byte{0, 0xff, 'x', '\n'}, 5000)
	if err := os.WriteFile(filepath.Join(dir, "blob"), blob, 0o644); err != nil {
		t.Fatal(err)
	}
	j, _ := json.Marshal(map[string]any{"path": dir + "/blob"})
	req, _ := http.NewRequest("POST", a.srv.URL+"/api/v1/targets/lab-c%2Fboard-01/consoles/shell/get", bytes.NewReader(j))
	req.Header.Set("Authorization", "Bearer "+agentSecret)
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	data, _ := io.ReadAll(resp.Body)
	resp.Body.Close()
	sum := md5.Sum(blob)
	if resp.StatusCode != http.StatusOK || !bytes.Equal(data, blob) || resp.Header.Get("Benchhub-Md5") != hex.EncodeToString(sum[:]) {
		t.Fatalf("REST get over the mesh: %d, %d bytes, md5 %q", resp.StatusCode, len(data), resp.Header.Get("Benchhub-Md5"))
	}

	// lab-c's timeline names the agent with its hub.
	tg, _ := c.app.Registry.Get("board-01")
	evs, _ := tg.Events().Since(0)
	found := false
	for _, e := range evs {
		found = found || (e.Kind == "transfer" && e.Actor != nil && e.Actor.String() == "agent:claude@lab-a")
	}
	if !found {
		t.Fatalf("lab-c's timeline has no transfer by agent:claude@lab-a: %+v", evs)
	}
}
