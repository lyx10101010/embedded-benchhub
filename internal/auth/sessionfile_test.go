package auth

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"log/slog"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"testing"
	"time"
)

// restart is a new Auth for users that keeps its sessions in path, as
// benchhub is after a restart.
func restart(users []User, path string, log *bytes.Buffer) *Auth {
	a := quick(New(users))
	if log != nil {
		a.SetLogger(slog.New(slog.NewTextHandler(log, nil)))
	}
	a.KeepSessionsIn(path)
	return a
}

func hashHex(secret string) string {
	sum := sha256.Sum256([]byte(secret))
	return hex.EncodeToString(sum[:])
}

// A session survives a restart, and the file keeps only a hash of it,
// readable by its owner only.
func TestSessionFileSurvivesRestart(t *testing.T) {
	users := testUsers(t)
	path := filepath.Join(t.TempDir(), "sessions.json")
	a := restart(users, path, nil)
	session, _, ok := login(a, "", "bob", "bob-password")
	if !ok {
		t.Fatal("login failed")
	}
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("no sessions file after a login: %v", err)
	}
	if strings.Contains(string(raw), session) || strings.Contains(string(raw), strings.TrimPrefix(session, sessionPrefix)) {
		t.Fatalf("the sessions file holds the secret: %s", raw)
	}
	if !strings.Contains(string(raw), hashHex(session)) {
		t.Fatalf("the sessions file has no hash of the session: %s", raw)
	}
	if runtime.GOOS != "windows" {
		if fi, _ := os.Stat(path); fi.Mode().Perm() != 0o600 {
			t.Fatalf("sessions file mode %v, want 0600", fi.Mode().Perm())
		}
	}

	b := restart(users, path, nil)
	if p, ok := b.Lookup(session); !ok || p.Name != "bob" {
		t.Fatalf("session after a restart: %+v %v", p, ok)
	}
	b.Logout(session)
	c := restart(users, path, nil)
	if _, ok := c.Lookup(session); ok {
		t.Fatal("a session ended before the restart came back")
	}
}

// Sessions that expired while benchhub was stopped stay ended.
func TestSessionFileDropsExpired(t *testing.T) {
	users := testUsers(t)
	path := filepath.Join(t.TempDir(), "sessions.json")
	a := restart(users, path, nil)
	session, _, _ := login(a, "", "bob", "bob-password")
	a.mu.Lock()
	s := a.sessions[sessionKey(session)]
	s.expires = time.Now().Add(-time.Second)
	a.sessions[sessionKey(session)] = s
	a.saveSessionsLocked()
	a.mu.Unlock()
	if _, ok := restart(users, path, nil).Lookup(session); ok {
		t.Fatal("an expired session came back after a restart")
	}
}

// Changing a password ends the user's sessions in the file too, also when
// it changed while benchhub was stopped; so does removing the user.
func TestSessionFileDroppedOnPasswordChange(t *testing.T) {
	users := testUsers(t)
	path := filepath.Join(t.TempDir(), "sessions.json")
	a := restart(users, path, nil)
	bob, _, _ := login(a, "", "bob", "bob-password")
	alice, _, _ := login(a, "", "alice", "alice-password")

	changed := slices.Clone(users)
	changed[1].PasswordHash = hashOf(t, "bob-new-password")
	a.SetUsers(changed)
	raw, _ := os.ReadFile(path)
	if strings.Contains(string(raw), hashHex(bob)) {
		t.Fatal("the sessions file keeps a session of a changed password")
	}
	if !strings.Contains(string(raw), hashHex(alice)) {
		t.Fatal("the sessions file lost another user's session")
	}

	// While stopped: the configuration changes, the file does not.
	alice2, _, _ := login(a, "", "alice", "alice-password")
	stopped := slices.Clone(users)
	stopped[0].PasswordHash = hashOf(t, "alice-new-password")
	b := restart(stopped, path, nil)
	if _, ok := b.Lookup(alice2); ok {
		t.Fatal("a session survived a password change made while benchhub was stopped")
	}
	bob2, _, _ := login(b, "", "bob", "bob-password")
	c := restart(stopped[:1], path, nil)
	if _, ok := c.Lookup(bob2); ok {
		t.Fatal("a session of a removed user survived a restart")
	}
}

// A corrupt or missing file means no sessions; benchhub says so once and
// goes on, and the next login writes a good file.
func TestSessionFileCorruptIsNotFatal(t *testing.T) {
	users := testUsers(t)
	path := filepath.Join(t.TempDir(), "sessions.json")
	if err := os.WriteFile(path, []byte("{not json"), 0o600); err != nil {
		t.Fatal(err)
	}
	var log bytes.Buffer
	a := restart(users, path, &log)
	if n := strings.Count(log.String(), "\n"); n != 1 || !strings.Contains(log.String(), "sessions") {
		t.Fatalf("the corrupt file was logged %d times: %s", n, log.String())
	}
	session, _, ok := login(a, "", "bob", "bob-password")
	if !ok {
		t.Fatal("login failed after a corrupt sessions file")
	}
	if _, ok := restart(users, path, nil).Lookup(session); !ok {
		t.Fatal("the sessions file was not written again")
	}

	log.Reset()
	restart(users, filepath.Join(t.TempDir(), "none.json"), &log)
	if n := strings.Count(log.String(), "\n"); n > 1 {
		t.Fatalf("a missing file was logged %d times: %s", n, log.String())
	}
}

// Using a session is saved at most once a minute, so a busy page does not
// write the file on every request.
func TestSessionFileSavesLastUseAtMostOnceAMinute(t *testing.T) {
	path := filepath.Join(t.TempDir(), "sessions.json")
	a := restart(testUsers(t), path, nil)
	session, _, _ := login(a, "", "bob", "bob-password")
	if err := os.Remove(path); err != nil {
		t.Fatal(err)
	}
	a.Lookup(session)
	if _, err := os.Stat(path); err == nil {
		t.Fatal("a use right after a save wrote the file")
	}
	a.mu.Lock()
	a.sessionsSaved = time.Now().Add(-sessionSaveEvery)
	a.mu.Unlock()
	a.Lookup(session)
	if _, err := os.Stat(path); err != nil {
		t.Fatalf("a use a minute after the last save was not written: %v", err)
	}
}

// renamed is users with the user from called to.
func renamed(users []User, from, to string) []User {
	out := slices.Clone(users)
	for i := range out {
		if out[i].Name == from {
			out[i].Name = to
		}
	}
	return out
}

// A renamed user's sessions follow the user to the new name, in memory and
// in the file; nobody else's change. The old name no longer signs in, the
// new one does with the same password.
func TestRenameKeepsSessions(t *testing.T) {
	users := testUsers(t)
	path := filepath.Join(t.TempDir(), "sessions.json")
	a := restart(users, path, nil)
	bob, _, _ := login(a, "", "bob", "bob-password")
	alice, _, _ := login(a, "", "alice", "alice-password")

	next := renamed(users, "bob", "robert")
	a.SetUsersRenaming(next, "bob", "robert")
	if p, ok := a.Lookup(bob); !ok || p.Name != "robert" || p.Admin {
		t.Fatalf("bob's session after the rename: %+v %v", p, ok)
	}
	if p, ok := a.Lookup(alice); !ok || p.Name != "alice" || !p.Admin {
		t.Fatalf("alice's session after bob's rename: %+v %v", p, ok)
	}
	if p, ok := a.Lookup("bob-token-0123456789"); !ok || p.Name != "robert" {
		t.Fatalf("bob's token after the rename: %+v %v", p, ok)
	}
	if _, _, ok := login(a, "", "bob", "bob-password"); ok {
		t.Fatal("the old name still logs in")
	}
	if _, _, ok := login(a, "", "robert", "bob-password"); !ok {
		t.Fatal("the new name does not log in with the same password")
	}

	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	var f sessionFile
	if err := json.Unmarshal(raw, &f); err != nil {
		t.Fatal(err)
	}
	for _, s := range f.Sessions {
		if s.User == "bob" {
			t.Fatalf("the sessions file still names bob: %s", raw)
		}
		if s.Hash == hashHex(bob) && s.User != "robert" {
			t.Fatalf("bob's saved session is %q's", s.User)
		}
	}
	// And after a restart.
	b := restart(next, path, nil)
	if p, ok := b.Lookup(bob); !ok || p.Name != "robert" {
		t.Fatalf("bob's session after the rename and a restart: %+v %v", p, ok)
	}
}

// Plain SetUsers, which knows nothing of a rename, ends the sessions of the
// old name; and a rename that changes the password too ends them as well.
func TestRenameWithoutFollowingOrWithNewPasswordEndsSessions(t *testing.T) {
	users := testUsers(t)
	a := quick(New(users))
	bob, _, _ := login(a, "", "bob", "bob-password")
	alice, _, _ := login(a, "", "alice", "alice-password")
	a.SetUsers(renamed(users, "bob", "robert"))
	if _, ok := a.Lookup(bob); ok {
		t.Fatal("a session followed a rename that SetUsers was not told of")
	}

	a = quick(New(users))
	bob, _, _ = login(a, "", "bob", "bob-password")
	alice, _, _ = login(a, "", "alice", "alice-password")
	next := renamed(users, "bob", "robert")
	next[1].PasswordHash = hashOf(t, "robert-password")
	a.SetUsersRenaming(next, "bob", "robert")
	if _, ok := a.Lookup(bob); ok {
		t.Fatal("bob's session survived a rename with a new password")
	}
	if _, ok := a.Lookup(alice); !ok {
		t.Fatal("alice lost her session when bob was renamed")
	}
	if _, _, ok := login(a, "", "robert", "bob-password"); ok {
		t.Fatal("the old password logs in after the rename")
	}
}
