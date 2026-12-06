// Package auth decides who is making a request.
//
// Every caller is the hub's owner or one of its agents, also on the
// machine benchhub runs on:
//   - HTTP clients send "Authorization: Bearer <secret>" with the owner's
//     or an agent's token or, from a browser or benchhub login, a session
//     that the owner's password started;
//   - WebSocket clients trade either of the above for a short-lived,
//     single-use ticket because browsers cannot set headers on WebSockets.
//
// The owner's password is first set with a setup code (setup.go). The
// one caller that signs in with nothing is the person at this machine on
// a device's loopback GDB port (LocalAdmin): GDB cannot sign in. That
// person counts as the owner.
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
// GDB port (LocalAdmin). No agent may be called that.
const LocalName = "local"

// SystemName is the actor name benchhub itself acts under, for example
// when it restarts to install an update.
const SystemName = "benchhub"

// LocalID and SystemID are the actor IDs of the person on a loopback GDB
// port and of benchhub itself. The owner has no ID, so neither is ever
// taken for the owner, whatever the owner is called.
const (
	LocalID  = "local"
	SystemID = "system"
)

// Owner is the hub's owner, as far as authentication needs it.
type Owner struct {
	// Name is shown in timelines; it is never used to sign in.
	Name         string
	PasswordHash string
	Token        string
	// Keys are the fingerprints of the owner's SSH keys
	// (ssh.FingerprintSHA256): an SSH session opened with a key ends
	// when the key is removed (Auth.Current).
	Keys []string
}

// Agent is one of the hub's agents, as far as authentication needs it.
type Agent struct {
	ID, Name, Token string
	// epoch is how often an agent of this ID was removed before this
	// one was added (Auth.epochs); its principals carry it.
	epoch uint64
}

// Principal is an authenticated caller: the owner, an agent, or the
// owner or an agent of another hub.
type Principal struct {
	target.Actor
	// epoch tells an agent from a later agent of the same ID, which only
	// an edited file can make: a ticket or stream of the removed agent
	// must not become the new one's (Auth.Current). For a caller of
	// another hub it is the count of gone agents when it was built
	// (Auth.RemoteAgentGone).
	epoch uint64
	// token is the SHA-256 of the token the caller signed in with, zero
	// for any other login. A connection opened with a token ends when the
	// token is replaced (Auth.Current); the token itself is not kept.
	token [sha256.Size]byte
	// How the owner signed in without a token, so that a connection ends
	// with the login (Auth.Current); none of them is a secret. session is
	// the sessionKey of a browser session, which ends at logout and with
	// a new password; stamp is the passwordStamp of the password an SSH
	// login gave; key is the fingerprint of the SSH key it used.
	session, stamp, key string
}

// MayUseBLE reports whether p may use the bench's Bluetooth adapter: the
// owner, and this hub's agents while the owner offers them the ble tool
// group. Nobody of another hub may.
func (p Principal) MayUseBLE() bool { return p.OriginID == "" }

// ownerPrincipal is the owner as a caller.
func ownerPrincipal(o Owner) Principal {
	return Principal{Actor: target.Actor{Kind: target.KindHuman, Name: o.Name}}
}

// KeyPrincipal is the owner as a caller who signed in with the SSH key
// of this fingerprint (ssh.FingerprintSHA256). It stays the owner while
// the key is one of Owner.Keys.
func (o Owner) KeyPrincipal(fingerprint string) Principal {
	p := ownerPrincipal(o)
	p.key = fingerprint
	return p
}

// principal is the agent as a caller.
func (ag Agent) principal() Principal {
	return Principal{Actor: target.Actor{Kind: target.KindAgent, ID: ag.ID, Name: ag.Name}, epoch: ag.epoch}
}

// Auth checks credentials.
type Auth struct {
	mu     sync.RWMutex
	owner  Owner
	agents []Agent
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
	// epochs counts, per agent ID, how often an agent of that ID was
	// removed.
	epochs map[string]uint64
	// changed is closed, and replaced, when the owner or the agents
	// change.
	changed chan struct{}
	// gone are the agents of other hubs that their hub removed or gave a
	// new token, by hub ID and agent ID, and goneSeq counts the notes
	// (remotegone.go).
	gone    map[string]map[string]remoteGone
	goneSeq uint64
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

// New creates an authenticator for the owner and agents. It keeps a copy,
// so later changes need SetPeople.
func New(owner Owner, agents []Agent) *Auth {
	return &Auth{owner: owner, agents: slices.Clone(agents), sessions: make(map[string]session), tickets: make(map[string]ticket), epochs: make(map[string]uint64), changed: make(chan struct{}), throttle: newThrottle()}
}

// Changed returns a channel that is closed the next time the owner or the
// agents change. Long-lived connections watch it to notice at once when
// their agent is removed or its token replaced.
func (a *Auth) Changed() <-chan struct{} {
	a.mu.RLock()
	defer a.mu.RUnlock()
	return a.changed
}

// Touch tells every long-lived connection watching Changed to check its
// rights again, as after a change of the owner or the agents: a board's
// sharing changed.
func (a *Auth) Touch() {
	a.mu.Lock()
	defer a.mu.Unlock()
	close(a.changed)
	a.changed = make(chan struct{})
}

// Current returns p as it is configured now: a connection that
// authenticated a while ago must not outlive its agent or its login. ok
// is false when p was an agent that was removed, or when p signed in
// with a token that was replaced since, with a browser session that
// ended (logout, a new password, expiry), with a password that changed
// since, or with an SSH key that was removed. The owner and agents of
// other hubs are as their hub says (the mesh decides whether they may
// still arrive), except an agent its hub said was removed or got a new
// token after p was built (RemoteAgentGone). The person on the loopback
// GDB port and benchhub itself are as they are. An owner without any of
// these, as a control holder is asked about, is the owner.
func (a *Auth) Current(p Principal) (Principal, bool) {
	a.mu.RLock()
	defer a.mu.RUnlock()
	if p.OriginID != "" {
		return p, !a.remoteGoneLocked(p)
	}
	switch p.Kind {
	case target.KindHuman:
		if p.token == ([sha256.Size]byte{}) {
			if p.ID == LocalID || p.ID == SystemID {
				return p, true
			}
			if !a.loginLiveLocked(p) {
				return Principal{}, false
			}
			now := ownerPrincipal(a.owner)
			now.session, now.stamp, now.key = p.session, p.stamp, p.key
			return now, true
		}
		if a.owner.Token == "" || sha256.Sum256([]byte(a.owner.Token)) != p.token {
			return Principal{}, false
		}
		now := ownerPrincipal(a.owner)
		now.token = p.token
		return now, true
	case target.KindAgent:
		ag, ok := a.agentLocked(p.ID)
		if !ok || ag.epoch != p.epoch {
			return Principal{}, false
		}
		if p.token != ([sha256.Size]byte{}) && (ag.Token == "" || sha256.Sum256([]byte(ag.Token)) != p.token) {
			return Principal{}, false
		}
		now := ag.principal()
		now.token = p.token
		return now, true
	}
	return Principal{}, false
}

// loginLiveLocked reports whether the login p, the owner without a token,
// still holds: its session is there, unexpired and of the current
// password; the password it gave is the current one; its key is still
// the owner's. a.mu must be held.
func (a *Auth) loginLiveLocked(p Principal) bool {
	if p.session != "" {
		s, ok := a.sessions[p.session]
		if !ok || time.Now().After(s.expires) || a.owner.PasswordHash == "" || s.stamp != passwordStamp(a.owner.PasswordHash) {
			return false
		}
	}
	if p.stamp != "" && (a.owner.PasswordHash == "" || p.stamp != passwordStamp(a.owner.PasswordHash)) {
		return false
	}
	if p.key != "" && !slices.Contains(a.owner.Keys, p.key) {
		return false
	}
	return true
}

// TokenReplaced reports whether p signed in with a token that the owner,
// or its agent, which still exists, no longer has. Connections use it to
// say why they end.
func (a *Auth) TokenReplaced(p Principal) bool {
	if p.OriginID != "" || p.token == ([sha256.Size]byte{}) {
		return false
	}
	a.mu.RLock()
	defer a.mu.RUnlock()
	switch p.Kind {
	case target.KindHuman:
		return a.owner.Token == "" || sha256.Sum256([]byte(a.owner.Token)) != p.token
	case target.KindAgent:
		ag, ok := a.agentLocked(p.ID)
		return ok && ag.epoch == p.epoch && (ag.Token == "" || sha256.Sum256([]byte(ag.Token)) != p.token)
	}
	return false
}

// SetPeople replaces the owner and the agents, for example after an agent
// was added or changed. The tickets of agents who are gone end, also if
// an agent of the same ID is added later. When the owner's password
// changed, every session ends: whoever learned the old one is signed out.
func (a *Auth) SetPeople(owner Owner, agents []Agent) {
	a.mu.Lock()
	defer a.mu.Unlock()
	before := a.agents
	a.agents = slices.Clone(agents)
	// An ID that is gone starts a new epoch: a later agent of that ID is
	// someone else to tickets and streams.
	for _, ag := range before {
		if !slices.ContainsFunc(a.agents, func(n Agent) bool { return n.ID == ag.ID }) {
			a.epochs[ag.ID]++
			for id, t := range a.tickets {
				if t.p.OriginID == "" && t.p.Kind == target.KindAgent && t.p.ID == ag.ID {
					delete(a.tickets, id)
				}
			}
		}
	}
	for i := range a.agents {
		a.agents[i].epoch = a.epochs[a.agents[i].ID]
	}
	passwordChanged := owner.PasswordHash != a.owner.PasswordHash
	owner.Keys = slices.Clone(owner.Keys)
	a.owner = owner
	close(a.changed)
	a.changed = make(chan struct{})
	if passwordChanged && len(a.sessions) > 0 {
		clear(a.sessions)
		a.saveSessionsLocked()
	}
}

// agentLocked finds an agent by ID. a.mu must be held.
func (a *Auth) agentLocked(id string) (Agent, bool) {
	for _, ag := range a.agents {
		if ag.ID == id {
			return ag, true
		}
	}
	return Agent{}, false
}

// Lookup returns the principal for a token or a session. It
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

// Token returns the owner or agent whose token secret is. Unlike Lookup it
// never accepts a browser session, for callers that must not honour one,
// such as the SSH server.
func (a *Auth) Token(secret string) (Principal, bool) {
	if secret == "" {
		return Principal{}, false
	}
	return a.tokenOwner(secret)
}

// tokenOwner returns the owner or agent whose token secret is. Every
// token is compared, so the time taken does not tell which matched.
func (a *Auth) tokenOwner(secret string) (Principal, bool) {
	a.mu.RLock()
	defer a.mu.RUnlock()
	var (
		found Principal
		ok    bool
	)
	if a.owner.Token != "" && subtle.ConstantTimeCompare([]byte(secret), []byte(a.owner.Token)) == 1 {
		found, ok = ownerPrincipal(a.owner), true
	}
	for _, ag := range a.agents {
		if ag.Token != "" && subtle.ConstantTimeCompare([]byte(secret), []byte(ag.Token)) == 1 {
			found, ok = ag.principal(), true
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

// FromRequest authenticates a request by its bearer token: the owner's or
// an agent's token, or a session. Without one nobody is signed in, also on this
// machine.
func (a *Auth) FromRequest(r *http.Request) (Principal, bool) {
	if secret, found := Bearer(r); found {
		return a.Lookup(secret)
	}
	return Principal{}, false
}

// LocalAdmin is the person at this machine on a device's loopback GDB
// port, which only this machine can reach and where GDB cannot sign in.
// That person counts as the owner. No HTTP request is ever this
// principal.
func LocalAdmin() Principal {
	return Principal{Actor: target.Actor{Kind: target.KindHuman, ID: LocalID, Name: LocalName}}
}

// System is benchhub itself as an actor, for what it does on its own,
// such as connecting devices again after an update.
func System() Principal {
	return Principal{Actor: target.Actor{Kind: target.KindHuman, ID: SystemID, Name: SystemName}}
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

// RequireOwner rejects callers that are not this hub's owner: agents, and
// the owner and agents of other hubs.
func RequireOwner(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if p, ok := From(r.Context()); !ok || !p.IsOwner() {
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusForbidden)
			_, _ = w.Write([]byte(`{"error":"only this hub's owner can change devices, agents and settings","code":"owner_only"}` + "\n"))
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
