package auth

import (
	"crypto/rand"
	"crypto/subtle"
	"strings"
	"time"
)

// setupAlphabet is what a setup code is made of: upper-case letters and
// digits without 0, O, 1, I and L, which people mix up when they read the
// code off a screen.
const setupAlphabet = "ABCDEFGHJKMNPQRSTUVWXYZ23456789"

// setupLength is the number of characters in a setup code: 12 from 31 is
// about 59 bits, far more than the login throttle lets anyone guess.
const setupLength = 12

// NewSetupCode returns a random setup code, the one-time code that creates
// the first administrator, in groups of four: ABCD-EFGH-JKMN.
func NewSetupCode() string {
	var b strings.Builder
	for i := range setupLength {
		if i > 0 && i%4 == 0 {
			b.WriteByte('-')
		}
		b.WriteByte(setupAlphabet[randIndex(len(setupAlphabet))])
	}
	return b.String()
}

// randIndex is a uniformly random number below n, from crypto/rand.
func randIndex(n int) int {
	// Bytes at or above the largest multiple of n are drawn again, so
	// every index is equally likely.
	limit := 256 - 256%n
	var b [1]byte
	for {
		if _, err := rand.Read(b[:]); err != nil {
			panic(err)
		}
		if int(b[0]) < limit {
			return int(b[0]) % n
		}
	}
}

// NormalizeSetupCode is a setup code as typed, without spaces and dashes
// and in upper case, so it matches however a person typed it.
func NormalizeSetupCode(s string) string {
	return strings.ToUpper(strings.NewReplacer(" ", "", "-", "", "\t", "").Replace(s))
}

// SetupCodeMatches says got is the setup code want, compared in constant
// time. No code matches when want is empty.
func SetupCodeMatches(want, got string) bool {
	w, g := NormalizeSetupCode(want), NormalizeSetupCode(got)
	if w == "" {
		return false
	}
	return subtle.ConstantTimeCompare([]byte(w), []byte(g)) == 1
}

// SetupAttempt is one attempt to create the first administrator with a
// setup code. It took its turn from the login throttle, so wrong codes
// slow down their address like wrong passwords.
type SetupAttempt struct {
	a     *Auth
	from  string
	ended bool
}

// BeginSetup waits for the turn of an attempt from the address from, as
// Login does. It fails with a *TooManyAttemptsError when the turn is too
// far away. Every attempt must end with Check or Cancel.
func (a *Auth) BeginSetup(from string) (*SetupAttempt, error) {
	retry, ok := a.throttle.waitAddr(from)
	if !ok {
		a.logger().Warn("setup refused: too many failed attempts from this address",
			"from", from, "retry_after", retry.Round(time.Second))
		return nil, &TooManyAttemptsError{RetryAfter: retry}
	}
	return &SetupAttempt{a: a, from: from}, nil
}

// Check compares got with the setup code want and counts the outcome: a
// wrong code is a failed login of the attempt's address.
func (s *SetupAttempt) Check(want, got string) bool {
	ok := SetupCodeMatches(want, got)
	if !s.ended {
		s.ended = true
		s.a.throttle.recordAddr(s.from, ok)
	}
	return ok
}

// Cancel ends an attempt that never compared a code, for example because
// setup was done meanwhile. It does not count.
func (s *SetupAttempt) Cancel() {
	if !s.ended {
		s.ended = true
		s.a.throttle.skipAddr(s.from)
	}
}
