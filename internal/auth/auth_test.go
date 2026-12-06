package auth

import (
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
	"time"

	"golang.org/x/crypto/bcrypt"

	"github.com/lyx10101010/embedded-benchhub/internal/target"
)

// Agent IDs of the tests.
const (
	botID   = "b07b07b07b07b07b07b07b07b07b07b0"
	otherID = "0de0de0de0de0de0de0de0de0de0de0d"
)

func TestLookupAndMiddleware(t *testing.T) {
	a := New(Owner{Name: "me", Token: "human-secret-123456"}, []Agent{{ID: botID, Name: "bot", Token: "agent-secret-123456"}})
	if got, ok := a.Lookup("agent-secret-123456"); !ok || got.Name != "bot" || got.Kind != target.KindAgent || got.ID != botID || got.IsOwner() {
		t.Fatalf("lookup = %+v %v", got, ok)
	}
	if _, ok := a.Lookup("agent-secret-12345"); ok {
		t.Fatal("prefix of a secret was accepted")
	}

	h := a.Middleware(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		p, _ := From(r.Context())
		owner := ""
		if p.IsOwner() {
			owner = "+owner"
		}
		_, _ = w.Write([]byte(p.Name + owner))
	}))
	for _, tc := range []struct {
		name, remote, host, auth, local, origin string
		status                                  int
		body                                    string
	}{
		{"no credentials", "10.0.0.5:4000", "10.0.0.1:7300", "", "", "", 401, ""},
		{"basic scheme", "10.0.0.5:4000", "10.0.0.1:7300", "Basic human-secret-123456", "", "", 401, ""},
		{"wrong token", "10.0.0.5:4000", "10.0.0.1:7300", "Bearer nope", "", "", 401, ""},
		{"owner token", "10.0.0.5:4000", "10.0.0.1:7300", "Bearer human-secret-123456", "", "", 200, "me+owner"},
		{"agent token", "10.0.0.5:4000", "10.0.0.1:7300", "Bearer agent-secret-123456", "", "", 200, "bot"},
		{"this machine without a credential", "127.0.0.1:4000", "localhost:7300", "", "", "", 401, ""},
		{"LAN with the old local header", "10.0.0.5:4000", "localhost:7300", "", "1", "", 401, ""},
		{"this machine with a token is that caller", "127.0.0.1:4000", "localhost:7300", "Bearer agent-secret-123456", "1", "", 200, "bot"},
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

// The header with which the bench machine's browser used to be the
// administrator grants nothing, even with every check it used to pass:
// a loopback peer, a loopback Host and no other origin.
func TestLocalHeaderGrantsNothing(t *testing.T) {
	a := New(Owner{Name: "me", Token: "human-secret-123456"}, nil)
	h := a.Middleware(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(204) }))
	for _, c := range []struct{ remote, host, origin string }{
		{"127.0.0.1:4000", "localhost:7300", ""},
		{"127.0.0.1:4000", "127.0.0.1:7300", "http://127.0.0.1:7300"},
		{"[::1]:4000", "[::1]:7300", "http://[::1]:7300"},
	} {
		req := httptest.NewRequest("GET", "/api/v1/whoami", nil)
		req.RemoteAddr, req.Host = c.remote, c.host
		req.Header.Set(LocalHeader, "1")
		if c.origin != "" {
			req.Header.Set("Origin", c.origin)
		}
		if !IsLocal(req) {
			t.Fatalf("%+v: not a request from this machine, the test proves nothing", c)
		}
		if p, ok := a.FromRequest(req); ok {
			t.Errorf("%+v: FromRequest = %+v", c, p)
		}
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, req)
		if rec.Code != http.StatusUnauthorized {
			t.Errorf("%+v: %d %s", c, rec.Code, rec.Body)
		}
	}
}

// IsLocal accepts only a request from this machine, addressed to it by a
// loopback name, and not started by a page of another origin: DNS
// rebinding (a hostile name resolving to 127.0.0.1) and cross-site
// requests from the bench browser fail.
func TestIsLocal(t *testing.T) {
	for _, c := range []struct {
		name, remote, host, origin string
		want                       bool
	}{
		{"loopback, no origin", "127.0.0.1:4000", "localhost:7300", "", true},
		{"same origin", "127.0.0.1:4000", "127.0.0.1:7300", "http://127.0.0.1:7300", true},
		{"IPv6 loopback", "[::1]:4000", "[::1]:7300", "http://[::1]:7300", true},
		{"upper-case localhost", "127.0.0.1:4000", "LOCALHOST:7300", "", true},
		{"another machine", "192.0.2.7:4000", "localhost:7300", "", false},
		{"DNS rebinding", "127.0.0.1:4000", "evil.example:7300", "http://evil.example:7300", false},
		{"rebinding without origin", "127.0.0.1:4000", "evil.example:7300", "", false},
		{"cross-site page", "127.0.0.1:4000", "localhost:7300", "https://evil.example", false},
		{"another port", "127.0.0.1:4000", "localhost:7300", "http://localhost:8080", false},
		{"another loopback name", "127.0.0.1:4000", "localhost:7300", "http://127.0.0.1:7300", false},
		{"null origin", "127.0.0.1:4000", "localhost:7300", "null", false},
		{"no port in the peer", "127.0.0.1", "localhost:7300", "", false},
	} {
		req := httptest.NewRequest("GET", "/", nil)
		req.RemoteAddr, req.Host = c.remote, c.host
		if c.origin != "" {
			req.Header.Set("Origin", c.origin)
		}
		if got := IsLocal(req); got != c.want {
			t.Errorf("%s: IsLocal = %v, want %v", c.name, got, c.want)
		}
	}
}

func TestRequireOwner(t *testing.T) {
	ok := http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(204) })
	h := RequireOwner(ok)
	for _, tc := range []struct {
		p      Principal
		status int
	}{
		{Principal{Actor: target.Actor{Kind: target.KindHuman, Name: "alice"}}, 204},
		{LocalAdmin(), 204},
		{Principal{Actor: target.Actor{Kind: target.KindAgent, ID: botID, Name: "bot"}}, 403},
		// Another hub's owner is no owner here.
		{Principal{Actor: target.Actor{Kind: target.KindHuman, Name: "bea", OriginID: "b0b0b0b0b0b0b0b0b0b0b0b0b0b0b0b0", Origin: "lab-b"}}, 403},
		{Principal{Actor: target.Actor{Kind: "", Name: "nobody"}}, 403},
	} {
		rec := httptest.NewRecorder()
		req := httptest.NewRequest("POST", "/", nil)
		h.ServeHTTP(rec, req.WithContext(WithPrincipal(req.Context(), tc.p)))
		if rec.Code != tc.status {
			t.Errorf("%+v: %d", tc.p, rec.Code)
		}
		if tc.status == 403 && !strings.Contains(rec.Body.String(), "only this hub's owner can change devices, agents and settings") {
			t.Errorf("%+v: %s", tc.p, rec.Body)
		}
	}
	// No principal at all is refused too.
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest("POST", "/", nil))
	if rec.Code != 403 {
		t.Errorf("no principal: %d", rec.Code)
	}
}

func TestSetPeopleReplacesTokens(t *testing.T) {
	a := New(Owner{Token: "owner-secret-12345"}, []Agent{{ID: botID, Name: "bot", Token: "old-secret-12345678"}})
	a.SetPeople(Owner{Token: "owner-secret-67890"}, []Agent{{ID: botID, Name: "bot", Token: "new-secret-12345678"}})
	for _, gone := range []string{"old-secret-12345678", "owner-secret-12345", ""} {
		if _, ok := a.Lookup(gone); ok {
			t.Fatalf("%q still accepted", gone)
		}
	}
	for _, now := range []string{"new-secret-12345678", "owner-secret-67890"} {
		if _, ok := a.Lookup(now); !ok {
			t.Fatalf("%q rejected", now)
		}
	}
}

// hashOf hashes pw at bcrypt's lowest cost: the default cost is slow on
// purpose, and much slower under the race detector.
func hashOf(t *testing.T, pw string) string {
	t.Helper()
	h, err := bcrypt.GenerateFromPassword([]byte(pw), bcrypt.MinCost)
	if err != nil {
		t.Fatal(err)
	}
	return string(h)
}

// testOwner is the owner of the tests, alice, with a password and a
// token; testAgents are her agents bot and other.
func testOwner(t *testing.T) Owner {
	return Owner{Name: "alice", PasswordHash: hashOf(t, "alice-password"), Token: "alice-token-0123456789"}
}

func testAgents() []Agent {
	return []Agent{
		{ID: botID, Name: "bot", Token: "bot-token-0123456789"},
		{ID: otherID, Name: "other", Token: "other-token-0123456789"},
	}
}

// testAuth is an Auth for testOwner and testAgents.
func testAuth(t *testing.T) *Auth { return New(testOwner(t), testAgents()) }

func TestLookupTokenAndSession(t *testing.T) {
	a := testAuth(t)
	p, ok := a.Lookup("alice-token-0123456789")
	if !ok || p.Name != "alice" || !p.IsOwner() || !p.MayUseBLE() {
		t.Fatalf("owner token: %+v %v", p, ok)
	}
	if p, ok := a.Lookup("bot-token-0123456789"); !ok || p.Kind != target.KindAgent || p.IsOwner() || p.ID != botID {
		t.Fatalf("agent token: %+v %v", p, ok)
	}
	session, p, ok := login(a, "", "", "alice-password")
	if !ok || !p.IsOwner() || !strings.HasPrefix(session, sessionPrefix) {
		t.Fatalf("login: %q %+v %v", session, p, ok)
	}
	if p, ok := a.Lookup(session); !ok || !p.IsOwner() || p.Name != "alice" {
		t.Fatalf("session lookup: %+v %v", p, ok)
	}
	if _, _, ok := login(quick(a), "", "", "wrong-password"); ok {
		t.Fatal("a wrong password logged in")
	}
	a.Logout(session)
	if _, ok := a.Lookup(session); ok {
		t.Fatal("a session outlived its logout")
	}
	if _, ok := a.Lookup(sessionPrefix + "nope"); ok {
		t.Fatal("an unknown session was accepted")
	}
}

// A session follows the owner's name; a new password ends it.
func TestSessionFollowsTheOwner(t *testing.T) {
	a := testAuth(t)
	session, _, ok := login(a, "", "", "alice-password")
	if !ok {
		t.Fatal("login failed")
	}
	o := testOwner(t)
	o.PasswordHash = a.owner.PasswordHash
	o.Name = "Alice L."
	a.SetPeople(o, testAgents())
	if p, ok := a.Lookup(session); !ok || p.Name != "Alice L." {
		t.Fatalf("after a rename: %+v %v", p, ok)
	}
	o.PasswordHash = hashOf(t, "new-password")
	a.SetPeople(o, testAgents())
	if _, ok := a.Lookup(session); ok {
		t.Fatal("a session outlived a new password")
	}
	if _, _, ok := login(quick(a), "", "", "alice-password"); ok {
		t.Fatal("the old password still works")
	}
	if _, _, ok := login(a, "", "", "new-password"); !ok {
		t.Fatal("the new password does not work")
	}
}

// Without a password nobody signs in with one: the owner sets it with the
// setup code first.
func TestNoPasswordNoLogin(t *testing.T) {
	a := quick(New(Owner{Token: "owner-token-0123456789"}, testAgents()))
	for _, pw := range []string{"", "anything-at-all"} {
		if _, _, ok := login(a, "", "", pw); ok {
			t.Fatalf("logged in with %q and no password set", pw)
		}
		if _, ok := password(a, "", "", pw); ok {
			t.Fatalf("SSH password %q accepted with no password set", pw)
		}
	}
	if _, _, err := a.StartSession(); err == nil {
		t.Fatal("a session started for an owner without a password")
	}
	// Agents have no password: their token is no password either.
	if _, _, ok := login(a, "", "", "bot-token-0123456789"); ok {
		t.Fatal("an agent's token logged in as a password")
	}
}

func TestStartSession(t *testing.T) {
	a := testAuth(t)
	s, p, err := a.StartSession()
	if err != nil || !p.IsOwner() {
		t.Fatalf("%+v, %v", p, err)
	}
	if got, ok := a.Lookup(s); !ok || !got.IsOwner() {
		t.Fatalf("lookup %+v %v", got, ok)
	}
}

func TestPasswordForSSH(t *testing.T) {
	a := quick(testAuth(t))
	if p, ok := password(a, "", "", "alice-password"); !ok || !p.IsOwner() {
		t.Fatalf("right password: %+v %v", p, ok)
	}
	if _, ok := password(a, "", "", "wrong-password"); ok {
		t.Fatal("a wrong password passed")
	}
}

func TestLoginRacesPasswordChange(t *testing.T) {
	a := testAuth(t)
	compare := compareHash
	t.Cleanup(func() { compareHash = compare })
	o := testOwner(t)
	o.PasswordHash = hashOf(t, "changed-password")
	compareHash = func(hash, pw []byte) error {
		a.SetPeople(o, testAgents()) // the password changes mid-comparison
		return compare(hash, pw)
	}
	if _, _, ok := login(a, "", "", "alice-password"); ok {
		t.Fatal("a login with the old password started a session after it changed")
	}
	compareHash = compare
	if _, _, ok := login(a, "", "", "changed-password"); !ok {
		t.Fatal("the new password does not work")
	}
}

// Token never honours a session, for the SSH server.
func TestTokenIgnoresSessions(t *testing.T) {
	a := testAuth(t)
	session, _, ok := login(a, "", "", "alice-password")
	if !ok {
		t.Fatal("login failed")
	}
	if _, ok := a.Token(session); ok {
		t.Fatal("Token accepted a session")
	}
	if p, ok := a.Token("bot-token-0123456789"); !ok || p.ID != botID {
		t.Fatalf("Token of an agent: %+v %v", p, ok)
	}
	if _, ok := a.Token(""); ok {
		t.Fatal("an empty token was accepted")
	}
}

// A connection of a removed agent, or one opened with a token that was
// replaced since, ends: Current refuses it, and TokenReplaced says which.
func TestCurrentEndsRemovedAgentsAndReplacedTokens(t *testing.T) {
	a := testAuth(t)
	bot, _ := a.Lookup("bot-token-0123456789")
	owner, _ := a.Lookup("alice-token-0123456789")
	session, _, _ := login(a, "", "", "alice-password")
	viaSession, _ := a.Lookup(session)
	ticket := a.IssueTicket(bot)

	// A rename changes the name, nothing else.
	agents := testAgents()
	agents[0].Name = "robot"
	same := testOwner(t)
	same.PasswordHash = a.owner.PasswordHash
	a.SetPeople(same, agents)
	if now, ok := a.Current(bot); !ok || now.Name != "robot" || !now.Same(bot.Actor) {
		t.Fatalf("after renaming: %+v %v", now, ok)
	}

	// A new token ends what the old one opened.
	agents[0].Token = "bot-token-new-0123456789"
	o := testOwner(t)
	o.Token = "alice-token-new-0123456789"
	o.PasswordHash = a.owner.PasswordHash
	a.SetPeople(o, agents)
	for _, p := range []Principal{bot, owner} {
		if _, ok := a.Current(p); ok {
			t.Errorf("%s kept its connection after its token was replaced", p.Actor)
		}
		if !a.TokenReplaced(p) {
			t.Errorf("TokenReplaced(%s) = false", p.Actor)
		}
	}
	// The owner's session is no token: it stays.
	if now, ok := a.Current(viaSession); !ok || !now.IsOwner() || a.TokenReplaced(viaSession) {
		t.Fatalf("the session after the token changed: %+v %v", now, ok)
	}

	// A removed agent is gone, with its tickets, also if an agent of its
	// ID comes back.
	a.SetPeople(o, agents[1:])
	if _, ok := a.Current(bot); ok {
		t.Fatal("a removed agent kept its connection")
	}
	if a.TokenReplaced(bot) {
		t.Fatal("a removed agent's token counts as replaced")
	}
	if _, ok := a.RedeemTicket(ticket); ok {
		t.Fatal("a removed agent's ticket still works")
	}
	a.SetPeople(o, testAgents())
	if _, ok := a.Current(bot); ok {
		t.Fatal("a connection of a removed agent became the new agent's of the same ID")
	}
	if p, ok := a.Lookup("bot-token-0123456789"); !ok || p.ID != botID {
		t.Fatalf("the agent added again: %+v %v", p, ok)
	}

	// The person on the GDB port and benchhub itself stay as they are.
	for _, p := range []Principal{LocalAdmin(), System()} {
		if now, ok := a.Current(p); !ok || now.Name != p.Name || now.ID != p.ID {
			t.Errorf("Current(%s) = %+v %v", p.Name, now, ok)
		}
		// Neither is ever taken for the owner, nor the owner for them.
		owner, _ := a.Lookup("alice-token-0123456789")
		if p.Same(owner.Actor) {
			t.Errorf("%s is the same actor as the owner", p.Name)
		}
	}
	// An owner who calls themselves like them is still the owner.
	a.SetPeople(Owner{Name: LocalName, Token: "alice-token-0123456789"}, testAgents())
	if p, _ := a.Lookup("alice-token-0123456789"); p.Same(LocalAdmin().Actor) || !p.IsOwner() {
		t.Errorf("an owner called %q: %+v", LocalName, p)
	}
	// So does nobody of an unknown kind: nobody.
	if _, ok := a.Current(Principal{Actor: target.Actor{Kind: "root", Name: "root"}}); ok {
		t.Error("an actor of no kind is current")
	}
}

// Every token is compared, whichever matches, so timing reveals nothing;
// and agents' tokens never make an owner.
func TestTokensOfOwnerAndAgentsAreApart(t *testing.T) {
	a := testAuth(t)
	for tok, want := range map[string]string{"alice-token-0123456789": "", "bot-token-0123456789": botID, "other-token-0123456789": otherID} {
		p, ok := a.Lookup(tok)
		if !ok || p.ID != want || p.IsOwner() != (want == "") {
			t.Errorf("%s: %+v %v", tok, p, ok)
		}
	}
}

func TestHashPasswordMinimum(t *testing.T) {
	if _, err := HashPassword("short12"); err == nil {
		t.Fatal("a 7-character password was hashed")
	}
	h, err := HashPassword("12345678")
	if err != nil || bcrypt.CompareHashAndPassword([]byte(h), []byte("12345678")) != nil {
		t.Fatalf("hash %q, %v", h, err)
	}
}

func TestTickets(t *testing.T) {
	a := testAuth(t)
	p, _ := a.Lookup("bot-token-0123456789")
	id := a.IssueTicket(p)
	got, ok := a.RedeemTicket(id)
	if !ok || !got.Same(p.Actor) {
		t.Fatalf("redeem %+v %v", got, ok)
	}
	if _, ok := a.RedeemTicket(id); ok {
		t.Fatal("a ticket was redeemed twice")
	}
	a.mu.Lock()
	a.tickets["old"] = ticket{p: p, expires: time.Now().Add(-time.Second)}
	a.mu.Unlock()
	if _, ok := a.RedeemTicket("old"); ok {
		t.Fatal("an expired ticket was redeemed")
	}
}

// Touch wakes whoever watches Changed, and changes nobody: every token
// works as before.
func TestTouchWakesWatchersAndChangesNobody(t *testing.T) {
	a := New(Owner{Name: "alice", Token: "owner-token-0123456789"}, []Agent{{ID: "c1a0dec1a0dec1a0dec1a0dec1a0dec1", Name: "claude", Token: "agent-token-0123456789"}})
	ch := a.Changed()
	a.Touch()
	select {
	case <-ch:
	default:
		t.Fatal("Changed was not closed")
	}
	if next := a.Changed(); next == ch {
		t.Fatal("Changed was not replaced")
	}
	for _, tok := range []string{"owner-token-0123456789", "agent-token-0123456789"} {
		if _, ok := a.Lookup(tok); !ok {
			t.Fatalf("%s stopped working", tok)
		}
	}
	if _, ok := a.Lookup("nobody-token-0123456789"); ok {
		t.Fatal("an unknown token works")
	}
}

// A connection the owner opened without a token ends with its login: a
// session's at logout and with a new password, a ticket of that session
// with it, an SSH password login's with a new password, and an SSH key
// login's when the key is removed. Other changes leave them.
func TestCurrentEndsWithTheLogin(t *testing.T) {
	a := testAuth(t)
	o := a.owner
	o.Keys = []string{"SHA256:laptop", "SHA256:desk"}
	a.SetPeople(o, testAgents())
	session, _, _ := login(a, "", "", "alice-password")
	other, _, _ := login(a, "", "", "alice-password")
	viaSession, _ := a.Lookup(session)
	viaOther, _ := a.Lookup(other)
	ticketed, ok := a.RedeemTicket(a.IssueTicket(viaSession))
	if !ok {
		t.Fatal("the session's ticket")
	}
	byPassword, ok := password(a, "", "", "alice-password")
	if !ok {
		t.Fatal("SSH password login")
	}
	byKey := Owner{Name: "alice"}.KeyPrincipal("SHA256:laptop")
	all := map[string]Principal{"session": viaSession, "other session": viaOther, "ticket": ticketed, "password": byPassword, "key": byKey}
	live := func(want ...string) {
		t.Helper()
		for name, p := range all {
			_, ok := a.Current(p)
			if ok != slices.Contains(want, name) {
				t.Errorf("%s: Current ok %v, want %v", name, ok, !ok)
			}
		}
	}
	live("session", "other session", "ticket", "password", "key")

	// A new name or token changes none of them.
	o.Name, o.Token = "al", "alice-token-new-0123456789"
	a.SetPeople(o, testAgents())
	live("session", "other session", "ticket", "password", "key")

	// Logout ends that session and its ticket, and wakes the streams.
	changed := a.Changed()
	a.Logout(session)
	select {
	case <-changed:
	default:
		t.Error("logout did not wake the streams")
	}
	live("other session", "password", "key")

	// Removing another key leaves this one; removing it ends its login.
	o.Keys = []string{"SHA256:laptop"}
	a.SetPeople(o, testAgents())
	live("other session", "password", "key")
	o.Keys = nil
	a.SetPeople(o, testAgents())
	live("other session", "password")

	// A new password ends every session and the password's login.
	o.PasswordHash = hashOf(t, "alice-new-password")
	a.SetPeople(o, testAgents())
	live()

	// The owner as a control holder knows no login, and stays the owner.
	if now, ok := a.Current(Principal{Actor: target.Actor{Kind: target.KindHuman, Name: "alice"}}); !ok || !now.IsOwner() {
		t.Fatalf("the owner as a holder: %+v %v", now, ok)
	}
}
