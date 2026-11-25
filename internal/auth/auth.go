// Package auth maps bearer tokens to actors and hands out short-lived,
// single-use tickets for WebSocket connections (browsers cannot set an
// Authorization header on a WebSocket).
package auth

import (
	"context"
	"crypto/rand"
	"crypto/subtle"
	"encoding/hex"
	"net/http"
	"strings"
	"sync"
	"time"

	"github.com/lyx10101010/embedded-benchhub/internal/target"
)

// Token is a configured credential.
type Token struct {
	Name   string
	Role   target.Role
	Secret string
}

// Auth checks credentials.
type Auth struct {
	tokens []Token

	mu      sync.Mutex
	tickets map[string]ticket
}

type ticket struct {
	actor   target.Actor
	expires time.Time
}

// TicketTTL is how long a WebSocket ticket stays valid.
const TicketTTL = 30 * time.Second

// New creates an authenticator for the given tokens.
func New(tokens []Token) *Auth {
	return &Auth{tokens: tokens, tickets: make(map[string]ticket)}
}

// Lookup returns the actor for a secret. It compares against every token in
// constant time so timing does not reveal which prefix matched.
func (a *Auth) Lookup(secret string) (target.Actor, bool) {
	var (
		found target.Actor
		ok    bool
	)
	for _, t := range a.tokens {
		if subtle.ConstantTimeCompare([]byte(secret), []byte(t.Secret)) == 1 {
			found, ok = target.Actor{Role: t.Role, Name: t.Name}, true
		}
	}
	return found, ok
}

// FromRequest authenticates a request by its bearer token.
func (a *Auth) FromRequest(r *http.Request) (target.Actor, bool) {
	h := r.Header.Get("Authorization")
	secret, found := strings.CutPrefix(h, "Bearer ")
	if !found {
		return target.Actor{}, false
	}
	return a.Lookup(strings.TrimSpace(secret))
}

type ctxKey struct{}

// WithActor stores the actor in ctx.
func WithActor(ctx context.Context, actor target.Actor) context.Context {
	return context.WithValue(ctx, ctxKey{}, actor)
}

// ActorFrom returns the actor stored by Middleware.
func ActorFrom(ctx context.Context) (target.Actor, bool) {
	a, ok := ctx.Value(ctxKey{}).(target.Actor)
	return a, ok
}

// Middleware rejects requests without a valid bearer token and stores the
// actor in the request context.
func (a *Auth) Middleware(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		actor, ok := a.FromRequest(r)
		if !ok {
			w.Header().Set("WWW-Authenticate", `Bearer realm="benchhub"`)
			http.Error(w, `{"error":"missing or invalid bearer token"}`, http.StatusUnauthorized)
			return
		}
		next.ServeHTTP(w, r.WithContext(WithActor(r.Context(), actor)))
	})
}

// IssueTicket returns a single-use ticket for actor.
func (a *Auth) IssueTicket(actor target.Actor) string {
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
	a.tickets[id] = ticket{actor: actor, expires: now.Add(TicketTTL)}
	return id
}

// RedeemTicket consumes a ticket and returns its actor.
func (a *Auth) RedeemTicket(id string) (target.Actor, bool) {
	a.mu.Lock()
	defer a.mu.Unlock()
	t, ok := a.tickets[id]
	if !ok {
		return target.Actor{}, false
	}
	delete(a.tickets, id)
	if time.Now().After(t.expires) {
		return target.Actor{}, false
	}
	return t.actor, true
}
