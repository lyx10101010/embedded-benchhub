//go:build !windows

package app

import (
	"bytes"
	"encoding/base64"
	"fmt"
	"hash/crc32"
	"io"
	"math/rand"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/lyx10101010/embedded-benchhub/internal/xfer"
)

// image is a firmware-like file: every byte value, no convenient length.
func image(n int) []byte {
	b := make([]byte, n)
	rand.New(rand.NewSource(7)).Read(b)
	return b
}

// inBootloader starts the bench's board and stops it in its bootloader.
func (b *bench) inBootloader() {
	b.t.Helper()
	b.dev.Start()
	if code, body := b.rest("POST", "/api/v1/targets/board-01/control/acquire", humanSecret, nil); code != http.StatusOK {
		b.t.Fatalf("acquire: %d %v", code, body)
	}
	code, body := b.rest("POST", "/api/v1/targets/board-01/consoles/uart0/expect_send", humanSecret,
		map[string]any{"pattern": "Hit any key to stop autoboot", "send": "4", "since": 0, "timeout_ms": 5000})
	if code != http.StatusOK {
		b.t.Fatalf("no autoboot countdown: %d %v", code, body)
	}
	if code, body := b.rest("POST", "/api/v1/targets/board-01/consoles/uart0/expect", humanSecret,
		map[string]any{"pattern": `MT7628 # $`, "since": 0, "timeout_ms": 5000}); code != http.StatusOK {
		b.t.Fatalf("no bootloader prompt: %d %v", code, body)
	}
	if code, body := b.rest("POST", "/api/v1/targets/board-01/control/release", humanSecret, nil); code != http.StatusOK {
		b.t.Fatalf("release: %d %v", code, body)
	}
}

// upload stores a file over HTTP and returns its id.
func (b *bench) upload(secret, name string, data []byte) (int, string) {
	b.t.Helper()
	req, _ := http.NewRequest("POST", b.srv.URL+"/api/v1/targets/board-01/files?name="+name, bytes.NewReader(data))
	req.Header.Set("Authorization", "Bearer "+secret)
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		b.t.Fatal(err)
	}
	defer resp.Body.Close()
	body, _ := io.ReadAll(resp.Body)
	id := ""
	if i := strings.Index(string(body), `"id":"`); i >= 0 {
		id = string(body)[i+6 : i+22]
	}
	return resp.StatusCode, id
}

// The reason for this feature: a board whose network is gone still takes a
// new image through its bootloader's serial download.
func TestAgentSendsAFileToTheBootloader(t *testing.T) {
	for _, c := range []struct{ protocol, command string }{
		{"kermit", "loadb"},
		{"ymodem", "loady 0x80100000"},
	} {
		t.Run(c.protocol, func(t *testing.T) {
			b := newBench(t)
			b.inBootloader()
			cs := b.mcp(agentSecret)
			file := image(20000)
			code, id := b.upload(agentSecret, "openwrt-sysupgrade.img", file)
			if code != http.StatusCreated || id == "" {
				t.Fatalf("upload: %d %q", code, id)
			}
			args := map[string]any{"protocol": c.protocol, "command": c.command, "file_id": id}
			if out, isErr := call(t, cs, "console_send_file", args); !isErr || !strings.Contains(out, "not_holder") {
				t.Fatalf("send without control: %s", out)
			}
			if out, isErr := call(t, cs, "acquire_control", nil); isErr {
				t.Fatal(out)
			}
			out, isErr := call(t, cs, "console_send_file", args)
			if isErr || !strings.Contains(out, "20000 bytes") || !strings.Contains(out, "since=") {
				t.Fatalf("console_send_file: %s", out)
			}
			name, got := b.dev.Loaded()
			if name != "openwrt-sysupgrade.img" || !bytes.Equal(got, file) {
				t.Fatalf("the board has %q with %d bytes (equal: %v)", name, len(got), bytes.Equal(got, file))
			}
			// The agent checks what arrived the way it would on a real board.
			out, isErr = call(t, cs, "console_exec", map[string]any{"cmd": "crc32 0x80100000 0x4e20"})
			if want := fmt.Sprintf("==> %08x", crc32.ChecksumIEEE(file)); isErr || !strings.Contains(out, want) {
				t.Fatalf("crc32 on the board: %s, want %s", out, want)
			}
			tg, _ := b.app.Registry.Get("board-01")
			evs, _ := tg.Events().Since(0)
			found := false
			for _, e := range evs {
				if e.Kind == "transfer" && strings.Contains(e.Detail, "sent openwrt-sysupgrade.img (20000 bytes)") {
					found = true
				}
			}
			if !found {
				t.Fatal("the transfer is not in the timeline")
			}
			if st := tg.Status(); st.Consoles[0].Transfer != nil {
				t.Fatalf("the console still shows a transfer: %+v", st.Consoles[0].Transfer)
			}
		})
	}
}

// Small files can travel inside the tool call, and U-Boot 1.1.3 takes only
// short Kermit packets.
func TestSendFileInlineToAnOldBootloader(t *testing.T) {
	b := newBench(t)
	b.dev.OldKermit = true
	b.inBootloader()
	cs := b.mcp(agentSecret)
	call(t, cs, "acquire_control", nil)
	file := image(3000)
	out, isErr := call(t, cs, "console_send_file", map[string]any{
		"protocol": "kermit", "command": "loadb", "file_name": "u-boot.bin", "content_base64": base64.StdEncoding.EncodeToString(file),
	})
	if isErr {
		t.Fatal(out)
	}
	if _, got := b.dev.Loaded(); !bytes.Equal(got, file) {
		t.Fatalf("the board has %d bytes", len(got))
	}
}

func TestSendFileIsRefused(t *testing.T) {
	b := newBench(t)
	b.inBootloader()
	file := image(60000)
	send := "/api/v1/targets/board-01/consoles/uart0/send"

	b.agentsAt("view")
	if code, _ := b.upload(viewerSecret, "fw.bin", file); code != http.StatusForbidden {
		t.Fatalf("a viewer uploaded: %d", code)
	}
	b.agentsAt("")
	if code, _ := b.upload("", "fw.bin", file); code != http.StatusUnauthorized {
		t.Fatalf("upload without a token: %d", code)
	}
	_, id := b.upload(agentSecret, "fw.bin", file)
	body := map[string]any{"protocol": "kermit", "command": "loadb", "file_id": id}
	b.agentsAt("view")
	if code, got := b.rest("POST", send, viewerSecret, body); code != http.StatusForbidden || got["code"] != "forbidden" {
		t.Fatalf("viewer: %d %v", code, got)
	}
	b.agentsAt("")
	if code, got := b.rest("POST", send, agentSecret, body); code != http.StatusConflict || got["code"] != "not_holder" {
		t.Fatalf("agent without control: %d %v", code, got)
	}
	if code, got := b.rest("POST", send, humanSecret, map[string]any{"protocol": "zmodem", "file_id": id}); code != http.StatusBadRequest {
		t.Fatalf("unknown protocol: %d %v", code, got)
	}
	if code, got := b.rest("POST", send, humanSecret, map[string]any{"protocol": "kermit", "file_id": "0123456789abcdef"}); code != http.StatusNotFound {
		t.Fatalf("unknown file: %d %v", code, got)
	}
	if name, _ := b.dev.Loaded(); name != "" {
		t.Fatal("a refused transfer reached the board")
	}
	if code, got := b.rest("POST", "/api/v1/targets/board-01/control/release", humanSecret, nil); code != http.StatusOK {
		t.Fatalf("release: %d %v", code, got)
	}

	// The agent starts a long transfer; while it runs, the agent's other
	// writes are refused, and a person taking control back stops it.
	if code, got := b.rest("POST", "/api/v1/targets/board-01/control/acquire", agentSecret, nil); code != http.StatusOK {
		t.Fatalf("acquire: %d %v", code, got)
	}
	type reply struct {
		code int
		body map[string]any
	}
	done := make(chan reply, 1)
	go func() {
		code, got := b.rest("POST", send, agentSecret, body)
		done <- reply{code, got}
	}()
	tg, _ := b.app.Registry.Get("board-01")
	deadline := time.Now().Add(5 * time.Second)
	for {
		if tr := tg.Status().Consoles[0].Transfer; tr != nil && tr.Sent > 0 {
			if tr.Total != 60000 || tr.Name != "fw.bin" || tr.Protocol != "kermit" {
				t.Fatalf("progress: %+v", tr)
			}
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("the transfer never started")
		}
		time.Sleep(2 * time.Millisecond)
	}
	if code, got := b.rest("POST", "/api/v1/targets/board-01/consoles/uart0/write", agentSecret, map[string]any{"data": "x"}); code != http.StatusConflict || got["code"] != "transfer_running" {
		t.Fatalf("typing into a transfer: %d %v", code, got)
	}
	if code, got := b.rest("POST", send, agentSecret, body); code != http.StatusConflict || got["code"] != "transfer_running" {
		t.Fatalf("a second transfer: %d %v", code, got)
	}
	if code, got := b.rest("POST", "/api/v1/targets/board-01/control/acquire", humanSecret, nil); code != http.StatusOK {
		t.Fatalf("take back: %d %v", code, got)
	}
	select {
	case r := <-done:
		if r.code != http.StatusConflict || r.body["code"] != "revoked" {
			t.Fatalf("the transfer ended with %d %v", r.code, r.body)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("the transfer did not stop when control was taken back")
	}
	if _, got := b.dev.Loaded(); len(got) == len(file) {
		t.Fatal("the whole file arrived although the transfer was stopped")
	}

	// Without the receive command nobody answers.
	old := xfer.StartTimeout
	xfer.StartTimeout = time.Second
	defer func() { xfer.StartTimeout = old }()
	if code, got := b.rest("POST", send, humanSecret, map[string]any{"protocol": "ymodem", "file_id": id}); code != http.StatusConflict || got["code"] != "no_receiver" {
		t.Fatalf("no receiver: %d %v", code, got)
	}
}

// U-Boot is deaf for a moment after "loadb": a first packet sent at once
// is lost, and the transfer then starts with a wait for the retry.
func TestSendFileWaitsForTheReceiverToBeReady(t *testing.T) {
	b := newBench(t)
	b.inBootloader()
	_, id := b.upload(humanSecret, "small.bin", image(500))
	code, got := b.rest("POST", "/api/v1/targets/board-01/consoles/uart0/send", humanSecret,
		map[string]any{"protocol": "kermit", "command": "loadb", "file_id": id})
	if code != http.StatusOK {
		t.Fatalf("send: %d %v", code, got)
	}
	if secs := got["seconds"].(float64); secs > 1.5 {
		t.Fatalf("500 bytes took %.1f s: the first packet was lost", secs)
	}
	if _, data := b.dev.Loaded(); len(data) != 500 {
		t.Fatalf("the board has %d bytes", len(data))
	}
}
