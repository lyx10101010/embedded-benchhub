//go:build !windows

package app

import (
	"context"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/coder/websocket"
)

// A console stream opened with a token ends when the owner gives the
// agent, or the owner, a new token: whoever had the old one is shut out,
// also from what is already open.
func TestStreamEndsWhenItsTokenIsReplaced(t *testing.T) {
	for name, c := range map[string]struct{ secret, path string }{
		"agent": {agentSecret, "/api/v1/admin/agents/" + claudeID + "/token"},
		"owner": {humanSecret, "/api/v1/admin/owner/token"},
	} {
		t.Run(name, func(t *testing.T) {
			b := newBench(t)
			ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
			defer cancel()
			byToken := b.stream(ctx, c.secret, "uart0")
			byToken.message("hello")

			code, got := b.admin("POST", c.path, nil)
			if code != http.StatusOK {
				t.Fatalf("new token: %d %v", code, got)
			}
			if tok, _ := got["token"].(string); len(tok) < 16 || tok == c.secret {
				t.Fatalf("the answer has no new token: %v", got)
			}
			m := byToken.message("error")
			if m["code"] != "unauthorized" || !strings.Contains(m["error"].(string), "replaced") {
				t.Fatalf("the stream of the old token: %v", m)
			}
			if _, _, err := byToken.conn.Read(ctx); err == nil {
				t.Fatal("the stream of the old token is still open")
			}
			if code, _ := b.rest("POST", "/api/v1/ws-ticket", c.secret, nil); code != http.StatusUnauthorized {
				t.Fatalf("the old token still gets tickets: %d", code)
			}
		})
	}
}

// A console stream the page opened with its session ends when the
// session does: at logout, and when the owner's password changes. So
// does a ticket the session got before.
func TestStreamEndsWithItsSession(t *testing.T) {
	for name, end := range map[string]func(b *bench, session string){
		"logout": func(b *bench, session string) {
			if code, _ := b.rest("POST", "/api/v1/logout", session, nil); code != http.StatusNoContent {
				t.Fatalf("logout: %d", code)
			}
		},
		"password": func(b *bench, _ string) {
			if code, got := b.admin("PATCH", "/api/v1/admin/owner", map[string]any{"password": "another-password"}); code != http.StatusOK {
				t.Fatalf("new password: %d %v", code, got)
			}
		},
	} {
		t.Run(name, func(t *testing.T) {
			b := newBench(t)
			ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
			defer cancel()
			code, got := b.rest("POST", "/api/v1/login", "", map[string]any{"password": adminPassword})
			session, _ := got["token"].(string)
			if code != http.StatusOK || session == "" {
				t.Fatalf("login: %d %v", code, got)
			}
			bySession := b.stream(ctx, session, "uart0")
			bySession.message("hello")
			_, got = b.rest("POST", "/api/v1/ws-ticket", session, nil)
			ticket, _ := got["ticket"].(string)

			end(b, session)
			m := bySession.message("error")
			if m["code"] != "unauthorized" || !strings.Contains(m["error"].(string), "signed out") {
				t.Fatalf("the session's stream: %v", m)
			}
			if _, _, err := bySession.conn.Read(ctx); err == nil {
				t.Fatal("the session's stream is still open")
			}
			conn, resp, err := websocket.Dial(ctx, "ws"+strings.TrimPrefix(b.srv.URL, "http")+"/ws/targets/board-01/consoles/uart0?ticket="+ticket, nil)
			if err == nil {
				_ = conn.CloseNow()
				t.Fatal("a ticket of the ended session opened a stream")
			}
			if resp == nil || resp.StatusCode != http.StatusUnauthorized {
				t.Fatalf("a ticket of the ended session: %v %v", resp, err)
			}
		})
	}
}
