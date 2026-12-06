package auth

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"time"
)

// sessionSaveEvery is how often extending sessions on use is written to
// the sessions file at most. A restart may lose up to this much of a
// session's last use, which its 7 days hardly notice.
const sessionSaveEvery = time.Minute

// sessionKey is what a session is kept by: a SHA-256 hash of its secret,
// so neither memory dumps of the map nor the sessions file hold secrets
// that sign anyone in.
func sessionKey(id string) string {
	sum := sha256.Sum256([]byte(id))
	return hex.EncodeToString(sum[:])
}

// passwordStamp ties a session to the password it was started with: a
// SHA-256 hash of the user's bcrypt hash. A password changed while
// benchhub was stopped then ends the session at the next start.
func passwordStamp(hash string) string {
	sum := sha256.Sum256([]byte(hash))
	return hex.EncodeToString(sum[:])
}

// sessionFile is the JSON of the sessions file.
type sessionFile struct {
	Sessions []savedSession `json:"sessions"`
}

// savedSession is one session in the sessions file.
type savedSession struct {
	// Hash is the SHA-256 hash of the session's secret, in hex.
	Hash string `json:"hash"`
	// User named the user of a session before a hub had one owner; it is
	// no longer written.
	User string `json:"user,omitempty"`
	// Password is passwordStamp of the owner's password when the session
	// started.
	Password string    `json:"password_stamp"`
	Created  time.Time `json:"created"`
	LastUsed time.Time `json:"last_used"`
}

// KeepSessionsIn loads the browser sessions saved in path and saves them
// there from now on, so a restart or an update does not sign the owner
// out. Sessions that expired, or that started with another password than
// the owner's now, are dropped. A missing or unreadable file means no
// sessions; it is logged, not fatal.
func (a *Auth) KeepSessionsIn(path string) {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.sessionsPath = path
	raw, err := os.ReadFile(path)
	if errors.Is(err, fs.ErrNotExist) {
		a.logger().Info("no saved sessions: people sign in again", "file", path)
		return
	}
	var f sessionFile
	if err == nil {
		err = json.Unmarshal(raw, &f)
	}
	if err != nil {
		a.logger().Warn("the saved sessions cannot be read: people sign in again", "file", path, "error", err)
		return
	}
	now := time.Now()
	kept := 0
	for _, s := range f.Sessions {
		expires := s.LastUsed.Add(SessionTTL)
		if len(s.Hash) != sha256.Size*2 || now.After(expires) || a.owner.PasswordHash == "" || s.Password != passwordStamp(a.owner.PasswordHash) {
			continue
		}
		a.sessions[s.Hash] = session{stamp: s.Password, created: s.Created, expires: expires}
		kept++
	}
	if kept != len(f.Sessions) {
		a.saveSessionsLocked()
	}
}

// saveSessionsLocked writes the sessions file, when there is one. a.mu
// must be held. A failure is logged, once until a save succeeds again.
func (a *Auth) saveSessionsLocked() {
	if a.sessionsPath == "" {
		return
	}
	a.sessionsSaved = time.Now()
	f := sessionFile{Sessions: make([]savedSession, 0, len(a.sessions))}
	for k, s := range a.sessions {
		f.Sessions = append(f.Sessions, savedSession{
			Hash: k, Password: s.stamp, Created: s.created, LastUsed: s.expires.Add(-SessionTTL),
		})
	}
	err := writePrivate(a.sessionsPath, f)
	switch {
	case err != nil && !a.sessionsFailed:
		a.sessionsFailed = true
		a.logger().Warn("cannot save the sessions: a restart will sign people out", "file", a.sessionsPath, "error", err)
	case err == nil:
		a.sessionsFailed = false
	}
}

// writePrivate writes v as JSON to path atomically, readable by its owner
// only.
func writePrivate(path string, v any) error {
	body, err := json.MarshalIndent(v, "", "  ")
	if err != nil {
		return err
	}
	tmp, err := os.CreateTemp(filepath.Dir(path), ".sessions-*.json")
	if err != nil {
		return err
	}
	_ = tmp.Chmod(0o600)
	if _, err := tmp.Write(append(body, '\n')); err != nil {
		_ = tmp.Close()
		_ = os.Remove(tmp.Name())
		return err
	}
	if err := tmp.Close(); err != nil {
		_ = os.Remove(tmp.Name())
		return err
	}
	if err := os.Rename(tmp.Name(), path); err != nil {
		_ = os.Remove(tmp.Name())
		return err
	}
	return nil
}
