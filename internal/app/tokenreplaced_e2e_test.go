//go:build !windows

package app

import (
	"context"
	"net/http"
	"strings"
	"testing"
	"time"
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
