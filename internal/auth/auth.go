// Package auth decides who is making a request.
//
// Three kinds of callers exist:
//   - the local administrator: a browser on the machine benchhub runs on. It
//     needs no token, so the program works out of the box;
//   - token holders: people on the LAN (share link), AI agents and viewers,
//     who send "Authorization: Bearer <secret>";
//   - WebSocket clients, which trade either of the above for a short-lived,
//     single-use ticket because browsers cannot set headers on WebSockets.
package auth

import (
	"context"
	"crypto/rand"
	"crypto/subtle"
	"encoding/hex"
	"net"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"time"

	"github.com/lyx10101010/embedded-benchhub/internal/target"
)

// LocalHeader must be present on API requests from the local administrator.
// Browsers only send custom headers cross-origin after a CORS preflight,
// which benchhub never approves, so another website cannot make the user's
// browser call the API on its behalf.
const LocalHeader = "X-Benchhub-Local"

// LocalName is the actor name of the local administrator.
const LocalName = "local"

// Token is a configured credential.
type Token struct {
	Name   string
	Kind   target.Kind
	Secret string
}

// Principal is an authenticated caller. Its actor's Admin flag marks the
// administrator, who may add devices, change settings and see secrets.
type Principal struct {
	target.Actor
}

// Auth checks credentials.
type Auth struct {
	mu      sync.RWMutex
	tokens  []Token
	tickets map[string]ticket
}

type ticket struct {
	p       Principal
	expires time.Time
}

// TicketTTL is how long a WebSocket ticket stays valid.
const TicketTTL = 30 * time.Second

// New creates an authenticator for the given tokens.
func New(tokens []Token) *Auth {
	return &Auth{tokens: tokens, tickets: make(map[string]ticket)}
}

// SetTokens replaces the accepted tokens, for example after a rotation.
func (a *Auth) SetTokens(tokens []Token) {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.tokens = tokens
}

// Lookup returns the actor for a secret. It compares against every token in
// constant time so timing does not reveal which prefix matched.
func (a *Auth) Lookup(secret string) (target.Actor, bool) {
	a.mu.RLock()
	defer a.mu.RUnlock()
	var (
		found target.Actor
		ok    bool
	)
	for _, t := range a.tokens {
		if subtle.ConstantTimeCompare([]byte(secret), []byte(t.Secret)) == 1 {
			found, ok = target.Actor{Kind: t.Kind, Name: t.Name}, true
		}
	}
	return found, ok
}

// FromRequest authenticates a request: by bearer token if one is sent,
// otherwise as the local administrator if the request qualifies.
func (a *Auth) FromRequest(r *http.Request) (Principal, bool) {
	if h := r.Header.Get("Authorization"); h != "" {
		secret, found := strings.CutPrefix(h, "Bearer ")
		if !found {
			return Principal{}, false
		}
		actor, ok := a.Lookup(strings.TrimSpace(secret))
		return Principal{Actor: actor}, ok
	}
	if r.Header.Get(LocalHeader) != "" && IsLocal(r) {
		return LocalAdmin(), true
	}
	return Principal{}, false
}

// LocalAdmin is the principal of the browser on the bench machine.
func LocalAdmin() Principal {
	return Principal{Actor: target.Actor{Kind: target.KindHuman, Name: LocalName, Admin: true}}
}

// IsLocal reports whether r comes from this machine and was addressed to
// this machine by a loopback name. Checking the Host header defeats DNS
// rebinding, where a hostile site resolves its own name to 127.0.0.1; the
// Origin check rejects requests started by pages from other origins.
func IsLocal(r *http.Request) bool {
	host, _, err := net.SplitHostPort(r.RemoteAddr)
	if err != nil {
		return false
	}
	if ip := net.ParseIP(host); ip == nil || !ip.IsLoopback() {
		return false
	}
	if !isLoopbackName(r.Host) {
		return false
	}
	if origin := r.Header.Get("Origin"); origin != "" {
		u, err := url.Parse(origin)
		if err != nil || u.Host != r.Host {
			return false
		}
	}
	return true
}

func isLoopbackName(hostport string) bool {
	host := hostport
	if h, _, err := net.SplitHostPort(hostport); err == nil {
		host = h
	}
	host = strings.Trim(host, "[]")
	if strings.EqualFold(host, "localhost") {
		return true
	}
	ip := net.ParseIP(host)
	return ip != nil && ip.IsLoopback()
}

type ctxKey struct{}

// WithPrincipal stores p in ctx.
func WithPrincipal(ctx context.Context, p Principal) context.Context {
	return context.WithValue(ctx, ctxKey{}, p)
}

// From returns the principal stored by Middleware.
func From(ctx context.Context) (Principal, bool) {
	p, ok := ctx.Value(ctxKey{}).(Principal)
	return p, ok
}

// Middleware rejects unauthenticated requests and stores the principal in
// the request context.
func (a *Auth) Middleware(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		p, ok := a.FromRequest(r)
		if !ok {
			w.Header().Set("WWW-Authenticate", `Bearer realm="benchhub"`)
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusUnauthorized)
			_, _ = w.Write([]byte(`{"error":"missing or invalid access token","code":"unauthorized"}` + "\n"))
			return
		}
		next.ServeHTTP(w, r.WithContext(WithPrincipal(r.Context(), p)))
	})
}

// RequireAdmin rejects callers that are not the local administrator.
func RequireAdmin(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if p, _ := From(r.Context()); !p.Admin {
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusForbidden)
			_, _ = w.Write([]byte(`{"error":"only the browser on the bench machine can change devices and settings","code":"admin_only"}` + "\n"))
			return
		}
		next.ServeHTTP(w, r)
	})
}

// IssueTicket returns a single-use ticket for p.
func (a *Auth) IssueTicket(p Principal) string {
	b := make([]byte, 16)
	if _, err := rand.Read(b); err != nil {
		panic(err)
	}
	id := hex.EncodeToString(b)
	now := time.Now()
	a.mu.Lock()
	defer a.mu.Unlock()
	for k, t := range a.tickets {
		if now.After(t.expires) {
			delete(a.tickets, k)
		}
	}
	a.tickets[id] = ticket{p: p, expires: now.Add(TicketTTL)}
	return id
}

// RedeemTicket consumes a ticket and returns its principal.
func (a *Auth) RedeemTicket(id string) (Principal, bool) {
	a.mu.Lock()
	defer a.mu.Unlock()
	t, ok := a.tickets[id]
	if !ok {
		return Principal{}, false
	}
	delete(a.tickets, id)
	if time.Now().After(t.expires) {
		return Principal{}, false
	}
	return t.p, true
}
