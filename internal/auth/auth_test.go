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
		{Name: "me", Kind: target.KindHuman, Secret: "human-secret-123456"},
		{Name: "bot", Kind: target.KindAgent, Secret: "agent-secret-123456"},
	})
	if got, ok := a.Lookup("agent-secret-123456"); !ok || got.Name != "bot" || got.Kind != target.KindAgent {
		t.Fatalf("lookup = %+v %v", got, ok)
	}
	if _, ok := a.Lookup("agent-secret-12345"); ok {
		t.Fatal("prefix of a secret was accepted")
	}

	h := a.Middleware(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		p, _ := From(r.Context())
		admin := ""
		if p.Admin {
			admin = "+admin"
		}
		_, _ = w.Write([]byte(p.Name + admin))
	}))
	for _, tc := range []struct {
		name, remote, host, auth, local, origin string
		status                                  int
		body                                    string
	}{
		{"no credentials", "10.0.0.5:4000", "10.0.0.1:7300", "", "", "", 401, ""},
		{"basic scheme", "10.0.0.5:4000", "10.0.0.1:7300", "Basic human-secret-123456", "", "", 401, ""},
		{"wrong token", "10.0.0.5:4000", "10.0.0.1:7300", "Bearer nope", "", "", 401, ""},
		{"token", "10.0.0.5:4000", "10.0.0.1:7300", "Bearer human-secret-123456", "", "", 200, "me"},
		{"local admin", "127.0.0.1:4000", "localhost:7300", "", "1", "", 200, "local+admin"},
		{"local admin ipv6", "[::1]:4000", "[::1]:7300", "", "1", "http://[::1]:7300", 200, "local+admin"},
		{"local without header (cross-site form)", "127.0.0.1:4000", "localhost:7300", "", "", "", 401, ""},
		{"DNS rebinding", "127.0.0.1:4000", "evil.example:7300", "", "1", "", 401, ""},
		{"other origin", "127.0.0.1:4000", "localhost:7300", "", "1", "http://evil.example", 401, ""},
		{"LAN with local header", "10.0.0.5:4000", "localhost:7300", "", "1", "", 401, ""},
		{"local with token is not admin", "127.0.0.1:4000", "localhost:7300", "Bearer human-secret-123456", "1", "", 200, "me"},
	} {
		rec := httptest.NewRecorder()
		req := httptest.NewRequest("GET", "/", nil)
		req.RemoteAddr, req.Host = tc.remote, tc.host
		if tc.auth != "" {
			req.Header.Set("Authorization", tc.auth)
		}
		if tc.local != "" {
			req.Header.Set(LocalHeader, tc.local)
		}
		if tc.origin != "" {
			req.Header.Set("Origin", tc.origin)
		}
		h.ServeHTTP(rec, req)
		if rec.Code != tc.status || (tc.body != "" && rec.Body.String() != tc.body) {
			t.Errorf("%s: got %d %q", tc.name, rec.Code, rec.Body.String())
		}
	}
}

func TestRequireAdmin(t *testing.T) {
	ok := http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(204) })
	h := RequireAdmin(ok)
	for _, tc := range []struct {
		p      Principal
		status int
	}{
		{LocalAdmin(), 204},
		{Principal{Actor: target.Actor{Kind: target.KindHuman, Name: "share"}}, 403},
		{Principal{Actor: target.Actor{Kind: target.KindAgent, Name: "agent"}}, 403},
	} {
		rec := httptest.NewRecorder()
		req := httptest.NewRequest("POST", "/", nil)
		h.ServeHTTP(rec, req.WithContext(WithPrincipal(req.Context(), tc.p)))
		if rec.Code != tc.status {
			t.Errorf("%+v: %d", tc.p, rec.Code)
		}
	}
}

func TestSetTokens(t *testing.T) {
	a := New([]Token{{Name: "bot", Kind: target.KindAgent, Secret: "old-secret-12345678"}})
	a.SetTokens([]Token{{Name: "bot", Kind: target.KindAgent, Secret: "new-secret-12345678"}})
	if _, ok := a.Lookup("old-secret-12345678"); ok {
		t.Fatal("old secret still accepted")
	}
	if _, ok := a.Lookup("new-secret-12345678"); !ok {
		t.Fatal("new secret rejected")
	}
}

func TestTicketsAreSingleUseAndExpire(t *testing.T) {
	a := New(nil)
	me := LocalAdmin()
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
