package auth

import (
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"time"
	"unicode/utf8"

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
	user string
	// stamp is passwordStamp of the user's password when the session
	// started.
	stamp   string
	created time.Time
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
// attempts from it, and the next attempts for the same name. It fails
// with ErrBadLogin, or with a *TooManyAttemptsError when the attempt's
// turn is too far away.
func (a *Auth) Login(from, name, password string) (string, Principal, error) {
	if err := a.turn(from, name, "web"); err != nil {
		return "", Principal{}, err
	}
	ok := false
	defer func() { a.throttle.record(from, name, ok) }()
	checked, found := a.checkPassword(name, password)
	if !found {
		return "", Principal{}, ErrBadLogin
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	// The password may have changed while it was compared: then it is no
	// longer the user's, and no session starts.
	u, found := a.stillCurrentLocked(checked)
	if !found {
		return "", Principal{}, ErrBadLogin
	}
	ok = true
	return a.startSessionLocked(u), u.Principal(), nil
}

// StartSession starts a browser session for the user name without a
// password, for a caller that checked who it is some other way: the setup
// code that created the user. The user must have a password, as every
// session's user does.
func (a *Auth) StartSession(name string) (string, Principal, error) {
	a.mu.Lock()
	defer a.mu.Unlock()
	u, found := a.userLocked(name)
	if !found || u.PasswordHash == "" || u.Kind != target.KindHuman {
		return "", Principal{}, ErrBadLogin
	}
	return a.startSessionLocked(u), u.Principal(), nil
}

// startSessionLocked starts a session for u, drops expired ones and saves
// them. a.mu must be held for writing.
func (a *Auth) startSessionLocked(u User) string {
	b := make([]byte, 32)
	if _, err := rand.Read(b); err != nil {
		panic(err)
	}
	id := sessionPrefix + hex.EncodeToString(b)
	now := time.Now()
	for k, s := range a.sessions {
		if now.After(s.expires) {
			delete(a.sessions, k)
		}
	}
	a.sessions[sessionKey(id)] = session{user: u.Name, stamp: passwordStamp(u.PasswordHash), created: now, expires: now.Add(SessionTTL)}
	a.saveSessionsLocked()
	return id
}

// Logout ends a session.
func (a *Auth) Logout(id string) {
	a.mu.Lock()
	defer a.mu.Unlock()
	k := sessionKey(id)
	if _, ok := a.sessions[k]; ok {
		delete(a.sessions, k)
		a.saveSessionsLocked()
	}
}

// Password checks a person's name and password without starting a
// session, for the SSH server. from and the errors are as for Login.
func (a *Auth) Password(from, name, password string) (Principal, error) {
	if err := a.turn(from, name, "ssh"); err != nil {
		return Principal{}, err
	}
	ok := false
	defer func() { a.throttle.record(from, name, ok) }()
	checked, found := a.checkPassword(name, password)
	if !found {
		return Principal{}, ErrBadLogin
	}
	a.mu.RLock()
	defer a.mu.RUnlock()
	u, found := a.stillCurrentLocked(checked)
	if !found {
		return Principal{}, ErrBadLogin
	}
	ok = true
	return u.Principal(), nil
}

// ErrBadLogin refuses a password login. It does not say whether the user
// exists.
var ErrBadLogin = errors.New("wrong user name or password")

// ErrTooManyAttempts is what a *TooManyAttemptsError is.
var ErrTooManyAttempts = errors.New("too many failed logins")

// TooManyAttemptsError refuses a password login at once, without
// checking the password, because failed logins for the same name or from
// the same address have pushed its turn too far away. Unknown names are
// counted like users, so it tells nothing about which users exist.
type TooManyAttemptsError struct {
	// RetryAfter is when an attempt has a turn again.
	RetryAfter time.Duration
}

func (e *TooManyAttemptsError) Error() string {
	return fmt.Sprintf("too many failed logins for this user name or from this address; try again in %d seconds", retrySeconds(e.RetryAfter))
}

// Is makes errors.Is(err, ErrTooManyAttempts) true.
func (e *TooManyAttemptsError) Is(target error) bool { return target == ErrTooManyAttempts }

// RetrySeconds is RetryAfter in whole seconds, rounded up, at least 1:
// the value of an HTTP Retry-After header.
func (e *TooManyAttemptsError) RetrySeconds() int { return retrySeconds(e.RetryAfter) }

func retrySeconds(d time.Duration) int {
	return max(1, int((d+time.Second-1)/time.Second))
}

// turn waits for the attempt's turn. When the turn is too far away it
// logs a warning, so the owner of an account under attack can see it in
// the log, and refuses the attempt.
func (a *Auth) turn(from, name, via string) error {
	retry, ok := a.throttle.wait(from, name)
	if ok {
		return nil
	}
	a.logger().Warn("login refused: too many failed logins for this user name or from this address",
		"user", logName(name), "from", from, "via", via, "retry_after", retry.Round(time.Second))
	return &TooManyAttemptsError{RetryAfter: retry}
}

// logName is name as the log shows it: a name can be up to a request
// body long, so a long one is cut short.
func logName(name string) string {
	const most = 64
	if len(name) <= most {
		return name
	}
	cut := most
	for cut > 0 && !utf8.RuneStart(name[cut]) {
		cut--
	}
	return name[:cut] + "…"
}

// sessionLocked resolves and extends a session. a.mu must be held for
// writing.
func (a *Auth) sessionLocked(id string) (Principal, bool) {
	k := sessionKey(id)
	s, ok := a.sessions[k]
	if !ok {
		return Principal{}, false
	}
	now := time.Now()
	u, ok := a.userLocked(s.user)
	if !ok || now.After(s.expires) {
		delete(a.sessions, k)
		a.saveSessionsLocked()
		return Principal{}, false
	}
	s.expires = now.Add(SessionTTL)
	a.sessions[k] = s
	if now.Sub(a.sessionsSaved) >= sessionSaveEvery {
		a.saveSessionsLocked()
	}
	return u.Principal(), true
}
