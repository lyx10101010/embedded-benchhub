// Package auth decides who is making a request.
//
// Three kinds of callers exist:
//   - the local administrator: a browser on the machine benchhub runs on. It
//     needs no login, so the program works out of the box;
//   - users, people and AI agents, who send "Authorization: Bearer <secret>"
//     with their personal token or, from a browser, a session that a login
//     with name and password started;
//   - WebSocket clients, which trade either of the above for a short-lived,
//     single-use ticket because browsers cannot set headers on WebSockets.
package auth

import (
	"context"
	"crypto/rand"
	"crypto/subtle"
	"encoding/hex"
	"log/slog"
	"net"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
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

// SystemName is the actor name benchhub itself acts under, for example
// when it restarts to install an update.
const SystemName = "benchhub"

// User is a configured user, as far as authentication needs it.
type User struct {
	Name         string
	Kind         target.Kind
	Admin, BLE   bool
	PasswordHash string
	Token        string
}

// Principal is who the user is once authenticated. Administrators may
// always use Bluetooth.
func (u User) Principal() Principal {
	return Principal{Actor: target.Actor{Kind: u.Kind, Name: u.Name, Admin: u.Admin}, BLE: u.BLE || u.Admin}
}

// Principal is an authenticated caller. Its actor's Admin flag marks an
// administrator, who may change devices, users and settings.
type Principal struct {
	target.Actor
	// BLE says the caller may use the bench's Bluetooth adapter.
	BLE bool `json:"ble,omitempty"`
}

// Auth checks credentials.
type Auth struct {
	mu    sync.RWMutex
	users []User
	// sessions are the browser sessions, by sessionKey of their secret.
	sessions map[string]session
	// sessionsPath is the file the sessions are saved in; empty keeps
	// them in memory only (sessionfile.go).
	sessionsPath string
	// sessionsSaved is when the sessions were last saved, and
	// sessionsFailed says the last save failed and was logged.
	sessionsSaved  time.Time
	sessionsFailed bool
	tickets        map[string]ticket
	// changed is closed, and replaced, when the users change.
	changed chan struct{}
	// throttle slows down password logins (throttle.go).
	throttle *throttle
	// log receives warnings about refused logins; nil is slog.Default.
	log atomic.Pointer[slog.Logger]
}

// SetLogger sends the warnings about logins refused for too many failures
// to l, so the owner of an account under attack can see them.
func (a *Auth) SetLogger(l *slog.Logger) { a.log.Store(l) }

func (a *Auth) logger() *slog.Logger {
	if l := a.log.Load(); l != nil {
		return l
	}
	return slog.Default()
}

type ticket struct {
	p       Principal
	expires time.Time
}

// TicketTTL is how long a WebSocket ticket stays valid.
const TicketTTL = 30 * time.Second

// New creates an authenticator for the given users. It keeps a copy, so
// later changes to the slice need SetUsers.
func New(users []User) *Auth {
	return &Auth{users: slices.Clone(users), sessions: make(map[string]session), tickets: make(map[string]ticket), changed: make(chan struct{}), throttle: newThrottle()}
}

// Changed returns a channel that is closed the next time the users
// change. Long-lived connections watch it to notice at once when their
// user is removed or loses rights.
func (a *Auth) Changed() <-chan struct{} {
	a.mu.RLock()
	defer a.mu.RUnlock()
	return a.changed
}

// Current returns p as its user is configured now: a connection that
// authenticated a while ago must not keep rights the user has lost since.
// The local administrator and benchhub itself are not users and stay as
// they are. ok is false when the user no longer exists. A user of
// another hub need not be a user here: Remote is applied again to the
// kind that hub claimed, against the current users, so the kind follows
// this hub's user of that name while there is one, and Admin and BLE stay
// off.
func (a *Auth) Current(p Principal) (Principal, bool) {
	if p.Origin != "" {
		// Not Kind: a user of this hub of the same name may have
		// changed it, and may be gone now.
		claimed := p.Claimed
		if claimed == "" {
			claimed = p.Kind
		}
		now, err := a.Remote(p.Name, string(claimed), p.Origin)
		return now, err == nil
	}
	if p.Name == LocalName || p.Name == SystemName {
		return p, true
	}
	a.mu.RLock()
	defer a.mu.RUnlock()
	u, ok := a.userLocked(p.Name)
	if !ok {
		return Principal{}, false
	}
	return u.Principal(), true
}

// SetUsers replaces the users, for example after one was added or changed.
// Sessions of users who are gone end, also if a user of the same name is
// added later. So do sessions of a user whose password changed: whoever
// learned the old one is signed out.
func (a *Auth) SetUsers(users []User) {
	a.mu.Lock()
	defer a.mu.Unlock()
	before := a.users
	a.users = slices.Clone(users)
	close(a.changed)
	a.changed = make(chan struct{})
	passwordOf := func(list []User, name string) (string, bool) {
		i := slices.IndexFunc(list, func(u User) bool { return u.Name == name })
		if i < 0 {
			return "", false
		}
		return list[i].PasswordHash, true
	}
	dropped := false
	for id, s := range a.sessions {
		now, ok := passwordOf(a.users, s.user)
		was, _ := passwordOf(before, s.user)
		if !ok || now != was {
			delete(a.sessions, id)
			dropped = true
		}
	}
	if dropped {
		a.saveSessionsLocked()
	}
}

// userLocked finds a user by name. a.mu must be held.
func (a *Auth) userLocked(name string) (User, bool) {
	for _, u := range a.users {
		if u.Name == name {
			return u, true
		}
	}
	return User{}, false
}

// Lookup returns the principal for a user's token or a session. It
// compares against every token in constant time so timing does not reveal
// which prefix matched. Tokens are checked under the read lock, since
// every request does it; only a session, which is extended on use, needs
// the write lock.
func (a *Auth) Lookup(secret string) (Principal, bool) {
	if secret == "" {
		return Principal{}, false
	}
	if p, ok := a.tokenOwner(secret); ok {
		return p, true
	}
	if !strings.HasPrefix(secret, sessionPrefix) {
		return Principal{}, false
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.sessionLocked(secret)
}

// Token returns the user whose personal token secret is. Unlike Lookup it
// never accepts a browser session, for callers that must not honour one,
// such as the SSH server.
func (a *Auth) Token(secret string) (Principal, bool) {
	if secret == "" {
		return Principal{}, false
	}
	return a.tokenOwner(secret)
}

// tokenOwner returns the user whose token secret is.
func (a *Auth) tokenOwner(secret string) (Principal, bool) {
	a.mu.RLock()
	defer a.mu.RUnlock()
	var (
		found Principal
		ok    bool
	)
	for _, u := range a.users {
		if u.Token != "" && subtle.ConstantTimeCompare([]byte(secret), []byte(u.Token)) == 1 {
			found, ok = u.Principal(), true
		}
	}
	return found, ok
}

// Bearer returns the secret of an "Authorization: Bearer" header. found is
// false when the request has no Authorization header; a header of another
// scheme gives an empty secret.
func Bearer(r *http.Request) (secret string, found bool) {
	h := r.Header.Get("Authorization")
	if h == "" {
		return "", false
	}
	secret, _ = strings.CutPrefix(h, "Bearer ")
	if secret == h {
		return "", true
	}
	return strings.TrimSpace(secret), true
}

// FromRequest authenticates a request: by bearer token if one is sent,
// otherwise as the local administrator if the request qualifies.
func (a *Auth) FromRequest(r *http.Request) (Principal, bool) {
	if secret, found := Bearer(r); found {
		return a.Lookup(secret)
	}
	if r.Header.Get(LocalHeader) != "" && IsLocal(r) {
		return LocalAdmin(), true
	}
	return Principal{}, false
}

// LocalAdmin is the principal of the browser on the bench machine.
func LocalAdmin() Principal {
	return Principal{Actor: target.Actor{Kind: target.KindHuman, Name: LocalName, Admin: true}, BLE: true}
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

// RequireAdmin rejects callers that are not administrators: the local
// administrator or a user with the admin flag.
func RequireAdmin(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if p, _ := From(r.Context()); !p.Admin {
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusForbidden)
			_, _ = w.Write([]byte(`{"error":"only benchhub's administrators can change devices, users and settings","code":"admin_only"}` + "\n"))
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
