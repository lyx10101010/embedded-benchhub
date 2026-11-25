package auth

import (
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/lyx10101010/embedded-benchhub/internal/target"
)

func TestLookupAndMiddleware(t *testing.T) {
	a := New([]Token{
		{Name: "me", Role: target.RoleHuman, Secret: "human-secret-123456"},
		{Name: "bot", Role: target.RoleAgent, Secret: "agent-secret-123456"},
	})
	if got, ok := a.Lookup("agent-secret-123456"); !ok || got.Name != "bot" || got.Role != target.RoleAgent {
		t.Fatalf("lookup = %+v %v", got, ok)
	}
	if _, ok := a.Lookup("agent-secret-12345"); ok {
		t.Fatal("prefix of a secret was accepted")
	}

	h := a.Middleware(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		actor, _ := ActorFrom(r.Context())
		_, _ = w.Write([]byte(actor.Name))
	}))
	for _, tc := range []struct {
		header string
		status int
		body   string
	}{
		{"", 401, ""},
		{"Basic human-secret-123456", 401, ""},
		{"Bearer nope", 401, ""},
		{"Bearer human-secret-123456", 200, "me"},
	} {
		rec := httptest.NewRecorder()
		req := httptest.NewRequest("GET", "/", nil)
		if tc.header != "" {
			req.Header.Set("Authorization", tc.header)
		}
		h.ServeHTTP(rec, req)
		if rec.Code != tc.status || (tc.body != "" && rec.Body.String() != tc.body) {
			t.Errorf("%q: got %d %q", tc.header, rec.Code, rec.Body.String())
		}
	}
}

func TestTicketsAreSingleUseAndExpire(t *testing.T) {
	a := New(nil)
	me := target.Actor{Role: target.RoleHuman, Name: "me"}
	id := a.IssueTicket(me)
	if got, ok := a.RedeemTicket(id); !ok || got != me {
		t.Fatalf("redeem = %+v %v", got, ok)
	}
	if _, ok := a.RedeemTicket(id); ok {
		t.Fatal("ticket redeemed twice")
	}
	old := a.IssueTicket(me)
	a.mu.Lock()
	tk := a.tickets[old]
	tk.expires = time.Now().Add(-time.Second)
	a.tickets[old] = tk
	a.mu.Unlock()
	if _, ok := a.RedeemTicket(old); ok {
		t.Fatal("expired ticket accepted")
	}
}
