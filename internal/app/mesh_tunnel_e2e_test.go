//go:build !windows

package app

import (
	"bytes"
	"context"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/coder/websocket"

	"github.com/lyx10101010/embedded-benchhub/internal/target"
)

// line4 is lab-a — lab-b — lab-c — lab-d: lab-a reaches lab-d through
// two relays.
var line4 = [][2]string{{"lab-a", "lab-b"}, {"lab-b", "lab-c"}, {"lab-c", "lab-d"}}

// The board of a hub three hops away works as one of a neighbour: it is
// listed, an agent uses it over MCP, and the owner's console WebSocket
// streams it, all through a tunnel that the two hubs in between only
// carry. lab-d's session log names the callers with lab-a.
func TestMeshTunnelThroughTwoRelays(t *testing.T) {
	mb := newMeshBenches(t, line4, nil)
	a, d := mb.hub("lab-a"), mb.hub("lab-d")
	const tgt = "lab-d/board-01"

	eventually(t, "lab-a lists lab-d/board-01", func() bool {
		code, raw := a.do("GET", "/api/v1/targets", humanSecret, nil)
		return code == http.StatusOK && strings.Contains(raw, `"lab-d/board-01"`)
	})

	d.dev.Start()
	cs := a.mcp(agentSecret)
	if out, isErr := call(t, cs, "acquire_control", map[string]any{"target": tgt, "consoles": []string{"uart0"}}); isErr {
		t.Fatalf("acquire: %s", out)
	}
	if out, isErr := call(t, cs, "console_expect", map[string]any{"target": tgt, "pattern": `root@OpenWrt:/# $`, "since": 0, "timeout_ms": 8000}); isErr {
		t.Fatalf("shell prompt: %s", out)
	}
	out, isErr := call(t, cs, "console_exec", map[string]any{"target": tgt, "cmd": "echo through"})
	if isErr || !strings.HasSuffix(out, "---\nthrough") {
		t.Fatalf("echo: %v %q", isErr, out)
	}
	if out, isErr := call(t, cs, "release_control", map[string]any{"target": tgt}); isErr {
		t.Fatalf("release: %s", out)
	}

	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	code, body := a.rest("POST", "/api/v1/ws-ticket", humanSecret, nil)
	ticket, _ := body["ticket"].(string)
	if code != http.StatusOK || ticket == "" {
		t.Fatalf("ticket: %d %v", code, body)
	}
	url := "ws" + strings.TrimPrefix(a.srv.URL, "http") + "/ws/targets/lab-d%2Fboard-01/consoles/uart0?ticket=" + ticket
	conn, _, err := websocket.Dial(ctx, url, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.CloseNow()
	s := &wsStream{t: t, ctx: ctx, conn: conn}
	s.message("hello")
	s.send(map[string]any{"type": "input", "data": "echo ws-through\r"})
	var got []byte
	for !bytes.Contains(got, []byte("ws-through\r\n")) {
		mt, data, err := conn.Read(ctx)
		if err != nil {
			t.Fatalf("waiting for the echo: %v (got %q)", err, got)
		}
		if mt == websocket.MessageBinary {
			got = append(got, data...)
		}
	}
	tg := board(t, d)
	alice := target.Actor{Kind: target.KindHuman, Name: "alice", Origin: "lab-a"}
	if !holdsLike(tg, alice, "uart0") {
		t.Fatalf("uart0 holder on lab-d: %+v", holderOfConsole(tg, "uart0"))
	}

	var byAgent, byOwner bool
	for _, e := range sessionLog(t, d) {
		byAgent = byAgent || e.Actor == "agent:claude@lab-a"
		byOwner = byOwner || strings.HasSuffix(e.Actor, "@lab-a") && strings.HasPrefix(e.Actor, "human:")
	}
	if !byAgent || !byOwner {
		t.Fatalf("lab-d's session log: %+v", sessionLog(t, d))
	}
}
