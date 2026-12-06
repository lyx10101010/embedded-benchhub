package target

import (
	"errors"
	"fmt"
	"slices"
	"strings"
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
	// User is a user of this hub by name alone, a user of another hub as
	// name@hub, or that name on any linked hub as name@*.
	User     string
	Level    Level
	Consoles []string
}

// Access is who may do what on a board.
type Access struct {
	// Default applies to this hub's users without a grant.
	Default Level
	// Mesh applies to users of other hubs without a grant.
	Mesh   Level
	Grants []Grant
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
	hds := t.holdingsLocked(sameHolder)
	t.mu.Unlock()
	for _, hd := range hds {
		now := hd.actor
		now.Admin = hd.admin
		t.drop(hd.actor, t.lost(now, hd.hs), "control released: access changed")
	}
}

// RefreshHolder brings the holders' rights up to date: current returns
// who an actor is now, or false for a user who was removed. An actor
// carries its admin flag from when it acquired control, so a demoted
// administrator would otherwise keep managing the board. A holder who is
// gone, or is now of another kind, loses everything; one who may no
// longer operate a resource loses that, as SetAccess does.
func (t *Target) RefreshHolder(current func(Actor) (Actor, bool)) {
	for _, hd := range t.holdings() {
		now, ok := current(hd.actor)
		if !ok {
			t.drop(hd.actor, hd.hs, "control released: user removed")
			continue
		}
		if !now.Same(hd.actor) {
			// The kind changed, as for a user of another hub whose kind
			// a person of the same name here decided until that person
			// went. Nobody is that holder any more: its own requests no
			// longer match it, and what a person held is not an agent's.
			t.drop(hd.actor, hd.hs, "control released: user changed")
			continue
		}
		t.mu.Lock()
		for n, h := range hd.hs {
			if t.holders[n] == h {
				h.admin = now.Admin
			}
		}
		t.mu.Unlock()
		t.drop(hd.actor, t.lost(now, hd.hs), "control released: access changed")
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

// grantOf returns a's grant in acc, or nil. A user of this hub matches a
// grant to the plain name only. A user of another hub (Origin set, the hub
// the user signed in to) matches name@<that hub>, or else name@*: the
// same name on two hubs is two users.
func grantOf(acc Access, a Actor) *Grant {
	if a.Origin == "" {
		for i, g := range acc.Grants {
			if g.User == a.Name {
				return &acc.Grants[i]
			}
		}
		return nil
	}
	var anyHub *Grant
	for i, g := range acc.Grants {
		switch g.User {
		case a.Name + "@" + a.Origin:
			return &acc.Grants[i]
		case a.Name + "@*":
			anyHub = &acc.Grants[i]
		}
	}
	return anyHub
}

// Level returns a's level on console, or on the whole board when console
// is empty. A grant overrides the default, so a none grant hides a board
// from one user. A user of another hub (Origin set) starts from the mesh
// level instead of the default; see grantOf for the grants that apply.
// Agents never manage: taking control from a person is a person's
// decision. That holds for an agent with the admin flag too, which
// configurations refuse but a bug elsewhere could still set, and the
// flag counts for nothing on a user of another hub, whom no hub makes an
// administrator elsewhere.
func (t *Target) Level(a Actor, console string) Level {
	if a.Admin && a.Kind != KindAgent && a.Origin == "" {
		return LevelManage
	}
	t.mu.Lock()
	acc := t.access
	t.mu.Unlock()
	l := acc.Default
	if a.Origin != "" {
		l = acc.Mesh
	}
	if g := grantOf(acc, a); g != nil && (len(g.Consoles) == 0 || (console != "" && slices.Contains(g.Consoles, console))) {
		l = g.Level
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

// MayRead fails unless a may watch console, or the whole board when
// console is empty. Seeing a board does not mean seeing all of it: a user
// granted one console of a board others cannot see reads that console
// only, and nothing that belongs to the board as a whole, such as the
// probe, the power switch or the board's events.
func (t *Target) MayRead(a Actor, console string) error {
	if t.Level(a, console) >= LevelView {
		return nil
	}
	if console == "" {
		return fmt.Errorf("%w: you may only use some of this device's consoles", ErrForbidden)
	}
	return fmt.Errorf("%w: you may not watch console %q", ErrForbidden, console)
}

// MaySee reports whether a may see e in the device's timeline: events of
// a console need view access to it, changes of control view access to
// some of the board, and other events view access to the whole board.
// An event that names resources (Event.Resources) reveals who holds them,
// so it also needs view access to each: see MaySeeHolders. A change of
// control that names none is taken to be about the whole board.
func (t *Target) MaySee(a Actor, e Event) bool {
	if e.Kind == "control" && e.Console == "" {
		if !t.Visible(a) {
			return false
		}
		if len(e.Resources) == 0 {
			return t.MaySeeHolders(a, []string{ResourceBoard})
		}
	} else if t.MayRead(a, e.Console) != nil {
		return false
	}
	return t.MaySeeHolders(a, e.Resources)
}

// MaySeeHolders reports whether a may know who holds each of resources,
// as ControlFor shows it: a console's holder needs view access to that
// console. ResourceBoard is only ever held with every console, so its
// holder needs view access to every console, or to the board itself on
// a board without consoles.
func (t *Target) MaySeeHolders(a Actor, resources []string) bool {
	for _, n := range resources {
		if n != ResourceBoard {
			if t.Level(a, n) < LevelView {
				return false
			}
			continue
		}
		if len(t.order) == 0 && t.Level(a, "") < LevelView {
			return false
		}
		for _, c := range t.order {
			if t.Level(a, c) < LevelView {
				return false
			}
		}
	}
	return true
}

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

// consoleGrant returns the consoles of a's grant when it is limited to
// some consoles and lets a operate them, or nil.
func (t *Target) consoleGrant(a Actor) []string {
	t.mu.Lock()
	acc := t.access
	t.mu.Unlock()
	if g := grantOf(acc, a); g != nil && len(g.Consoles) > 0 && g.Level >= LevelOperate {
		return slices.Clone(g.Consoles)
	}
	return nil
}

// mayOperateAll fails unless a may operate the whole board: the board and
// every console. Power or flashing would cut off the users of a console
// a may not operate. A grant limited to some consoles is the usual reason
// for a user who may type on a console: the error says so.
func (t *Target) mayOperateAll(a Actor) error {
	if t.Level(a, "") < LevelOperate {
		if cs := t.consoleGrant(a); cs != nil {
			return fmt.Errorf("%w: your grant covers only the consoles %s; connecting, power and flashing need the whole board", ErrForbidden, strings.Join(cs, ", "))
		}
		return forbidden("")
	}
	for _, n := range t.order {
		if t.Level(a, n) < LevelOperate {
			return fmt.Errorf("%w: the whole board needs operate access to every console, and you may not operate console %q", ErrForbidden, n)
		}
	}
	return nil
}
