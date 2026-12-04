package auth

import (
	"crypto/rand"
	"encoding/hex"
	"fmt"
	"time"

	"golang.org/x/crypto/bcrypt"

	"github.com/lyx10101010/embedded-benchhub/internal/target"
)

// SessionTTL is how long a browser session lasts without being used. Each
// use extends it.
const SessionTTL = 7 * 24 * time.Hour

// sessionPrefix marks a session, so it never looks like a user's token.
const sessionPrefix = "bhs_"

// MinPasswordLength is the shortest password HashPassword accepts.
const MinPasswordLength = 8

// session is a person's login from a browser. It names the user rather
// than holding a principal, so changes to the user apply at once.
type session struct {
	user    string
	expires time.Time
}

// dummyHash is compared against when a login names no user, or a user
// without a password, so a failed login takes as long whether or not the
// name exists. It is the hash of a throwaway string.
const dummyHash = "$2a$10$tdig2jOycYwulZEmMptGeeh5YD30e7sQser.6HwMrWSQ7nE2H0t8a"

// compareHash is bcrypt's comparison; tests count its calls.
var compareHash = bcrypt.CompareHashAndPassword

// HashPassword returns the bcrypt hash of pw for a user's password_hash.
func HashPassword(pw string) (string, error) {
	if len(pw) < MinPasswordLength {
		return "", fmt.Errorf("a password needs at least %d characters", MinPasswordLength)
	}
	h, err := bcrypt.GenerateFromPassword([]byte(pw), bcrypt.DefaultCost)
	if err != nil {
		return "", err
	}
	return string(h), nil
}

// checkPassword returns the user whose name and password match, as that
// user was when the comparison began. It costs one bcrypt comparison
// whatever the outcome. The comparison is slow and runs unlocked, so the
// caller must confirm with stillCurrentLocked that the password did not
// change meanwhile.
func (a *Auth) checkPassword(name, password string) (User, bool) {
	a.mu.RLock()
	u, found := a.userLocked(name)
	a.mu.RUnlock()
	// Agents log in with their token only.
	if !found || u.PasswordHash == "" || u.Kind != target.KindHuman {
		_ = a.throttle.compare([]byte(dummyHash), []byte(password))
		return User{}, false
	}
	if a.throttle.compare([]byte(u.PasswordHash), []byte(password)) != nil {
		return User{}, false
	}
	return u, true
}

// stillCurrentLocked returns the user named u.Name as configured now, if
// the password hash is the one that was compared. a.mu must be held.
func (a *Auth) stillCurrentLocked(u User) (User, bool) {
	now, ok := a.userLocked(u.Name)
	if !ok || now.PasswordHash != u.PasswordHash {
		return User{}, false
	}
	return now, true
}

// Login checks a person's name and password and starts a browser session.
// from is the address the login comes from: failures slow down the next
// attempts from it, and the next attempts for the same name.
func (a *Auth) Login(from, name, password string) (id string, p Principal, ok bool) {
	if !a.throttle.wait(from, name) {
		return "", Principal{}, false
	}
	defer func() { a.throttle.record(from, name, ok) }()
	checked, ok := a.checkPassword(name, password)
	if !ok {
		return "", Principal{}, false
	}
	b := make([]byte, 32)
	if _, err := rand.Read(b); err != nil {
		panic(err)
	}
	id = sessionPrefix + hex.EncodeToString(b)
	now := time.Now()
	a.mu.Lock()
	defer a.mu.Unlock()
	// The password may have changed while it was compared: then it is no
	// longer the user's, and no session starts.
	u, ok := a.stillCurrentLocked(checked)
	if !ok {
		return "", Principal{}, false
	}
	for k, s := range a.sessions {
		if now.After(s.expires) {
			delete(a.sessions, k)
		}
	}
	a.sessions[id] = session{user: u.Name, expires: now.Add(SessionTTL)}
	return id, u.Principal(), true
}

// Logout ends a session.
func (a *Auth) Logout(id string) {
	a.mu.Lock()
	defer a.mu.Unlock()
	delete(a.sessions, id)
}

// Password checks a person's name and password without starting a
// session, for the SSH server. from is as for Login.
func (a *Auth) Password(from, name, password string) (p Principal, ok bool) {
	if !a.throttle.wait(from, name) {
		return Principal{}, false
	}
	defer func() { a.throttle.record(from, name, ok) }()
	checked, ok := a.checkPassword(name, password)
	if !ok {
		return Principal{}, false
	}
	a.mu.RLock()
	defer a.mu.RUnlock()
	u, ok := a.stillCurrentLocked(checked)
	if !ok {
		return Principal{}, false
	}
	return u.Principal(), true
}

// sessionLocked resolves and extends a session. a.mu must be held for
// writing.
func (a *Auth) sessionLocked(id string) (Principal, bool) {
	s, ok := a.sessions[id]
	if !ok {
		return Principal{}, false
	}
	now := time.Now()
	if now.After(s.expires) {
		delete(a.sessions, id)
		return Principal{}, false
	}
	u, ok := a.userLocked(s.user)
	if !ok {
		delete(a.sessions, id)
		return Principal{}, false
	}
	s.expires = now.Add(SessionTTL)
	a.sessions[id] = s
	return u.Principal(), true
}
