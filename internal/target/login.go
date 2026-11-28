package target

import (
	"context"
	"fmt"
	"regexp"
	"sync"
	"time"

	"github.com/lyx10101010/embedded-benchhub/internal/stream"
)

// Login makes benchhub answer a console's login prompts by itself, so that
// a board which asks for a login after every reboot is usable again without
// anyone typing, and an agent does not wait for a shell that never comes.
//
// The patterns are matched against the output since benchhub last typed,
// without escape sequences and carriage returns. A nil pattern turns its
// step off.
type Login struct {
	// WakePrompt is answered with Enter alone, for consoles that say
	// "Please press Enter to activate this console".
	WakePrompt *regexp.Regexp
	// UserPrompt is answered with User.
	UserPrompt *regexp.Regexp
	User       string
	// PasswordPrompt is answered with Password, which may be empty. With
	// a UserPrompt it is answered only right after the user name was
	// sent: su, sudo and passwd print the same words.
	PasswordPrompt *regexp.Regexp
	Password       string
}

// Limits of the automatic login; tests shorten the times.
var (
	// loginTries is how often a login may be started within loginWindow.
	// A board that keeps asking has another user name or password, and
	// more attempts could lock the account.
	loginTries  = 3
	loginWindow = time.Minute
	// loginAnswer is how long after the user name a password prompt is
	// taken as part of the same login.
	loginAnswer = 30 * time.Second
)

// RunLogin answers the login prompts of the target's consoles until ctx is
// done. It acts as the bench itself, not as whoever holds control: the
// login was set up by the bench's owner for everyone.
func (t *Target) RunLogin(ctx context.Context) {
	var wg sync.WaitGroup
	for _, n := range t.order {
		spec := t.consoles[n]
		l := spec.Login
		if l == nil {
			continue
		}
		wg.Add(1)
		go func() {
			defer wg.Done()
			t.runLogin(ctx, spec, l)
		}()
	}
	wg.Wait()
}

func (t *Target) runLogin(ctx context.Context, spec *ConsoleSpec, l *Login) {
	ring := spec.Console.Ring()
	// Only new output counts: a prompt that was on screen before may be
	// stale, and typing a user name into a shell would run it.
	_, off := ring.Bounds()
	var (
		strip   stream.Stripper
		tail    []byte      // clean output since benchhub last typed
		started []time.Time // when logins were started, within loginWindow
		pwUntil time.Time   // a password prompt before this belongs to our login
		gaveUp  bool
		newline = spec.Newline
		name    = spec.Console.Name()
	)
	if newline == "" {
		newline = "\r"
	}
	say := func(format string, args ...any) {
		t.events.Add(Event{Kind: "login", Console: name, Detail: fmt.Sprintf(format, args...)})
	}
	send := func(s string) bool {
		tail = tail[:0]
		return spec.Console.Write([]byte(s+newline)) == nil
	}
	// mayStart counts a login attempt and tells whether it is allowed.
	mayStart := func() bool {
		now := time.Now()
		for len(started) > 0 && now.Sub(started[0]) > loginWindow {
			started = started[1:]
		}
		if len(started) >= loginTries {
			if !gaveUp {
				gaveUp = true
				say("automatic login stopped: the board asked %d times within %s; check the user name and password in the device's settings", len(started)+1, loginWindow)
			}
			tail = tail[:0]
			return false
		}
		gaveUp = false
		started = append(started, now)
		return true
	}
	for {
		if err := ring.WaitBeyond(ctx, off); err != nil {
			return
		}
		var data []byte
		data, off, _ = ring.ReadFrom(off, 0)
		tail, _ = strip.Feed(data, 0, tail, nil)
		if len(tail) > 2048 {
			tail = append(tail[:0], tail[len(tail)-1024:]...)
		}
		t.mu.Lock()
		busy := spec.transfer != nil
		t.mu.Unlock()
		if busy {
			// The bytes of a file transfer are not prompts.
			tail = tail[:0]
			continue
		}
		switch {
		case l.UserPrompt != nil && l.UserPrompt.Match(tail):
			if mayStart() && send(l.User) {
				pwUntil = time.Now().Add(loginAnswer)
				say("logging in: sent the user name %s", l.User)
			}
		case l.PasswordPrompt != nil && l.PasswordPrompt.Match(tail):
			switch {
			case l.UserPrompt == nil:
				if mayStart() && send(l.Password) {
					say("logging in: sent the password")
				}
			case time.Now().Before(pwUntil):
				pwUntil = time.Time{}
				if send(l.Password) {
					say("logging in: sent the password")
				}
			default:
				// Somebody else's password prompt.
				tail = tail[:0]
			}
		case l.WakePrompt != nil && l.WakePrompt.Match(tail):
			if send("") {
				say("pressed Enter to activate the console")
			}
		}
	}
}
