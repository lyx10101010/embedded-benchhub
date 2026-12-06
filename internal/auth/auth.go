// Package auth decides who is making a request.
//
// Every caller is a user, a person or an AI agent, also on the machine
// benchhub runs on:
//   - HTTP clients send "Authorization: Bearer <secret>" with their
//     personal token or, from a browser or benchhub login, a session that
//     a login with name and password started;
//   - WebSocket clients trade either of the above for a short-lived,
//     single-use ticket because browsers cannot set headers on WebSockets.
//
// The first administrator is created with a setup code (setup.go). The
// one caller that is nobody's account is the person at this machine on a
// device's loopback GDB port (LocalAdmin): GDB cannot sign in.
package auth

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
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

// LocalHeader is the header with which earlier versions let the browser on
// the bench machine in without a login. It grants nothing now. Hubs still
// strip it from the requests they forward, because an older hub would
// honour it.
const LocalHeader = "X-Benchhub-Local"

// LocalName is the actor name of the person at this machine on a loopback
// GDB port (LocalAdmin). It is reserved: no user is called that, so
// nobody signs in as them.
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
	// epoch is how often the name was removed or renamed away before
	// this user got it (Auth.epochs); its principals carry it.
	epoch uint64
}

// Principal is who the user is once authenticated. Administrators may
// always use Bluetooth.
func (u User) Principal() Principal {
	return Principal{Actor: target.Actor{Kind: u.Kind, Name: u.Name, Admin: u.Admin}, BLE: u.BLE || u.Admin, epoch: u.epoch}
}

// Principal is an authenticated caller. Its actor's Admin flag marks an
// administrator, who may change devices, users and settings.
type Principal struct {
	target.Actor
	// BLE says the caller may use the bench's Bluetooth adapter.
	BLE bool `json:"ble,omitempty"`
	// epoch tells this user from a later user of the same name: renames
	// make swapping names routine, and a ticket or stream of the old
	// user must not become the new one's (Auth.Current).
	epoch uint64
	// token is the SHA-256 of the personal token the caller signed in
	// with, zero for any other login. A connection opened with a token
	// ends when the token is replaced (Auth.Current); the token itself is
	// not kept.
	token [sha256.Size]byte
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
	// epochs counts, per name, how often a user of that name was removed
	// or renamed away.
	epochs map[string]uint64
	// renames maps a name and the epoch it had to the name its user was
	// renamed to, so a stream ended by a rename can say so (RenamedTo).
	renames map[nameEpoch]string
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
	return &Auth{users: slices.Clone(users), sessions: make(map[string]session), tickets: make(map[string]ticket), epochs: make(map[string]uint64), renames: make(map[nameEpoch]string), changed: make(chan struct{}), throttle: newThrottle()}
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
// The person on the loopback GDB port and benchhub itself are not users
// and stay as they are. ok is false when the user no longer exists. A user of
// another hub need not be a user here: Remote is applied again to the
// kind that hub claimed, against the current users, so the kind follows
// this hub's user of that name while there is one, and Admin and BLE stay
// off. A caller who signed in with a personal token is gone once that
// token is replaced, by "New token" or by setup claiming the account:
// whoever held the old one must lose what the user may do now.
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
	if !ok || u.epoch != p.epoch {
		return Principal{}, false
	}
	now := u.Principal()
	if p.token != ([sha256.Size]byte{}) {
		if u.Token == "" || sha256.Sum256([]byte(u.Token)) != p.token {
			return Principal{}, false
		}
		now.token = p.token
	}
	return now, true
}

// TokenReplaced reports whether p signed in with a personal token that its
// user, who still exists, no longer has. Connections use it to say why
// they end.
func (a *Auth) TokenReplaced(p Principal) bool {
	if p.Origin != "" || p.token == ([sha256.Size]byte{}) {
		return false
	}
	a.mu.RLock()
	defer a.mu.RUnlock()
	u, ok := a.userLocked(p.Name)
	return ok && u.epoch == p.epoch && (u.Token == "" || sha256.Sum256([]byte(u.Token)) != p.token)
}

// nameEpoch is a user name as one user had it.
type nameEpoch struct {
	name  string
	epoch uint64
}

// RenamedTo returns the name p's user was renamed to, when p's user is
// gone by a rename rather than removed. The new name may have changed
// again since; Current says whether the session still works.
func (a *Auth) RenamedTo(p Principal) (string, bool) {
	if p.Origin != "" {
		return "", false
	}
	a.mu.RLock()
	defer a.mu.RUnlock()
	to, ok := a.renames[nameEpoch{p.Name, p.epoch}]
	return to, ok
}

// SetUsers replaces the users, for example after one was added or changed.
// Sessions of users who are gone end, also if a user of the same name is
// added later. So do sessions of a user whose password changed: whoever
// learned the old one is signed out.
func (a *Auth) SetUsers(users []User) {
	a.setUsers(users, "", "")
}

// SetUsersRenaming is SetUsers for a change that renamed the user from to
// to. The sessions of from follow the user to the new name, in the same
// step, instead of ending with the old name; they still end when the
// password changed too. Tokens need nothing: they name no user.
func (a *Auth) SetUsersRenaming(users []User, from, to string) {
	a.setUsers(users, from, to)
}

// setUsers replaces the users. Sessions of from, when it is not empty,
// become sessions of to first.
func (a *Auth) setUsers(users []User, from, to string) {
	a.mu.Lock()
	defer a.mu.Unlock()
	before := a.users
	a.users = slices.Clone(users)
	// A name that is gone, removed or renamed away, starts a new epoch: a
	// later user of that name is someone else to tickets and streams.
	for _, u := range before {
		if !slices.ContainsFunc(a.users, func(n User) bool { return n.Name == u.Name }) {
			if from != "" && u.Name == from {
				a.renames[nameEpoch{u.Name, u.epoch}] = to
			}
			a.epochs[u.Name]++
			for id, t := range a.tickets {
				if t.p.Origin == "" && t.p.Name == u.Name {
					delete(a.tickets, id)
				}
			}
		}
	}
	for i := range a.users {
		a.users[i].epoch = a.epochs[a.users[i].Name]
	}
	close(a.changed)
	a.changed = make(chan struct{})
	passwordOf := func(list []User, name string) (string, bool) {
		i := slices.IndexFunc(list, func(u User) bool { return u.Name == name })
		if i < 0 {
			return "", false
		}
		return list[i].PasswordHash, true
	}
	save := false
	for id, s := range a.sessions {
		wasName := s.user
		if from != "" && s.user == from {
			s.user = to
			a.sessions[id] = s
			save = true
		}
		now, ok := passwordOf(a.users, s.user)
		was, _ := passwordOf(before, wasName)
		if !ok || now != was {
			delete(a.sessions, id)
			save = true
		}
	}
	if save {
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
	if ok {
		found.token = sha256.Sum256([]byte(secret))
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

// FromRequest authenticates a request by its bearer token: a personal
// token or a session. Without one nobody is signed in, also on this
// machine.
func (a *Auth) FromRequest(r *http.Request) (Principal, bool) {
	if secret, found := Bearer(r); found {
		return a.Lookup(secret)
	}
	return Principal{}, false
}

// LocalAdmin is the person at this machine on a device's loopback GDB
// port, which only this machine can reach and where GDB cannot sign in.
// No HTTP request is ever this principal.
func LocalAdmin() Principal {
	return Principal{Actor: target.Actor{Kind: target.KindHuman, Name: LocalName, Admin: true}, BLE: true}
}

// IsLocal reports whether r comes from this machine and was addressed to
// this machine by a loopback name. It grants nothing: the launcher uses it
// to notice a page open in a browser here. Checking the Host header
// defeats DNS rebinding, where a hostile site resolves its own name to
// 127.0.0.1; the Origin check rejects requests started by pages from other
// origins.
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

// RequireAdmin rejects callers that are not administrators: users with the
// admin flag.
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
