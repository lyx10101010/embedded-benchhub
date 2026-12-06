package auth

import (
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"time"
	"unicode/utf8"

	"golang.org/x/crypto/bcrypt"
)

// SessionTTL is how long a browser session lasts without being used. Each
// use extends it.
const SessionTTL = 7 * 24 * time.Hour

// sessionPrefix marks a session, so it never looks like a user's token.
const sessionPrefix = "bhs_"

// MinPasswordLength is the shortest password HashPassword accepts.
const MinPasswordLength = 8

// session is the owner's login from a browser. It holds no principal,
// so a change of the owner's name applies at once.
type session struct {
	// stamp is passwordStamp of the owner's password when the session
	// started.
	stamp   string
	created time.Time
	expires time.Time
}

// dummyHash is compared against while the owner has no password, so a
// failed login takes as long either way. It is the hash of a throwaway
// string.
const dummyHash = "$2a$10$tdig2jOycYwulZEmMptGeeh5YD30e7sQser.6HwMrWSQ7nE2H0t8a"

// compareHash is bcrypt's comparison; tests count its calls.
var compareHash = bcrypt.CompareHashAndPassword

// HashPassword returns the bcrypt hash of pw for the owner's
// password_hash.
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

// checkPassword returns the owner when password is the owner's, as the
// owner was when the comparison began. It costs one bcrypt comparison
// whatever the outcome. The comparison is slow and runs unlocked, so the
// caller must confirm with stillCurrentLocked that the password did not
// change meanwhile.
func (a *Auth) checkPassword(password string) (Owner, bool) {
	a.mu.RLock()
	o := a.owner
	a.mu.RUnlock()
	if o.PasswordHash == "" {
		_ = a.throttle.compare([]byte(dummyHash), []byte(password))
		return Owner{}, false
	}
	if a.throttle.compare([]byte(o.PasswordHash), []byte(password)) != nil {
		return Owner{}, false
	}
	return o, true
}

// stillCurrentLocked returns the owner as configured now, if the password
// hash is the one that was compared. a.mu must be held.
func (a *Auth) stillCurrentLocked(o Owner) (Owner, bool) {
	if a.owner.PasswordHash == "" || a.owner.PasswordHash != o.PasswordHash {
		return Owner{}, false
	}
	return a.owner, true
}

// Login checks the owner's password and starts a browser session. from is
// the address the login comes from: failures slow down the next attempts
// from it, and count toward a hub-wide limit that only guessing from many
// addresses reaches (throttle.go). It fails with
// ErrBadLogin, or with a *TooManyAttemptsError when the attempt's turn is
// too far away.
func (a *Auth) Login(from, password string) (string, Principal, error) {
	if err := a.turn(from, "web"); err != nil {
		return "", Principal{}, err
	}
	ok := false
	defer func() { a.throttle.record(from, ok) }()
	checked, found := a.checkPassword(password)
	if !found {
		return "", Principal{}, ErrBadLogin
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	// The password may have changed while it was compared: then it is no
	// longer the owner's, and no session starts.
	o, found := a.stillCurrentLocked(checked)
	if !found {
		return "", Principal{}, ErrBadLogin
	}
	ok = true
	id := a.startSessionLocked(o)
	return id, a.sessionPrincipalLocked(id), nil
}

// StartSession starts a browser session for the owner without a password,
// for a caller that checked who it is some other way: the setup code that
// set the password. The owner must have a password, as every session's
// owner does.
func (a *Auth) StartSession() (string, Principal, error) {
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.owner.PasswordHash == "" {
		return "", Principal{}, ErrBadLogin
	}
	id := a.startSessionLocked(a.owner)
	return id, a.sessionPrincipalLocked(id), nil
}

// sessionPrincipalLocked is the owner as a caller who signed in with the
// session id: tickets and streams it opens end with the session. a.mu
// must be held.
func (a *Auth) sessionPrincipalLocked(id string) Principal {
	p := ownerPrincipal(a.owner)
	p.session = sessionKey(id)
	return p
}

// startSessionLocked starts a session for o, drops expired ones and saves
// them. a.mu must be held for writing.
func (a *Auth) startSessionLocked(o Owner) string {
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
	a.sessions[sessionKey(id)] = session{stamp: passwordStamp(o.PasswordHash), created: now, expires: now.Add(SessionTTL)}
	a.saveSessionsLocked()
	return id
}

// Logout ends a session, and the streams and tickets it opened.
func (a *Auth) Logout(id string) {
	a.mu.Lock()
	defer a.mu.Unlock()
	k := sessionKey(id)
	if _, ok := a.sessions[k]; ok {
		delete(a.sessions, k)
		a.saveSessionsLocked()
		// Open streams look again at once (Changed).
		close(a.changed)
		a.changed = make(chan struct{})
	}
}

// Password checks the owner's password without starting a session, for
// the SSH server. from and the errors are as for Login.
func (a *Auth) Password(from, password string) (Principal, error) {
	if err := a.turn(from, "ssh"); err != nil {
		return Principal{}, err
	}
	ok := false
	defer func() { a.throttle.record(from, ok) }()
	checked, found := a.checkPassword(password)
	if !found {
		return Principal{}, ErrBadLogin
	}
	a.mu.RLock()
	defer a.mu.RUnlock()
	o, found := a.stillCurrentLocked(checked)
	if !found {
		return Principal{}, ErrBadLogin
	}
	ok = true
	p := ownerPrincipal(o)
	p.stamp = passwordStamp(o.PasswordHash)
	return p, nil
}

// ErrBadLogin refuses a password login.
var ErrBadLogin = errors.New("wrong password")

// ErrTooManyAttempts is what a *TooManyAttemptsError is.
var ErrTooManyAttempts = errors.New("too many failed logins")

// TooManyAttemptsError refuses a password login at once, without
// checking the password, because failed logins from the same address, or
// from many addresses together, have pushed its turn too far away.
type TooManyAttemptsError struct {
	// RetryAfter is when an attempt has a turn again.
	RetryAfter time.Duration
}

func (e *TooManyAttemptsError) Error() string {
	return fmt.Sprintf("too many failed logins; try again in %d seconds", retrySeconds(e.RetryAfter))
}

// Is makes errors.Is(err, ErrTooManyAttempts) true.
func (e *TooManyAttemptsError) Is(target error) bool { return target == ErrTooManyAttempts }

// RetrySeconds is RetryAfter in whole seconds, rounded up, at least 1:
// the value of an HTTP Retry-After header.
func (e *TooManyAttemptsError) RetrySeconds() int { return retrySeconds(e.RetryAfter) }

func retrySeconds(d time.Duration) int {
	return max(1, int((d+time.Second-1)/time.Second))
}

// turn waits for the attempt's turn, counted by the address and against
// the hub-wide limit. When the turn is too far away it logs a warning, so
// the owner can see an attack in the log, and refuses the attempt.
func (a *Auth) turn(from, via string) error {
	retry, ok := a.throttle.wait(from)
	if ok {
		return nil
	}
	a.logger().Warn("login refused: too many failed logins",
		"from", from, "via", via, "retry_after", retry.Round(time.Second))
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
	if a.owner.PasswordHash == "" || s.stamp != passwordStamp(a.owner.PasswordHash) || now.After(s.expires) {
		delete(a.sessions, k)
		a.saveSessionsLocked()
		return Principal{}, false
	}
	s.expires = now.Add(SessionTTL)
	a.sessions[k] = s
	if now.Sub(a.sessionsSaved) >= sessionSaveEvery {
		a.saveSessionsLocked()
	}
	return a.sessionPrincipalLocked(id), true
}
