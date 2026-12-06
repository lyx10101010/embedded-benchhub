package config

import (
	"cmp"
	"errors"
	"fmt"
	"maps"
	"slices"
)

// MaxRenames is how many of its own user renames a hub keeps and
// announces. A hub that missed more than these while it was away cannot
// follow the older ones.
const MaxRenames = 64

// MaxRenameSeq is the largest seq of a rename. It is far more than any
// hub makes, and a page can still read it as a number exactly; a larger
// seq in a file is refused rather than wrapped into a negative one.
const MaxRenameSeq = 1<<53 - 1

// UserRename is one rename of a user of a hub. Seq numbers a hub's
// renames: it only grows, so other hubs apply each rename once and in
// order.
type UserRename struct {
	Seq  int64  `yaml:"seq" json:"seq"`
	From string `yaml:"from" json:"from"`
	To   string `yaml:"to" json:"to"`
}

// checkRename reports whether r could be a rename: a positive seq and
// two different valid user names.
func checkRename(r UserRename) error {
	if r.Seq <= 0 || r.Seq > MaxRenameSeq {
		return fmt.Errorf("rename %d: seq must be from 1 to %d", r.Seq, int64(MaxRenameSeq))
	}
	if err := CheckUserName(r.From); err != nil {
		return fmt.Errorf("rename %d: %w", r.Seq, err)
	}
	if err := CheckUserName(r.To); err != nil {
		return fmt.Errorf("rename %d: %w", r.Seq, err)
	}
	if r.From == r.To {
		return fmt.Errorf("rename %d: from and to are both %q", r.Seq, r.From)
	}
	return nil
}

// CleanRenames returns the valid renames of rs, sorted by seq, one per
// seq, the newest MaxRenames of them. It is how a hub takes the renames
// another hub announced.
func CleanRenames(rs []UserRename) []UserRename {
	var out []UserRename
	for _, r := range rs {
		if checkRename(r) == nil {
			out = append(out, r)
		}
	}
	slices.SortStableFunc(out, func(a, b UserRename) int { return cmp.Compare(a.Seq, b.Seq) })
	out = slices.CompactFunc(out, func(a, b UserRename) bool { return a.Seq == b.Seq })
	if len(out) > MaxRenames {
		out = out[len(out)-MaxRenames:]
	}
	return out
}

// nextRenameSeq is the seq of this hub's next user rename; 0 when it is
// in no mesh, which has nobody to tell.
func (c *Config) nextRenameSeq() (int64, error) {
	if c.Mesh == nil {
		return 0, nil
	}
	var seq int64 = 1
	if n := len(c.Mesh.Renames); n > 0 {
		seq = c.Mesh.Renames[n-1].Seq + 1
	}
	if seq > MaxRenameSeq {
		return 0, fmt.Errorf("mesh.renames has reached seq %d; remove its entries to rename users again (other hubs then no longer follow renames of this hub's users)", int64(MaxRenameSeq))
	}
	return seq, nil
}

// recordRename adds the rename of from to to, with the seq nextRenameSeq
// gave, to this hub's renames, which other hubs follow, keeping the
// newest MaxRenames. A seq of 0 records nothing.
func (c *Config) recordRename(seq int64, from, to string) {
	if c.Mesh == nil || seq == 0 {
		return
	}
	rs := append(slices.Clone(c.Mesh.Renames), UserRename{Seq: seq, From: from, To: to})
	if len(rs) > MaxRenames {
		rs = rs[len(rs)-MaxRenames:]
	}
	c.Mesh.Renames = rs
}

// checkFollowed validates what a hub keeps to follow other hubs: its own
// renames, the renames it applied and the hub names it knows.
func checkFollowed(m *Mesh) error {
	for i, r := range m.Renames {
		if err := checkRename(r); err != nil {
			return fmt.Errorf("mesh: renames: %w", err)
		}
		if i > 0 && r.Seq <= m.Renames[i-1].Seq {
			return fmt.Errorf("mesh: renames: seq %d follows %d; keep them in order", r.Seq, m.Renames[i-1].Seq)
		}
	}
	for id, seq := range m.Applied {
		if !hubID.MatchString(id) || seq < 0 {
			return fmt.Errorf("mesh: applied: %q: give a hub ID and the seq of its last rename applied here", id)
		}
	}
	for id, v := range m.SeenVersions {
		if !hubID.MatchString(id) || v < 0 {
			return fmt.Errorf("mesh: seen_versions: %q: give a hub ID and the version of its directory", id)
		}
	}
	if m.DirectoryVersion < 0 {
		return errors.New("mesh: directory_version must not be negative")
	}
	for id, name := range m.KnownHubs {
		if !hubID.MatchString(id) {
			return fmt.Errorf("mesh: known_hubs: %q is not a hub ID", id)
		}
		if err := CheckHubName(name); err != nil {
			return fmt.Errorf("mesh: known_hubs: %w", err)
		}
	}
	return nil
}

// ReachedHub is a hub this hub reaches, as FollowHubs needs it: what
// its signed directory says. A hub whose directory is not signed, such as
// a hub of an older version, is no ReachedHub: nothing proves what it
// said.
type ReachedHub struct {
	// ID is the hub's ID, which its directory's key hashes to.
	ID string
	// Name is the name its directory gives it now.
	Name string
	// Version is its directory's version, which only grows.
	Version int64
	// Renames are its last renames, as CleanRenames returns them.
	Renames []UserRename
}

// RoutedName is a name some hub is reached under now, signed or not. A
// name another hub is reached under is not moved to or from.
type RoutedName struct {
	ID, Name string
}

// hubMove is the rename of a hub whose grants FollowHubs moves. With
// nameOnly no grant names the old name, so only the known name changes.
type hubMove struct {
	id, from, to string
	nameOnly     bool
}

// FollowHubs keeps the grants to users of other hubs pointing at the
// same users when those users or their hubs are renamed. hubs are the
// hubs reached now, with signed directories and not in conflict; routed
// are every hub ID and name the route table has now.
//
//   - When a hub's ID had another name, the grants to x@old become x@new.
//     All these moves are worked out from the names known before any of
//     them, and each grant moves at most once, so a chain (b becomes c
//     while c becomes d) or a swap comes out right. A move is skipped
//     when the old name may be another hub's (another ID was known by it
//     or is reached under it, as when a machine was set up again under
//     the old name), or when another hub has the new name or ends with
//     it, or grants name it and no hub leaves it in the same step (a hub
//     that signs nothing, or one granted while away): that would give
//     one hub's grants to another hub's users. When no grant names the
//     old name, as after the grants were moved by hand, only the known
//     name changes.
//   - The renames a hub made since the last one applied here move the
//     grants from@hub to to@hub, in order, so a swap comes out right. A
//     lower seq than the one applied is ignored.
//   - A directory older than the one a move was last made for is
//     ignored.
//   - A hub ID is never taken on under a name another ID is known by,
//     and a known hub whose name another ID is known by too is not
//     followed: the name's grants were for the other hub, and any
//     neighbour can sign a directory for a key it made up. ForgetHub
//     lets a new ID take the name once the old hub is gone.
//   - A hub that signs nothing, such as a hub of an older version, is
//     remembered under the name it is reached by, so that no other ID
//     takes that name on, but nothing of it is followed.
//
// Only hubs that some grant names are remembered, in mesh.known_hubs,
// mesh.applied and mesh.seen_versions, which bounds what other hubs can
// make this one save; a hub is forgotten once no grant names it, reached
// or not. A hub seen for the first time has its renames taken as
// applied: they happened before any grant here followed them.
// FollowHubs returns what it did, one line per change; what it skipped,
// one line per hub, which stays the same until the cause goes away; and
// whether the configuration changed.
func (c *Config) FollowHubs(hubs []ReachedHub, routed []RoutedName) (notes, skipped []string, changed bool) {
	m := c.Mesh
	if m == nil {
		return nil, nil, false
	}
	known, applied, seenV := maps.Clone(m.KnownHubs), maps.Clone(m.Applied), maps.Clone(m.SeenVersions)
	if known == nil {
		known = map[string]string{}
	}
	if applied == nil {
		applied = map[string]int64{}
	}
	if seenV == nil {
		seenV = map[string]int64{}
	}
	forget := func(id string) {
		delete(known, id)
		delete(applied, id)
		delete(seenV, id)
	}
	signed := map[string]bool{}
	var hs []ReachedHub
	for _, h := range hubs {
		if h.Name == m.Name || CheckHubName(h.Name) != nil || !hubID.MatchString(h.ID) {
			continue
		}
		signed[h.ID] = true
		if v, ok := seenV[h.ID]; ok && h.Version < v {
			continue
		}
		hs = append(hs, h)
	}
	slices.SortFunc(hs, func(a, b ReachedHub) int { return cmp.Compare(a.ID, b.ID) })
	hs = slices.CompactFunc(hs, func(a, b ReachedHub) bool { return a.ID == b.ID })

	// The hub moves, from one snapshot of the known names.
	granted := c.grantedHubs()
	under := map[string][]string{} // name -> IDs reached under it
	for _, r := range routed {
		under[r.Name] = append(under[r.Name], r.ID)
	}
	moves := map[string]hubMove{}
	for _, h := range hs {
		if old, ok := known[h.ID]; ok && old != h.Name {
			moves[h.ID] = hubMove{h.ID, old, h.Name, !granted[old]}
		}
	}
	why := map[string]string{}
	for dropped := true; dropped; {
		dropped = false
		for _, id := range slices.Sorted(maps.Keys(moves)) {
			w := moveConflict(moves[id], known, moves, under, granted)
			if w == "" {
				continue
			}
			if moves[id].nameOnly {
				// Nothing to move, and the new name is another hub's:
				// forget this one, and the check below says why.
				forget(id)
			} else {
				why[id] = w
			}
			delete(moves, id)
			dropped = true
		}
	}
	for _, id := range slices.Sorted(maps.Keys(why)) {
		mv := hubMove{id: id, from: known[id]}
		for _, h := range hs {
			if h.ID == id {
				mv.to = h.Name
			}
		}
		skipped = append(skipped, fmt.Sprintf("%s (hub %s) is now called %s, but its grants were not moved: %s", mv.from, ShortHubID(id), mv.to, why[id]))
	}
	if len(moves) > 0 {
		notes = append(notes, c.moveHubs(moves)...)
	}
	for id, mv := range moves {
		known[id] = mv.to
	}
	// Hubs no grant names any more are forgotten, reached or not, so a
	// stale name blocks nothing once its grants were moved by hand.
	for id, name := range known {
		if !c.grantsName(name) {
			forget(id)
		}
	}
	for id := range applied {
		if _, ok := known[id]; !ok {
			delete(applied, id)
		}
	}
	for id := range seenV {
		if _, ok := known[id]; !ok {
			delete(seenV, id)
		}
	}

	for _, h := range hs {
		if _, ok := why[h.ID]; ok {
			// Its grants still name the old name; leave all as it was.
			continue
		}
		if !c.grantsName(h.Name) {
			forget(h.ID)
			continue
		}
		if other := otherKnownAs(known, h.ID, h.Name); other != "" {
			skipped = append(skipped, takenName(h.ID, h.Name, other))
			continue
		}
		_, moved := moves[h.ID]
		known[h.ID] = h.Name
		var last int64
		if n := len(h.Renames); n > 0 {
			last = h.Renames[n-1].Seq
		}
		done, seen := applied[h.ID]
		switch {
		case !seen:
			// First seen: those renames were not for these grants.
			applied[h.ID] = last
			moved = true
		case last > done:
			if h.Renames[0].Seq > done+1 {
				notes = append(notes, fmt.Sprintf("%s renamed more users than this hub could follow while it was away: grants to users of %s may name old users", h.Name, h.Name))
			}
			for _, r := range h.Renames {
				if r.Seq <= done {
					continue
				}
				notes = append(notes, c.moveGrants(func(name, hub string) (string, bool) {
					return r.To, hub == h.Name && name == r.From
				}, h.Name)...)
			}
			applied[h.ID] = last
			moved = true
		}
		// A lower seq than the one applied is a directory older than
		// what was applied, or a hub whose history started again: either
		// way nothing is moved back.
		if moved {
			seenV[h.ID] = h.Version
		}
	}

	// Hubs that sign nothing hold the name they are reached by, alone.
	for _, r := range routed {
		if _, ok := known[r.ID]; ok || signed[r.ID] || r.Name == m.Name || !hubID.MatchString(r.ID) ||
			len(under[r.Name]) != 1 || !c.grantsName(r.Name) {
			continue
		}
		if other := otherKnownAs(known, r.ID, r.Name); other != "" {
			skipped = append(skipped, takenName(r.ID, r.Name, other))
			continue
		}
		known[r.ID] = r.Name
	}

	if len(known) == 0 {
		known = nil
	}
	if len(applied) == 0 {
		applied = nil
	}
	if len(seenV) == 0 {
		seenV = nil
	}
	if !maps.Equal(known, m.KnownHubs) || !maps.Equal(applied, m.Applied) || !maps.Equal(seenV, m.SeenVersions) {
		m.KnownHubs, m.Applied, m.SeenVersions = known, applied, seenV
		changed = true
	}
	return notes, skipped, changed || len(notes) > 0
}

// otherKnownAs returns an ID other than id that known has under name, the
// smallest; empty when there is none.
func otherKnownAs(known map[string]string, id, name string) string {
	for _, o := range slices.Sorted(maps.Keys(known)) {
		if o != id && known[o] == name {
			return o
		}
	}
	return ""
}

// takenName is the skip line for the hub id, which calls itself name, a
// name the hub other is known by.
func takenName(id, name, other string) string {
	return fmt.Sprintf("hub %s calls itself %s, which hub %s is known as: grants to users of %s do not follow it; if hub %s is gone for good, forget it in Settings, Mesh",
		ShortHubID(id), name, ShortHubID(other), name, ShortHubID(other))
}

// ForgetHub forgets the hub that hub names: a hub ID, in any spelling a
// person writes, or a name, which forgets every ID known by it. Another
// hub may then be taken on under that name. It returns the IDs
// forgotten, sorted, or ErrHubNotKnown when none was known.
func (c *Config) ForgetHub(hub string) ([]string, error) {
	var ids []string
	if c.Mesh != nil {
		if id, err := ParseHubID(hub); err == nil {
			if _, ok := c.Mesh.KnownHubs[id]; ok {
				ids = []string{id}
			}
		}
		if ids == nil && CheckHubName(hub) == nil {
			for id, name := range c.Mesh.KnownHubs {
				if name == hub {
					ids = append(ids, id)
				}
			}
		}
	}
	if len(ids) == 0 {
		return nil, ErrHubNotKnown
	}
	slices.Sort(ids)
	m := c.Mesh
	m.KnownHubs, m.Applied, m.SeenVersions = maps.Clone(m.KnownHubs), maps.Clone(m.Applied), maps.Clone(m.SeenVersions)
	for _, id := range ids {
		delete(m.KnownHubs, id)
		delete(m.Applied, id)
		delete(m.SeenVersions, id)
	}
	if len(m.KnownHubs) == 0 {
		m.KnownHubs = nil
	}
	if len(m.Applied) == 0 {
		m.Applied = nil
	}
	if len(m.SeenVersions) == 0 {
		m.SeenVersions = nil
	}
	return ids, nil
}

// ErrHubNotKnown is the error of ForgetHub for a hub that is not known.
var ErrHubNotKnown = errors.New("no hub of that name or ID is known")

// moveConflict says why the hub move mv must not be made, given the
// names known before any move, the other moves still to be made, the IDs
// reached under each name now and the hub names grants use; empty when
// it may.
func moveConflict(mv hubMove, known map[string]string, moves map[string]hubMove, under map[string][]string, granted map[string]bool) string {
	final := func(id string) string {
		if o, ok := moves[id]; ok {
			return o.to
		}
		return known[id]
	}
	for _, id := range slices.Sorted(maps.Keys(known)) {
		if id == mv.id {
			continue
		}
		if known[id] == mv.from && !mv.nameOnly {
			return fmt.Sprintf("hub %s was known as %s too", ShortHubID(id), mv.from)
		}
		if final(id) == mv.to {
			return fmt.Sprintf("hub %s is called %s", ShortHubID(id), mv.to)
		}
	}
	if !mv.nameOnly {
		for _, id := range under[mv.from] {
			// Another hub reached under the old name is fine only when it
			// takes that name over in this same step, as in a swap.
			if o, ok := moves[id]; id != mv.id && !(ok && o.to == mv.from) {
				return fmt.Sprintf("hub %s is reached as %s now", ShortHubID(id), mv.from)
			}
		}
	}
	for _, id := range under[mv.to] {
		// Another hub reached under the new name is fine only when it
		// leaves that name in this same step, as in a chain.
		if o, ok := moves[id]; id != mv.id && !(ok && o.from == mv.to) {
			return fmt.Sprintf("hub %s is reached as %s now", ShortHubID(id), mv.to)
		}
	}
	if granted[mv.to] && !mv.nameOnly {
		// Grants to the new name are for a hub no move here takes it
		// from: one that signs nothing, or that was granted while away.
		leaves := false
		for _, o := range moves {
			if o.id != mv.id && o.from == mv.to && !o.nameOnly {
				leaves = true
			}
		}
		if !leaves {
			return fmt.Sprintf("grants name %s already, for another hub", mv.to)
		}
	}
	return ""
}

// moveHubs gives every grant to a user of a hub that moves the hub's new
// name, each grant at most once, and returns one line per grant moved. A
// grant the board already had for the new user is dropped: it was for a
// user nobody reached under that name.
func (c *Config) moveHubs(moves map[string]hubMove) []string {
	to := map[string]string{} // old name -> new name
	for _, mv := range moves {
		to[mv.from] = mv.to
	}
	var notes []string
	for i := range c.Targets {
		t := &c.Targets[i]
		if t.Access == nil {
			continue
		}
		a := t.Access.Clone()
		renamed := map[string]bool{}
		var lines []string
		for k, g := range a.Grants {
			name, h := SplitGrantUser(g.User)
			if h == "" || h == AnyHub || to[h] == "" {
				continue
			}
			nu := name + "@" + to[h]
			lines = append(lines, fmt.Sprintf("grant %s → %s on %s (%s is now called %s)", g.User, nu, t.Name, h, to[h]))
			a.Grants[k].User = nu
			renamed[nu] = true
		}
		if len(lines) == 0 {
			continue
		}
		var kept []Grant
		for k, g := range a.Grants {
			_, h := SplitGrantUser(t.Access.Grants[k].User)
			wasMoved := h != "" && h != AnyHub && to[h] != ""
			if renamed[g.User] && !wasMoved {
				continue
			}
			kept = append(kept, g)
		}
		a.Grants = kept
		t.Access = a
		notes = append(notes, lines...)
	}
	return notes
}

// grantedHubs returns the hub names grants on any board name users of.
func (c *Config) grantedHubs() map[string]bool {
	out := map[string]bool{}
	for _, t := range c.Targets {
		if t.Access == nil {
			continue
		}
		for _, g := range t.Access.Grants {
			if _, h := SplitGrantUser(g.User); h != "" && h != AnyHub {
				out[h] = true
			}
		}
	}
	return out
}

// grantsName reports whether a grant on any board names a user of hub.
func (c *Config) grantsName(hub string) bool {
	for _, t := range c.Targets {
		if t.Access == nil {
			continue
		}
		for _, g := range t.Access.Grants {
			if _, h := SplitGrantUser(g.User); h == hub {
				return true
			}
		}
	}
	return false
}

// moveGrants gives every grant for which match returns true the user
// name@hub, with the name match returned, and returns one line per grant
// moved. A grant the board already had for the new user is dropped
// first: it was for a user who did not exist when the rename was made.
func (c *Config) moveGrants(match func(name, hub string) (string, bool), hub string) []string {
	var notes []string
	for i := range c.Targets {
		t := &c.Targets[i]
		if t.Access == nil {
			continue
		}
		var moves [][2]string
		for _, g := range t.Access.Grants {
			name, h := SplitGrantUser(g.User)
			if h == "" || h == AnyHub {
				continue
			}
			if to, ok := match(name, h); ok {
				moves = append(moves, [2]string{g.User, to + "@" + hub})
			}
		}
		if len(moves) == 0 {
			continue
		}
		a := t.Access.Clone()
		for _, mv := range moves {
			if mv[0] == mv[1] {
				continue
			}
			a.Grants = slices.DeleteFunc(a.Grants, func(g Grant) bool { return g.User == mv[1] })
			for k := range a.Grants {
				if a.Grants[k].User == mv[0] {
					a.Grants[k].User = mv[1]
				}
			}
			notes = append(notes, fmt.Sprintf("grant %s → %s on %s", mv[0], mv[1], t.Name))
		}
		t.Access = a
	}
	return notes
}
