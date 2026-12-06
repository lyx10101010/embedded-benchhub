package auth

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
	"time"

	"golang.org/x/crypto/bcrypt"

	"github.com/lyx10101010/embedded-benchhub/internal/target"
)

func TestLookupAndMiddleware(t *testing.T) {
	a := New([]User{
		{Name: "me", Kind: target.KindHuman, Token: "human-secret-123456"},
		{Name: "bot", Kind: target.KindAgent, Token: "agent-secret-123456"},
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
		{"this machine without a credential", "127.0.0.1:4000", "localhost:7300", "", "", "", 401, ""},
		{"LAN with the old local header", "10.0.0.5:4000", "localhost:7300", "", "1", "", 401, ""},
		{"this machine with a token is that user", "127.0.0.1:4000", "localhost:7300", "Bearer human-secret-123456", "1", "", 200, "me"},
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
	a := New([]User{{Name: "me", Kind: target.KindHuman, Admin: true, Token: "human-secret-123456"}})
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

func TestRequireAdmin(t *testing.T) {
	ok := http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(204) })
	h := RequireAdmin(ok)
	for _, tc := range []struct {
		p      Principal
		status int
	}{
		{Principal{Actor: target.Actor{Kind: target.KindHuman, Name: "alice", Admin: true}}, 204},
		{Principal{Actor: target.Actor{Kind: target.KindHuman, Name: "share"}}, 403},
		{Principal{Actor: target.Actor{Kind: target.KindAgent, Name: "agent"}}, 403},
	} {
		rec := httptest.NewRecorder()
		req := httptest.NewRequest("POST", "/", nil)
		h.ServeHTTP(rec, req.WithContext(WithPrincipal(req.Context(), tc.p)))
		if rec.Code != tc.status {
			t.Errorf("%+v: %d", tc.p, rec.Code)
		}
		if tc.status == 403 && !strings.Contains(rec.Body.String(), "only benchhub's administrators can change devices, users and settings") {
			t.Errorf("%+v: %s", tc.p, rec.Body)
		}
	}
}

func TestSetUsersReplacesTokens(t *testing.T) {
	a := New([]User{{Name: "bot", Kind: target.KindAgent, Token: "old-secret-12345678"}})
	a.SetUsers([]User{{Name: "bot", Kind: target.KindAgent, Token: "new-secret-12345678"}})
	if _, ok := a.Lookup("old-secret-12345678"); ok {
		t.Fatal("old secret still accepted")
	}
	if _, ok := a.Lookup("new-secret-12345678"); !ok {
		t.Fatal("new secret rejected")
	}
	if _, ok := a.Lookup(""); ok {
		t.Fatal("an empty secret was accepted")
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

func testUsers(t *testing.T) []User {
	return []User{
		{Name: "alice", Kind: target.KindHuman, Admin: true, PasswordHash: hashOf(t, "alice-password"), Token: "alice-token-0123456789"},
		{Name: "bob", Kind: target.KindHuman, PasswordHash: hashOf(t, "bob-password"), Token: "bob-token-0123456789"},
		{Name: "bot", Kind: target.KindAgent, Token: "bot-token-0123456789"},
	}
}

func TestLookupTokenAndSession(t *testing.T) {
	a := quick(New(testUsers(t)))
	p, ok := a.Lookup("alice-token-0123456789")
	if !ok || p.Name != "alice" || p.Kind != target.KindHuman || !p.Admin {
		t.Fatalf("alice's token: %+v %v", p, ok)
	}
	if p, ok := a.Lookup("bot-token-0123456789"); !ok || p.Kind != target.KindAgent || p.Admin {
		t.Fatalf("bot's token: %+v %v", p, ok)
	}

	session, p, ok := login(a, "", "bob", "bob-password")
	if !ok || p.Name != "bob" || p.Admin {
		t.Fatalf("login: %+v %v", p, ok)
	}
	if !strings.HasPrefix(session, "bhs_") || len(session) != len("bhs_")+64 {
		t.Fatalf("session %q", session)
	}
	if again, _, _ := login(a, "", "bob", "bob-password"); again == session {
		t.Fatal("two logins share a session")
	}
	if p, ok := a.Lookup(session); !ok || p.Name != "bob" {
		t.Fatalf("session lookup: %+v %v", p, ok)
	}

	// Lookup extends the session; an expired one is refused.
	a.mu.Lock()
	s := a.sessions[sessionKey(session)]
	s.expires = time.Now().Add(time.Minute)
	a.sessions[sessionKey(session)] = s
	a.mu.Unlock()
	if _, ok := a.Lookup(session); !ok {
		t.Fatal("session refused before it expired")
	}
	a.mu.Lock()
	extended := a.sessions[sessionKey(session)].expires
	a.mu.Unlock()
	if time.Until(extended) < SessionTTL-time.Minute {
		t.Fatalf("session not extended: expires in %v", time.Until(extended))
	}
	a.mu.Lock()
	s = a.sessions[sessionKey(session)]
	s.expires = time.Now().Add(-time.Second)
	a.sessions[sessionKey(session)] = s
	a.mu.Unlock()
	if _, ok := a.Lookup(session); ok {
		t.Fatal("expired session accepted")
	}

	session, _, _ = login(a, "", "bob", "bob-password")
	a.Logout(session)
	if _, ok := a.Lookup(session); ok {
		t.Fatal("session accepted after logout")
	}
	if _, ok := a.Lookup("bhs_" + strings.Repeat("0", 64)); ok {
		t.Fatal("made-up session accepted")
	}
}

func TestSessionFollowsUserChanges(t *testing.T) {
	users := testUsers(t)
	a := quick(New(users))
	session, p, ok := login(a, "", "alice", "alice-password")
	if !ok || !p.Admin {
		t.Fatalf("login: %+v %v", p, ok)
	}
	bobSession, _, _ := login(a, "", "bob", "bob-password")

	// Auth keeps its own copy: changing the caller's slice changes nothing
	// until SetUsers, and nothing after it.
	users[0].Admin = false
	if p, ok := a.Lookup(session); !ok || !p.Admin {
		t.Fatalf("the caller's slice changed auth: %+v %v", p, ok)
	}
	a.SetUsers(users)
	users[0].Admin = true
	if p, ok := a.Lookup(session); !ok || p.Admin || p.BLE {
		t.Fatalf("after losing admin: %+v %v", p, ok)
	}
	users[0].Admin = false

	a.SetUsers(users[1:])
	if _, ok := a.Lookup(session); ok {
		t.Fatal("a removed user's session still works")
	}
	if _, ok := a.Lookup("alice-token-0123456789"); ok {
		t.Fatal("a removed user's token still works")
	}
	// A user who comes back with the same name does not get old sessions.
	a.SetUsers(users)
	if _, ok := a.Lookup(session); ok {
		t.Fatal("a session came back with its user")
	}
	if _, ok := a.Lookup(bobSession); !ok {
		t.Fatal("bob lost his session")
	}
}

// A new password ends the sessions started with the old one: whoever
// learned it is signed out. Other users keep theirs.
func TestPasswordChangeEndsSessions(t *testing.T) {
	users := testUsers(t)
	a := quick(New(users))
	alice, _, _ := login(a, "", "alice", "alice-password")
	bob, _, _ := login(a, "", "bob", "bob-password")

	changed := slices.Clone(users)
	changed[1].Token = "bob-new-token-0123456789"
	a.SetUsers(changed)
	if _, ok := a.Lookup(bob); !ok {
		t.Fatal("a new token ended bob's session")
	}
	changed[1].PasswordHash = hashOf(t, "bob-new-password")
	a.SetUsers(changed)
	if _, ok := a.Lookup(bob); ok {
		t.Fatal("bob's session survived a new password")
	}
	if _, ok := a.Lookup(alice); !ok {
		t.Fatal("alice lost her session when bob's password changed")
	}
	if _, _, ok := login(a, "", "bob", "bob-password"); ok {
		t.Fatal("the old password still logs in")
	}
	if _, _, ok := login(a, "", "bob", "bob-new-password"); !ok {
		t.Fatal("the new password does not log in")
	}
	// Removing the password ends the sessions too.
	changed[0].PasswordHash = ""
	a.SetUsers(changed)
	if _, ok := a.Lookup(alice); ok {
		t.Fatal("alice's session survived the removal of her password")
	}
}

func TestLoginDoesNotRevealUsers(t *testing.T) {
	a := quick(New(testUsers(t)))
	calls := 0
	compare := compareHash
	compareHash = func(hash, pw []byte) error {
		calls++
		return compare(hash, pw)
	}
	t.Cleanup(func() { compareHash = compare })

	for _, c := range []struct{ name, pw string }{
		{"nobody", "alice-password"},
		{"alice", "wrong-password"},
		{"bot", "anything-at-all"},
		{"", ""},
	} {
		calls = 0
		if s, p, ok := login(a, "", c.name, c.pw); ok || s != "" || p.Name != "" {
			t.Errorf("login %q/%q: %q %+v %v", c.name, c.pw, s, p, ok)
		}
		if calls != 1 {
			t.Errorf("login %q: %d hash comparisons, want 1", c.name, calls)
		}
		calls = 0
		if _, ok := password(a, "", c.name, c.pw); ok {
			t.Errorf("password %q/%q accepted", c.name, c.pw)
		}
		if calls != 1 {
			t.Errorf("password %q: %d hash comparisons, want 1", c.name, calls)
		}
	}
	if p, ok := password(a, "", "alice", "alice-password"); !ok || p.Name != "alice" || !p.Admin {
		t.Fatalf("SSH password: %+v %v", p, ok)
	}
}

// A password that changes while the old one is being compared must not
// still sign anyone in: the comparison is slow and runs unlocked.
func TestLoginRacesPasswordChange(t *testing.T) {
	users := testUsers(t)
	a := quick(New(users))
	compare := compareHash
	t.Cleanup(func() { compareHash = compare })
	changed := slices.Clone(users)
	changed[1].PasswordHash = hashOf(t, "bob-new-password")
	compareHash = func(hash, pw []byte) error {
		err := compare(hash, pw)
		a.SetUsers(changed) // bob's password changes mid-comparison
		return err
	}
	if id, p, ok := login(a, "", "bob", "bob-password"); ok || id != "" || p.Name != "" {
		t.Fatalf("login with a password that changed meanwhile: %q %+v %v", id, p, ok)
	}
	a.mu.RLock()
	n := len(a.sessions)
	a.mu.RUnlock()
	if n != 0 {
		t.Fatalf("%d sessions exist after a refused login", n)
	}
	// The same for the SSH password check.
	a.SetUsers(users)
	if p, ok := password(a, "", "bob", "bob-password"); ok {
		t.Fatalf("SSH password accepted after it changed: %+v", p)
	}
	compareHash = compare
	if _, _, ok := login(a, "", "bob", "bob-new-password"); !ok {
		t.Fatal("the new password does not log in")
	}
}

func TestTokenIgnoresSessions(t *testing.T) {
	a := quick(New(testUsers(t)))
	id, _, ok := login(a, "", "bob", "bob-password")
	if !ok {
		t.Fatal("login failed")
	}
	if _, ok := a.Lookup(id); !ok {
		t.Fatal("Lookup refuses a session")
	}
	if _, ok := a.Token(id); ok {
		t.Fatal("Token accepted a browser session")
	}
	if _, ok := a.Token(""); ok {
		t.Fatal("Token accepted an empty secret")
	}
	if p, ok := a.Token("bob-token-0123456789"); !ok || p.Name != "bob" {
		t.Fatalf("Token = %+v %v", p, ok)
	}
}

func TestAgentHasNoPasswordLogin(t *testing.T) {
	// Configuration refuses an agent with a password; auth refuses it too.
	a := quick(New([]User{{Name: "bot", Kind: target.KindAgent, PasswordHash: hashOf(t, "bot-password"), Token: "bot-token-0123456789"}}))
	if _, _, ok := login(a, "", "bot", "bot-password"); ok {
		t.Fatal("an agent logged in with a password")
	}
	if _, ok := password(a, "", "bot", "bot-password"); ok {
		t.Fatal("an agent logged in over SSH with a password")
	}
	// A human without a password cannot log in with an empty one.
	a = quick(New([]User{{Name: "carol", Kind: target.KindHuman, Token: "carol-token-0123456789"}}))
	if _, _, ok := login(a, "", "carol", ""); ok {
		t.Fatal("a human without a password logged in")
	}
}

func TestHashPasswordMinimum(t *testing.T) {
	if _, err := HashPassword("short12"); err == nil {
		t.Fatal("a 7-character password was hashed")
	}
	h, err := HashPassword("12345678")
	if err != nil || !strings.HasPrefix(h, "$2") {
		t.Fatalf("hash %q %v", h, err)
	}
	if err := bcrypt.CompareHashAndPassword([]byte(h), []byte("12345678")); err != nil {
		t.Fatal(err)
	}
	if cost, _ := bcrypt.Cost([]byte(h)); cost != bcrypt.DefaultCost {
		t.Fatalf("cost %d", cost)
	}
}

func TestBLEFromAdmin(t *testing.T) {
	a := New([]User{
		{Name: "admin", Kind: target.KindHuman, Admin: true, Token: "admin-token-0123456789"},
		{Name: "plain", Kind: target.KindHuman, Token: "plain-token-0123456789"},
		{Name: "radio", Kind: target.KindAgent, BLE: true, Token: "radio-token-0123456789"},
	})
	for token, want := range map[string]bool{"admin-token-0123456789": true, "plain-token-0123456789": false, "radio-token-0123456789": true} {
		if p, ok := a.Lookup(token); !ok || p.BLE != want {
			t.Errorf("%s: %+v %v, want BLE %v", token, p, ok, want)
		}
	}
	if !LocalAdmin().BLE || !LocalAdmin().Admin {
		t.Fatalf("local admin %+v", LocalAdmin())
	}
}

func TestTicketsAreSingleUseAndExpire(t *testing.T) {
	a := New(nil)
	me := Principal{Actor: target.Actor{Kind: target.KindHuman, Name: "me", Admin: true}, BLE: true}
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

// Current answers who a principal is now: a demoted administrator is no
// longer one, a removed user is nobody, and the person on the loopback GDB
// port and benchhub itself are not users at all.
func TestCurrentFollowsUserChanges(t *testing.T) {
	a := New([]User{{Name: "root", Kind: target.KindHuman, Admin: true, Token: "root-secret-0123456"}})
	root, _ := a.Lookup("root-secret-0123456")
	changed := a.Changed()
	select {
	case <-changed:
		t.Fatal("Changed fired before any change")
	default:
	}

	a.SetUsers([]User{{Name: "root", Kind: target.KindHuman, Token: "root-secret-0123456"}})
	select {
	case <-changed:
	default:
		t.Fatal("Changed did not fire when the users changed")
	}
	if now, ok := a.Current(root); !ok || now.Admin || now.BLE || now.Name != "root" {
		t.Fatalf("root after demotion = %+v %v", now, ok)
	}

	a.SetUsers(nil)
	if now, ok := a.Current(root); ok {
		t.Fatalf("root after removal = %+v, still there", now)
	}
	if now, ok := a.Current(LocalAdmin()); !ok || now != LocalAdmin() {
		t.Fatalf("the person on a GDB port = %+v %v", now, ok)
	}
	self := Principal{Actor: target.Actor{Kind: target.KindHuman, Name: SystemName, Admin: true}}
	if now, ok := a.Current(self); !ok || now != self {
		t.Fatalf("benchhub itself = %+v %v", now, ok)
	}
}

// Swapping two names by renames (alice→tmp, bob→alice, tmp→bob) must not
// make the old alice's ticket or stream principal the new alice: the
// name went away in between, so it is someone else now.
func TestSwappedNamesAreOtherUsers(t *testing.T) {
	alice := User{Name: "alice", Kind: target.KindHuman, Token: "alice-token-0123456789"}
	bob := User{Name: "bob", Kind: target.KindHuman, Admin: true, Token: "bob-token-0123456789"}
	a := New([]User{alice, bob})
	old, ok := a.Lookup(alice.Token)
	if !ok {
		t.Fatal("alice's token")
	}
	ticket := a.IssueTicket(old)
	early := a.IssueTicket(old)

	tmp := alice
	tmp.Name = "tmp"
	a.SetUsersRenaming([]User{tmp, bob}, "alice", "tmp")
	newAlice := bob
	newAlice.Name = "alice"
	a.SetUsersRenaming([]User{tmp, newAlice}, "bob", "alice")
	newBob := alice
	newBob.Name = "bob"
	a.SetUsersRenaming([]User{newBob, newAlice}, "tmp", "bob")

	if _, ok := a.RedeemTicket(ticket); ok {
		t.Fatal("a ticket of the old alice was redeemed after the swap")
	}
	if _, ok := a.RedeemTicket(early); ok {
		t.Fatal("a second ticket of the old alice was redeemed after the swap")
	}
	if p, ok := a.Current(old); ok {
		t.Fatalf("the old alice's principal is now %+v", p)
	}
	// Who signs in now is who the name belongs to now.
	if p, ok := a.Lookup(bob.Token); !ok || p.Name != "alice" || !p.Admin {
		t.Fatalf("bob's token after the swap: %+v %v", p, ok)
	}
	if p, ok := a.Lookup(alice.Token); !ok {
		t.Fatal("alice's token after the swap")
	} else if now, ok := a.Current(p); !ok || now.Name != "bob" || now.Admin {
		t.Fatalf("the new bob: %+v %v", now, ok)
	}
}

// A connection opened with a personal token ends when the token is
// replaced: by "New token", or by setup claiming the account, which may
// make it an administrator's. Whoever held the old token must not keep
// the user's rights. A browser session of the same user follows the
// change as before, and the principal keeps a hash of the token, never
// the token.
func TestReplacedTokenEndsTokenLogins(t *testing.T) {
	const oldTok, newTok = "alice-token-0123456789", "alice-token-9876543210"
	pw, err := HashPassword("alice-password")
	if err != nil {
		t.Fatal(err)
	}
	alice := User{Name: "alice", Kind: target.KindHuman, Token: oldTok, PasswordHash: pw}
	a := New([]User{alice})
	byToken, ok := a.Lookup(oldTok)
	if !ok {
		t.Fatal("alice's token")
	}
	if strings.Contains(fmt.Sprintf("%#v", byToken), oldTok) {
		t.Fatalf("the principal holds the token: %#v", byToken)
	}
	sshLogin, _ := a.Token(oldTok)
	_, bySession, err := a.Login("", "alice", "alice-password")
	if err != nil {
		t.Fatal(err)
	}
	ticket := a.IssueTicket(byToken)

	// Other changes leave a token login alone, also after Current.
	a.SetUsers([]User{alice, {Name: "bob", Kind: target.KindHuman}})
	now, ok := a.Current(byToken)
	if !ok || a.TokenReplaced(byToken) {
		t.Fatalf("token login after an unrelated change: %+v %v", now, ok)
	}

	claimed := alice
	claimed.Token, claimed.Admin = newTok, true
	a.SetUsers([]User{claimed})
	for name, p := range map[string]Principal{"token": byToken, "ssh": sshLogin, "token after Current": now} {
		if got, ok := a.Current(p); ok {
			t.Errorf("%s login after the token was replaced: %+v", name, got)
		}
		if !a.TokenReplaced(p) {
			t.Errorf("%s login: TokenReplaced is false", name)
		}
	}
	if p, ok := a.RedeemTicket(ticket); ok {
		if got, ok := a.Current(p); ok {
			t.Errorf("a ticket of the old token after the change: %+v", got)
		}
	}
	if got, ok := a.Current(bySession); !ok || !got.Admin || a.TokenReplaced(bySession) {
		t.Errorf("browser session after the token change: %+v %v", got, ok)
	}
	if p, ok := a.Lookup(newTok); !ok || !p.Admin {
		t.Errorf("the new token: %+v %v", p, ok)
	} else if got, ok := a.Current(p); !ok || !got.Admin {
		t.Errorf("the new token's login: %+v %v", got, ok)
	}

	// A token taken away ends its logins as well.
	p, _ := a.Lookup(newTok)
	noToken := claimed
	noToken.Token = ""
	a.SetUsers([]User{noToken})
	if got, ok := a.Current(p); ok {
		t.Errorf("token login after the token was removed: %+v", got)
	}
	// A user who is gone is not a replaced token.
	a.SetUsers(nil)
	if a.TokenReplaced(p) {
		t.Error("TokenReplaced for a removed user")
	}
}
