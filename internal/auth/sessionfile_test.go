package auth

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"log/slog"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"
)

// restart is a new Auth for the owner o that keeps its sessions in path,
// as benchhub is after a restart.
func restart(o Owner, path string, log *bytes.Buffer) *Auth {
	a := quick(New(o, testAgents()))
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
	users := testOwner(t)
	path := filepath.Join(t.TempDir(), "sessions.json")
	a := restart(users, path, nil)
	session, _, ok := login(a, "", "", "alice-password")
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
	if p, ok := b.Lookup(session); !ok || !p.IsOwner() {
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
	users := testOwner(t)
	path := filepath.Join(t.TempDir(), "sessions.json")
	a := restart(users, path, nil)
	session, _, _ := login(a, "", "", "alice-password")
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

// Changing the password ends the sessions in the file too, also when it
// changed while benchhub was stopped.
func TestSessionFileDroppedOnPasswordChange(t *testing.T) {
	users := testOwner(t)
	path := filepath.Join(t.TempDir(), "sessions.json")
	a := restart(users, path, nil)
	s1, _, _ := login(a, "", "", "alice-password")

	changed := users
	changed.PasswordHash = hashOf(t, "alice-new-password")
	a.SetPeople(changed, testAgents())
	raw, _ := os.ReadFile(path)
	if strings.Contains(string(raw), hashHex(s1)) {
		t.Fatal("the sessions file keeps a session of a changed password")
	}

	// While stopped: the configuration changes, the file does not.
	s2, _, _ := login(a, "", "", "alice-new-password")
	if _, ok := restart(changed, path, nil).Lookup(s2); !ok {
		t.Fatal("a session did not survive a restart")
	}
	s3, _, _ := login(a, "", "", "alice-new-password")
	if _, ok := restart(users, path, nil).Lookup(s3); ok {
		t.Fatal("a session survived a password change made while benchhub was stopped")
	}
	// Nor does a session survive the password being taken away.
	noPassword := users
	noPassword.PasswordHash = ""
	s4, _, _ := login(restart(users, path, nil), "", "", "alice-password")
	if _, ok := restart(noPassword, path, nil).Lookup(s4); ok {
		t.Fatal("a session survived without a password")
	}
}

// A sessions file of a hub that had several users keeps the sessions
// that started with the owner's password: the administrator who became
// the owner stays signed in.
func TestSessionFileFromBeforeTheOwner(t *testing.T) {
	o := testOwner(t)
	path := filepath.Join(t.TempDir(), "sessions.json")
	now := time.Now()
	f := sessionFile{Sessions: []savedSession{
		{Hash: hashHex("bhs_alice"), User: "alice", Password: passwordStamp(o.PasswordHash), Created: now, LastUsed: now},
		{Hash: hashHex("bhs_bob"), User: "bob", Password: passwordStamp(hashOf(t, "bob-password")), Created: now, LastUsed: now},
	}}
	if err := writePrivate(path, f); err != nil {
		t.Fatal(err)
	}
	a := restart(o, path, nil)
	if p, ok := a.Lookup("bhs_alice"); !ok || !p.IsOwner() {
		t.Fatalf("the administrator's session: %+v %v", p, ok)
	}
	if _, ok := a.Lookup("bhs_bob"); ok {
		t.Fatal("another person's session became the owner's")
	}
	raw, _ := os.ReadFile(path)
	if strings.Contains(string(raw), `"user"`) {
		t.Fatalf("the file still names users: %s", raw)
	}
}

// A corrupt or missing file means no sessions; benchhub says so once and
// goes on, and the next login writes a good file.
func TestSessionFileCorruptIsNotFatal(t *testing.T) {
	users := testOwner(t)
	path := filepath.Join(t.TempDir(), "sessions.json")
	if err := os.WriteFile(path, []byte("{not json"), 0o600); err != nil {
		t.Fatal(err)
	}
	var log bytes.Buffer
	a := restart(users, path, &log)
	if n := strings.Count(log.String(), "\n"); n != 1 || !strings.Contains(log.String(), "sessions") {
		t.Fatalf("the corrupt file was logged %d times: %s", n, log.String())
	}
	session, _, ok := login(a, "", "", "alice-password")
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
	a := restart(testOwner(t), path, nil)
	session, _, _ := login(a, "", "", "alice-password")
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
