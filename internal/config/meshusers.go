package config

import (
	"cmp"
	"fmt"
	"maps"
	"slices"
)

// MaxRenames is how many of its own user renames a hub keeps and
// announces. A hub that missed more than these while it was away cannot
// follow the older ones.
const MaxRenames = 64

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
	if r.Seq <= 0 {
		return fmt.Errorf("rename %d: seq must be positive", r.Seq)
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

// recordRename adds the rename of from to to to this hub's renames, which
// other hubs follow, keeping the newest MaxRenames. A hub in no mesh has
// nobody to tell.
func (c *Config) recordRename(from, to string) {
	if c.Mesh == nil {
		return
	}
	var seq int64 = 1
	if n := len(c.Mesh.Renames); n > 0 {
		seq = c.Mesh.Renames[n-1].Seq + 1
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

// ReachedHub is a hub this hub reaches, as FollowHubs needs it.
type ReachedHub struct {
	// ID and Name are the hub's ID and the name it has now.
	ID, Name string
	// Listed is whether its route carried its users and renames; a hub
	// of an older version, or one whose directory did not fit, has none.
	Listed bool
	// Renames are its last renames, as CleanRenames returns them.
	Renames []UserRename
}

// FollowHubs keeps the grants to users of other hubs pointing at the
// same users when those users or their hubs are renamed. For each hub of
// hubs, which must not be in conflict:
//
//   - when its ID had another name, the grants to x@old become x@new;
//   - the renames it made since the last one applied here move the grants
//     from@hub to to@hub, in order, so a swap comes out right.
//
// Only hubs that some grant names are remembered, in mesh.known_hubs and
// mesh.applied, which bounds what other hubs can make this one save. A
// hub seen for the first time has its renames taken as applied: they
// happened before any grant here followed them. FollowHubs returns what
// it did, one line per change, and whether the configuration changed.
func (c *Config) FollowHubs(hubs []ReachedHub) (notes []string, changed bool) {
	m := c.Mesh
	if m == nil {
		return nil, false
	}
	known, applied := maps.Clone(m.KnownHubs), maps.Clone(m.Applied)
	if known == nil {
		known = map[string]string{}
	}
	if applied == nil {
		applied = map[string]int64{}
	}
	hubs = slices.Clone(hubs)
	slices.SortFunc(hubs, func(a, b ReachedHub) int { return cmp.Compare(a.ID, b.ID) })
	for _, h := range hubs {
		if h.Name == m.Name || CheckHubName(h.Name) != nil {
			continue
		}
		if old, ok := known[h.ID]; ok && old != h.Name {
			for _, n := range c.moveGrants(func(name, hub string) (string, bool) {
				return name, hub == old
			}, h.Name) {
				notes = append(notes, n+" ("+old+" is now called "+h.Name+")")
			}
		}
		if !c.grantsName(h.Name) {
			delete(known, h.ID)
			delete(applied, h.ID)
			continue
		}
		known[h.ID] = h.Name
		if !h.Listed {
			continue
		}
		var last int64
		if n := len(h.Renames); n > 0 {
			last = h.Renames[n-1].Seq
		}
		done, seen := applied[h.ID]
		if !seen || last <= done {
			// First seen, nothing new, or a hub whose history started
			// again.
			applied[h.ID] = last
			continue
		}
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
	}
	if len(known) == 0 {
		known = nil
	}
	if len(applied) == 0 {
		applied = nil
	}
	if !maps.Equal(known, m.KnownHubs) || !maps.Equal(applied, m.Applied) {
		m.KnownHubs, m.Applied = known, applied
		changed = true
	}
	return notes, changed || len(notes) > 0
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
