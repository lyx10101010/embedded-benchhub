package target

import (
	"errors"
	"fmt"
	"slices"
)

// Level is how much a user may do on a board or on one of its consoles.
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

// Grant gives one user a level on a board. Empty Consoles means the whole
// board; otherwise the level applies to those consoles only, and the rest
// of the board stays at the default.
type Grant struct {
	User     string
	Level    Level
	Consoles []string
}

// Access is who may do what on a board.
type Access struct {
	// Default applies to users without a grant.
	Default Level
	Grants  []Grant
}

// ErrForbidden means the caller's access level does not allow the
// operation. Errors wrap it with detail.
var ErrForbidden = errors.New("you may not do this on this device")

// SetAccess replaces who may do what on the target.
func (t *Target) SetAccess(acc Access) {
	t.mu.Lock()
	defer t.mu.Unlock()
	t.access = acc
}

// Level returns a's level on console, or on the whole board when console
// is empty. A grant overrides the default, so a none grant hides a board
// from one user. Agents never manage: taking control from a person is a
// person's decision.
func (t *Target) Level(a Actor, console string) Level {
	if a.Admin {
		return LevelManage
	}
	t.mu.Lock()
	acc := t.access
	t.mu.Unlock()
	l := acc.Default
	for _, g := range acc.Grants {
		if g.User != a.Name {
			continue
		}
		if len(g.Consoles) == 0 || (console != "" && slices.Contains(g.Consoles, console)) {
			l = g.Level
		}
		break
	}
	if a.Kind == KindAgent && l > LevelOperate {
		l = LevelOperate
	}
	return l
}

// maxLevel is a's highest level on the board or any of its consoles.
func (t *Target) maxLevel(a Actor) Level {
	l := t.Level(a, "")
	for _, n := range t.order {
		l = max(l, t.Level(a, n))
	}
	return l
}

// Visible reports whether a may see the target at all.
func (t *Target) Visible(a Actor) bool { return t.maxLevel(a) >= LevelView }

// forbidden builds the error for a missing level.
func forbidden(console string) error {
	if console == "" {
		return fmt.Errorf("%w: you need operate access to the board", ErrForbidden)
	}
	return fmt.Errorf("%w: you may only watch console %q", ErrForbidden, console)
}

// mayOperate fails unless a may operate console, or the whole board when
// console is empty.
func (t *Target) mayOperate(a Actor, console string) error {
	if t.Level(a, console) < LevelOperate {
		return forbidden(console)
	}
	return nil
}
