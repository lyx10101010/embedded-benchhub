package auth

import (
	"errors"
	"regexp"
	"testing"
	"time"
)

func TestNewSetupCodeShape(t *testing.T) {
	shape := regexp.MustCompile(`^[` + setupAlphabet + `]{4}-[` + setupAlphabet + `]{4}-[` + setupAlphabet + `]{4}$`)
	seen := map[string]bool{}
	for range 200 {
		c := NewSetupCode()
		if !shape.MatchString(c) {
			t.Fatalf("setup code %q is not ABCD-EFGH-JKMN", c)
		}
		if seen[c] {
			t.Fatalf("setup code %q came twice", c)
		}
		seen[c] = true
	}
}

func TestNormalizeSetupCode(t *testing.T) {
	for in, want := range map[string]string{
		"ABCD-EFGH-JKMN":     "ABCDEFGHJKMN",
		"abcd efgh jkmn":     "ABCDEFGHJKMN",
		" abcd-EFGH - jkmn ": "ABCDEFGHJKMN",
		"":                   "",
	} {
		if got := NormalizeSetupCode(in); got != want {
			t.Errorf("NormalizeSetupCode(%q) = %q, want %q", in, got, want)
		}
	}
}

func TestSetupCodeMatches(t *testing.T) {
	code := NewSetupCode()
	for _, ok := range []string{code, NormalizeSetupCode(code), " " + NormalizeSetupCode(code)[:6] + " " + NormalizeSetupCode(code)[6:]} {
		if !SetupCodeMatches(code, ok) {
			t.Errorf("%q was refused for its own code", ok)
		}
	}
	for _, bad := range []string{"", "-", NormalizeSetupCode(code)[:11], NormalizeSetupCode(code) + "A"} {
		if SetupCodeMatches(code, bad) {
			t.Errorf("%q matched the code", bad)
		}
	}
	if SetupCodeMatches("", "") {
		t.Error("an empty code matched when no setup code exists")
	}
}

// A wrong setup code counts as a failed login of its address: the next
// attempt from there waits, and other addresses do not.
func TestSetupAttemptThrottlesWrongCodes(t *testing.T) {
	a := New(Owner{}, nil)
	clock, _ := fakeClock(a)
	var slept time.Duration
	a.throttle.sleep = func(d time.Duration) { slept += d; *clock = clock.Add(d) }
	code := NewSetupCode()
	try := func(from, got string) (time.Duration, bool) {
		t.Helper()
		slept = 0
		at, err := a.BeginSetup(from)
		if err != nil {
			t.Fatalf("attempt from %s: %v", from, err)
		}
		return slept, at.Check(code, got)
	}
	if d, ok := try("10.0.0.9", "WRONG-WRONG-WRNG"); ok || d != 0 {
		t.Fatalf("first wrong code: waited %v, matched %v", d, ok)
	}
	if d, ok := try("10.0.0.9", "WRONG-WRONG-WRNG"); ok || d != firstDelay {
		t.Fatalf("second wrong code waited %v, want %v", d, firstDelay)
	}
	if d, _ := try("10.0.0.10", code); d != 0 {
		t.Fatalf("another address waited %v", d)
	}
	if d, ok := try("10.0.0.9", code); !ok || d != 2*firstDelay {
		t.Fatalf("the right code after two wrong ones: waited %v, matched %v", d, ok)
	}
	if d, _ := try("10.0.0.9", "WRONG-WRONG-WRNG"); d != 0 {
		t.Fatalf("a right code did not start over: waited %v", d)
	}
}

// Far too many wrong codes from one address are refused at once, like
// logins.
func TestSetupAttemptRefusedWhenTurnTooFar(t *testing.T) {
	a := New(Owner{}, nil)
	fakeClock(a)
	a.throttle.sleep = func(time.Duration) {}
	code := NewSetupCode()
	for i := range 1000 {
		at, err := a.BeginSetup("10.0.0.9")
		if err != nil {
			var many *TooManyAttemptsError
			if !errors.As(err, &many) {
				t.Fatalf("attempt %d: %v", i, err)
			}
			return
		}
		at.Check(code, "WRONG-WRONG-WRNG")
	}
	t.Fatal("wrong setup codes were never refused")
}

// An attempt that ends without checking a code does not count.
func TestSetupAttemptCancelDoesNotCount(t *testing.T) {
	a := New(Owner{}, nil)
	fakeClock(a)
	for range 50 {
		at, err := a.BeginSetup("10.0.0.9")
		if err != nil {
			t.Fatalf("cancelled attempts were counted: %v", err)
		}
		at.Cancel()
	}
}
