//go:build !windows

package app

import (
	"context"
	"net/http"
	"strings"
	"testing"
	"time"
)

// A console stream opened with a token ends when an administrator gives
// the user a new token: whoever had the old one is shut out, also from
// what is already open.
func TestStreamEndsWhenItsTokenIsReplaced(t *testing.T) {
	b := newBench(t)
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	byToken := b.stream(ctx, humanSecret, "uart0")
	byToken.message("hello")

	if code, got := b.admin("POST", "/api/v1/admin/users/alice/token", nil); code != http.StatusOK {
		t.Fatalf("new token for alice: %d %v", code, got)
	}
	m := byToken.message("error")
	if m["code"] != "unauthorized" || !strings.Contains(m["error"].(string), "replaced") {
		t.Fatalf("the stream of the old token: %v", m)
	}
	if _, _, err := byToken.conn.Read(ctx); err == nil {
		t.Fatal("the stream of the old token is still open")
	}
	if code, _ := b.rest("POST", "/api/v1/ws-ticket", humanSecret, nil); code != http.StatusUnauthorized {
		t.Fatalf("the old token still gets tickets: %d", code)
	}
}
