package target

import (
	"errors"
	"fmt"
	"slices"
)

// Level is how much a caller may do on a board or on one of its consoles.
// Each level includes the ones below it.
type Level int

const (
	// LevelNone hides the board.
	LevelNone Level = iota
	// LevelView may watch consoles and status.
	LevelView
	// LevelOperate may also take free control and write.
	LevelOperate
	// LevelManage may also take control from whoever holds it.
	LevelManage
)

var levelNames = []string{"none", "view", "operate", "manage"}

// ParseLevel parses a level name. An empty string is an error: callers
// decide which default applies.
func ParseLevel(s string) (Level, error) {
	if i := slices.Index(levelNames, s); i >= 0 {
		return Level(i), nil
	}
	return LevelNone, fmt.Errorf("unknown access level %q: use none, view, operate or manage", s)
}

// String returns the level's lower-case name.
func (l Level) String() string {
	if l >= 0 && int(l) < len(levelNames) {
		return levelNames[l]
	}
	return fmt.Sprintf("level(%d)", int(l))
}

// MarshalText writes the level's name, so configs and JSON read naturally.
func (l Level) MarshalText() ([]byte, error) {
	if l < 0 || int(l) >= len(levelNames) {
		return nil, fmt.Errorf("invalid access level %d", int(l))
	}
	return []byte(l.String()), nil
}

// UnmarshalText parses a level's name.
func (l *Level) UnmarshalText(b []byte) error {
	v, err := ParseLevel(string(b))
	if err != nil {
		return err
	}
	*l = v
	return nil
}

// Access is who may do what on a board. The owner of this hub always
// manages it; everyone else gets a level from here.
type Access struct {
	// Agents is the level of this hub's agents. Agents never manage.
	Agents Level
	// Hubs is the level of other hubs, by hub ID: of their owner, and of
	// their agents up to operate.
	Hubs map[string]Level
	// Others is the level of every other hub not in Hubs.
	Others Level
}

// ErrForbidden means the caller's access level does not allow the
// operation. Errors wrap it with detail.
var ErrForbidden = errors.New("you may not do this on this device")

// SetAccess replaces who may do what on the target. Each holder loses the
// resources they may no longer operate and keeps the rest; losing a
// console of a whole-board hold loses the board with it.
func (t *Target) SetAccess(acc Access) {
	t.mu.Lock()
	t.access = acc
	hds := t.holdingsLocked()
	t.mu.Unlock()
	for _, hd := range hds {
		t.drop(hd.actor, t.lost(hd.actor, hd.hs), "control released: access changed")
	}
}

// RefreshHolder takes control from holders who are gone: current reports
// false for an actor who no longer exists, such as an agent that was
// removed. The others keep what they may still operate.
func (t *Target) RefreshHolder(current func(Actor) bool) {
	for _, hd := range t.holdings() {
		if !current(hd.actor) {
			t.drop(hd.actor, hd.hs, "control released: agent removed")
			continue
		}
		t.drop(hd.actor, t.lost(hd.actor, hd.hs), "control released: access changed")
	}
}

// lost returns the holders in hs whose resource a may no longer operate.
func (t *Target) lost(a Actor, hs map[string]*holder) map[string]*holder {
	out := map[string]*holder{}
	for n, h := range hs {
		if t.levelOf(a, n) < LevelOperate {
			out[n] = h
		}
	}
	return out
}

// Level returns a's level on the board. console is accepted for the
// callers that ask about one console: every console has the board's
// level. This hub's owner (a person who did not arrive from another hub)
// manages every board. This hub's agents get Access.Agents; the owner
// and agents of another hub get that hub's level in Access.Hubs, or
// Access.Others. Agents never manage: taking control from a person is a
// person's decision.
func (t *Target) Level(a Actor, _ string) Level {
	if a.Kind != KindHuman && a.Kind != KindAgent {
		return LevelNone
	}
	t.mu.Lock()
	acc := t.access
	l, shared := acc.Hubs[a.OriginID]
	t.mu.Unlock()
	switch {
	case a.OriginID == "" && a.Kind == KindHuman:
		return LevelManage
	case a.OriginID == "":
		l = acc.Agents
	case !shared:
		l = acc.Others
	}
	if a.Kind == KindAgent && l > LevelOperate {
		l = LevelOperate
	}
	return l
}

// maxLevel is a's level on the board; every console has the same.
func (t *Target) maxLevel(a Actor) Level { return t.Level(a, "") }

// Visible reports whether a may see the target at all.
func (t *Target) Visible(a Actor) bool { return t.maxLevel(a) >= LevelView }

// MayRead fails unless a may watch console, or the whole board when
// console is empty.
func (t *Target) MayRead(a Actor, console string) error {
	if t.Level(a, console) >= LevelView {
		return nil
	}
	if console == "" {
		return fmt.Errorf("%w: you may not watch this device", ErrForbidden)
	}
	return fmt.Errorf("%w: you may not watch console %q", ErrForbidden, console)
}

// MaySee reports whether a may see e in the device's timeline: anyone who
// may watch the board sees all of it.
func (t *Target) MaySee(a Actor, _ Event) bool { return t.Visible(a) }

// MaySeeHolders reports whether a may know who holds each of resources,
// as ControlFor shows it: anyone who may watch the board.
func (t *Target) MaySeeHolders(a Actor, _ []string) bool { return t.Visible(a) }

// forbidden builds the error for a missing level.
func forbidden(console string) error {
	if console == "" {
		return fmt.Errorf("%w: you need operate access to the board", ErrForbidden)
	}
	return fmt.Errorf("%w: you may only watch console %q", ErrForbidden, console)
}

// mayOperate fails unless a may operate console, or the board itself when
// console is empty.
func (t *Target) mayOperate(a Actor, console string) error {
	if t.Level(a, console) < LevelOperate {
		return forbidden(console)
	}
	return nil
}

// mayOperateAll fails unless a may operate the whole board: the board and
// every console. Power or flashing would cut off whoever uses a console.
func (t *Target) mayOperateAll(a Actor) error {
	if t.Level(a, "") < LevelOperate {
		return forbidden("")
	}
	return nil
}
