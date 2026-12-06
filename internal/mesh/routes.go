package mesh

import (
	"cmp"
	"crypto/ed25519"
	"encoding/json"
	"regexp"
	"slices"
	"sync"

	"github.com/lyx10101010/embedded-benchhub/internal/config"
)

// MaxPath is the longest path a route may have, counting the announcer
// and the origin. It bounds how far a hub is reachable.
const MaxPath = 16

// MaxRoutes is the most routes one neighbour may have sent. It bounds the
// memory a misbehaving neighbour can take.
const MaxRoutes = 256

// MaxUsers is the most users one hub's route may list. A hub with more
// lists the first of them in name order.
const MaxUsers = 256

// idPattern is a hub ID: 16 random bytes in lower-case hex.
var idPattern = regexp.MustCompile(`^[0-9a-f]{32}$`)

// Route says a hub is reachable through the neighbour that sent it.
type Route struct {
	// Hub is the name of the hub the route leads to.
	Hub string `json:"hub"`
	// ID is that hub's ID, which tells two hubs of one name apart.
	ID string `json:"id"`
	// Path lists the hubs from the announcer to the origin: the
	// announcer is first, the origin last.
	Path []string `json:"path"`
	// Groups are the MCP tool groups the origin offers to agents.
	Groups []string `json:"groups,omitempty"`
	// Version is the origin's benchhub version.
	Version string `json:"version,omitempty"`
	// Epoch is the origin's start time in Unix seconds, so a restart is
	// visible.
	Epoch int64 `json:"epoch"`

	// The origin's directory: Users, Renames, DirVersion, Key and Sig.
	// They are absent from a hub that predates them, and from a route
	// whose directory did not fit in an announcement; a receiver drops
	// all of them unless Sig verifies (see verifyDirectory).

	// Users are the origin's users, at most MaxUsers, so that a grant can
	// be given to one of them.
	Users []User `json:"users,omitempty"`
	// Renames are the origin's last user renames, at most
	// config.MaxRenames, so that other hubs move their grants along.
	Renames []config.UserRename `json:"renames,omitempty"`
	// DirVersion is the version of the directory; the origin's grows
	// with every change.
	DirVersion int64 `json:"dir_version,omitempty"`
	// Key is the origin's public key in base64url, whose hash is ID, and
	// Sig its signature of the directory with Hub and ID.
	Key string `json:"key,omitempty"`
	Sig string `json:"sig,omitempty"`

	// dirSize is the size of the directory's fields in JSON, which
	// fitDirectories needs; set where the directory is checked.
	dirSize int
}

// User is one user of a hub, as its route lists it.
type User struct {
	// Name is the user's name on that hub.
	Name string `json:"name"`
	// Kind is human or agent.
	Kind string `json:"kind"`
}

// cleanUsers returns the valid users of us, one per name, sorted by
// name, the first MaxUsers of them.
func cleanUsers(us []User) []User {
	var out []User
	for _, u := range us {
		if (u.Kind != config.KindHuman && u.Kind != config.KindAgent) || config.CheckUserName(u.Name) != nil {
			continue
		}
		out = append(out, u)
	}
	slices.SortStableFunc(out, func(a, b User) int { return cmp.Compare(a.Name, b.Name) })
	out = slices.CompactFunc(out, func(a, b User) bool { return a.Name == b.Name })
	if len(out) > MaxUsers {
		out = out[:MaxUsers]
	}
	return out
}

// Hub is one entry of the table as people see it.
type Hub struct {
	// Name is the hub's name.
	Name string `json:"name"`
	// ID is the hub's ID; for a hub in conflict, the first claim's.
	ID string `json:"id"`
	// Path lists the hubs a request passes, ending with Name; for a hub
	// in conflict, the first claim's.
	Path []string `json:"path"`
	// Groups are the MCP tool groups the hub offers to agents.
	Groups []string `json:"groups"`
	// Version is the hub's benchhub version.
	Version string `json:"version"`
	// Conflict is set when more than one hub of this ID claims Name.
	Conflict bool `json:"conflict,omitempty"`
	// Claims are the competing hubs, sorted by ID; set when Conflict.
	Claims []Claim `json:"claims,omitempty"`
}

// Claim is one hub's claim on a name.
type Claim struct {
	// ID is the claiming hub's ID.
	ID string `json:"id"`
	// Via is the neighbour the claim came from; empty for this hub's own.
	Via string `json:"via"`
}

// ribKey identifies a hub in a neighbour's routes.
type ribKey struct{ hub, id string }

// table is the route table of one hub: the routes each neighbour last
// sent (BGP's Adj-RIB-In), plus this hub's own route. It does no I/O and
// starts no goroutines.
type table struct {
	mu     sync.Mutex
	self   string
	selfID string
	origin originData
	rib    map[string]map[ribKey]Route // neighbour -> routes
	// gen counts the changes of what announce returns, so that a writer
	// with nothing new to send does not build the announcement.
	gen uint64

	// dirMu guards seen and verified, which learn uses before it takes
	// mu: checking a signature takes long enough that lookup, which
	// every forwarded request needs, must not wait for it. mu may be held
	// when dirMu is taken, never the other way round.
	dirMu sync.Mutex
	// seen is, by hub ID, the newest directory of that hub whose
	// signature held since this hub started: a directory the same as it
	// is not checked again, and an older one, or another one of the same
	// version, is dropped, whichever neighbour sends it. Only the
	// directory's fields and Hub and ID are set.
	seen map[string]Route
	// verified counts the signatures checked, for tests.
	verified int
}

// maxSeen is how many hub IDs seen keeps before it forgets those no
// route leads to any more. It is above what every link's routes can
// name together, so a hub that is reached is never forgotten.
const maxSeen = 2 * config.MaxLinks * MaxRoutes

// originData is what this hub says about itself.
type originData struct {
	groups  []string
	version string
	epoch   int64
	// dir is this hub's signed directory: a Route of which only Hub, ID
	// and the directory's fields are set. Hub and ID are what it was
	// signed for; it is announced only while they are this hub's.
	dir Route
}

// newTable returns an empty table for the hub self with ID selfID.
func newTable(self, selfID string) *table {
	// gen starts above 0, which a writer that sent nothing yet asks for.
	return &table{self: self, selfID: selfID, rib: map[string]map[ribKey]Route{}, gen: 1, seen: map[string]Route{}}
}

// setOrigin sets what this hub announces about itself.
func (t *table) setOrigin(groups []string, version string, epoch int64) {
	t.mu.Lock()
	defer t.mu.Unlock()
	t.origin.groups, t.origin.version, t.origin.epoch = slices.Clone(groups), version, epoch
	t.gen++
}

// setDirectory signs with key, and sets as what this hub announces about
// itself, its directory: users, renames and version, which were read for
// the hub name, with this hub's name and ID. It reports whether that
// changed. A directory read for another name than this hub's now is not
// signed, nor one that differs from the last one signed without a larger
// version: one version of a hub's directory has one content, which is
// what lets other hubs tell a replay from a change.
func (t *table) setDirectory(key ed25519.PrivateKey, name string, version int64, users []User, renames []config.UserRename) bool {
	users, renames = cleanUsers(users), config.CleanRenames(renames)
	t.mu.Lock()
	defer t.mu.Unlock()
	if name != t.self {
		return false
	}
	d := t.origin.dir
	same := d.Sig != "" && d.Hub == t.self && d.ID == t.selfID && slices.Equal(d.Users, users) && slices.Equal(d.Renames, renames)
	if same && d.DirVersion == version {
		return false
	}
	if d.Sig != "" && d.ID == t.selfID && version <= d.DirVersion && !(same && version == d.DirVersion) {
		// Read before the save that made it; the next poll has the newer one.
		return false
	}
	r := Route{Hub: t.self, ID: t.selfID, Users: users, Renames: renames, DirVersion: version}
	signDirectory(key, &r)
	t.origin.dir = r
	t.gen++
	return true
}

// SetSelf changes this hub's name and ID, as a rename does at run time.
// The origin route changes with it, and routes that would now loop (their
// path holds the new name, or they are for the new ID) are dropped.
func (t *table) SetSelf(name, id string) {
	t.mu.Lock()
	defer t.mu.Unlock()
	t.self, t.selfID = name, id
	t.gen++
	for from, routes := range t.rib {
		for k, r := range routes {
			if !t.acceptable(from, r) {
				delete(routes, k)
			}
		}
		if len(routes) == 0 {
			delete(t.rib, from)
		}
	}
}

// acceptable reports whether a route sent by from may be kept. t.mu is
// held.
func (t *table) acceptable(from string, r Route) bool {
	n := len(r.Path)
	switch {
	case n == 0 || n > MaxPath:
		return false
	case r.Path[0] != from || r.Path[n-1] != r.Hub:
		return false
	case !idPattern.MatchString(r.ID) || r.ID == t.selfID:
		return false
	}
	for i, h := range r.Path {
		if config.CheckHubName(h) != nil {
			return false
		}
		// The last element may be this hub's name: that is another hub
		// of the same name, which is a conflict to show, not a loop.
		if i < n-1 && h == t.self {
			return false
		}
	}
	return true
}

// copyRoute returns r with its own slices.
func copyRoute(r Route) Route {
	r.Path = slices.Clone(r.Path)
	r.Groups = slices.Clone(r.Groups)
	r.Users = slices.Clone(r.Users)
	r.Renames = slices.Clone(r.Renames)
	return r
}

// learn takes the routes neighbour from sent. With full the routes are
// everything it has, and replace what it sent before; without, they are
// added to it. It returns how many routes it dropped as invalid, looping
// or over the limit of MaxRoutes per neighbour. The directories are
// checked before the table is locked.
func (t *table) learn(from string, routes []Route, full bool) (dropped int) {
	checked := make([]Route, len(routes))
	for i, r := range routes {
		r = copyRoute(r)
		if i < MaxRoutes {
			t.checkDirectory(&r)
		} else {
			// More than a neighbour may have: not worth checking.
			stripDirectory(&r)
		}
		checked[i] = r
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	defer t.pruneSeen()
	cur := t.rib[from]
	if full || cur == nil {
		cur = map[ribKey]Route{}
	}
	t.gen++
	for _, r := range checked {
		if !t.acceptable(from, r) {
			dropped++
			continue
		}
		k := ribKey{r.Hub, r.ID}
		if _, known := cur[k]; !known && len(cur) >= MaxRoutes {
			dropped++
			continue
		}
		cur[k] = r
	}
	if len(cur) == 0 {
		delete(t.rib, from)
	} else {
		t.rib[from] = cur
	}
	return dropped
}

// withdraw removes the routes neighbour from has for the named hubs.
func (t *table) withdraw(from string, hubs []string) {
	t.mu.Lock()
	defer t.mu.Unlock()
	routes := t.rib[from]
	t.gen++
	for k := range routes {
		if slices.Contains(hubs, k.hub) {
			delete(routes, k)
		}
	}
	if len(routes) == 0 {
		delete(t.rib, from)
	}
}

// forget removes everything neighbour from sent, as when its link goes
// down.
func (t *table) forget(from string) {
	t.mu.Lock()
	defer t.mu.Unlock()
	delete(t.rib, from)
	t.gen++
}

// best is the route this hub uses to reach one hub ID, and the neighbour
// it came from.
type best struct {
	via string
	r   Route
}

// bests picks, for every (hub, ID), the shortest route; ties go to the
// neighbour whose name sorts first, so every hub decides alike. t.mu is
// held.
func (t *table) bests() map[ribKey]best {
	out := map[ribKey]best{}
	for from, routes := range t.rib {
		for k, r := range routes {
			b, ok := out[k]
			if !ok || len(r.Path) < len(b.r.Path) || (len(r.Path) == len(b.r.Path) && from < b.via) {
				out[k] = best{via: from, r: r}
			}
		}
	}
	return out
}

// claims returns the claims on name sorted by ID, and the best route of
// each. This hub's own claim on its name has no neighbour. t.mu is held.
func (t *table) claims(name string, bs map[ribKey]best) ([]Claim, []best) {
	var cs []best
	for k, b := range bs {
		if k.hub == name {
			cs = append(cs, b)
		}
	}
	if name == t.self {
		cs = append(cs, best{r: t.originRoute()})
	}
	slices.SortFunc(cs, func(a, b best) int { return cmp.Compare(a.r.ID, b.r.ID) })
	claims := make([]Claim, len(cs))
	for i, b := range cs {
		claims[i] = Claim{ID: b.r.ID, Via: b.via}
	}
	return claims, cs
}

// originRoute is this hub's route to itself, with its directory when
// that was signed for its name and ID. t.mu is held.
func (t *table) originRoute() Route {
	r := Route{
		Hub:     t.self,
		ID:      t.selfID,
		Path:    []string{t.self},
		Groups:  slices.Clone(t.origin.groups),
		Version: t.origin.version,
		Epoch:   t.origin.epoch,
	}
	if d := t.origin.dir; d.Sig != "" && d.Hub == t.self && d.ID == t.selfID {
		setDirectoryOf(&r, d)
	}
	return r
}

// lookup finds the neighbour a request for hub goes to, and the route it
// follows (its Path starts with that neighbour). It fails with an *Error:
// mesh_conflict when more than one ID claims the name, mesh_unreachable
// when none does.
func (t *table) lookup(hub string) (next string, r Route, err error) {
	t.mu.Lock()
	defer t.mu.Unlock()
	claims, bs := t.claims(hub, t.bests())
	switch {
	case len(claims) > 1:
		return "", Route{}, conflict(hub, claims)
	case len(claims) == 0 || hub == t.self:
		// A request for this hub itself never needs the table.
		return "", Route{}, unreachable(hub)
	}
	return bs[0].via, copyRoute(bs[0].r), nil
}

// hubs lists the hubs this hub knows, hubs in conflict first, then by
// name. This hub itself is listed only when another hub claims its name.
func (t *table) hubs() []Hub {
	t.mu.Lock()
	defer t.mu.Unlock()
	bs := t.bests()
	names := map[string]bool{}
	for k := range bs {
		names[k.hub] = true
	}
	var out []Hub
	for name := range names {
		claims, cands := t.claims(name, bs)
		first := cands[0].r
		h := Hub{
			Name:    name,
			ID:      first.ID,
			Path:    slices.Clone(first.Path),
			Groups:  slices.Clone(first.Groups),
			Version: first.Version,
		}
		if h.Groups == nil {
			h.Groups = []string{}
		}
		if len(claims) > 1 {
			h.Conflict, h.Claims = true, claims
		}
		if name == t.self && !h.Conflict {
			continue
		}
		out = append(out, h)
	}
	slices.SortFunc(out, func(a, b Hub) int {
		if a.Conflict != b.Conflict {
			if a.Conflict {
				return -1
			}
			return 1
		}
		return cmp.Compare(a.Name, b.Name)
	})
	return out
}

// announce returns what this hub tells neighbour to: its own route first,
// then its best route for every hub except those that pass through to
// (the one learned from to has to as its first hop; the receiver would
// drop the others as loops), each with this hub prepended to the path. Routes that would pass MaxPath are
// left out. Conflicting routes are passed on, so every hub sees a
// conflict.
func (t *table) announce(to string) []Route {
	t.mu.Lock()
	defer t.mu.Unlock()
	return t.announceLocked(to)
}

// announceSince is announce, unless what announce returns has not changed
// since the generation since: then it returns nil, false. gen is the
// generation of what it returned.
func (t *table) announceSince(to string, since uint64) (rs []Route, gen uint64, ok bool) {
	t.mu.Lock()
	defer t.mu.Unlock()
	if since == t.gen {
		return nil, t.gen, false
	}
	return t.announceLocked(to), t.gen, true
}

// announceLocked is announce with t.mu held.
func (t *table) announceLocked(to string) []Route {
	out := []Route{t.originRoute()}
	bs := t.bests()
	newest := t.newestDirectories()
	keys := make([]ribKey, 0, len(bs))
	for k, b := range bs {
		if !slices.Contains(b.r.Path, to) && len(b.r.Path) < MaxPath {
			keys = append(keys, k)
		}
	}
	slices.SortFunc(keys, func(a, b ribKey) int {
		return cmp.Or(cmp.Compare(a.hub, b.hub), cmp.Compare(a.id, b.id))
	})
	for _, k := range keys {
		r := copyRoute(bs[k].r)
		// Passed on is the newest directory of that hub any neighbour
		// sent, so that one sending an older one cannot hold it back.
		if d, ok := newest[k.id]; ok && d.Hub == k.hub && (r.Sig == "" || d.DirVersion > r.DirVersion) {
			setDirectoryOf(&r, d)
		}
		r.Path = append([]string{t.self}, r.Path...)
		out = append(out, r)
	}
	fitDirectories(out, directoryBudget)
	return out
}

// directoryBudget is how many bytes of one announcement the hubs' users
// and renames may take, so that it stays well under maxControlLine.
const directoryBudget = maxControlLine * 3 / 4

// fitDirectories leaves out the users and renames of routes until those
// of the rest, with the routes themselves, fit in budget bytes: those of
// the farthest hubs first, as the nearest are the likeliest to be
// granted. A route left without them is a route of a hub that lists no
// directory; it still leads there.
func fitDirectories(rs []Route, budget int) {
	order := make([]int, len(rs))
	sizes := make([]int, len(rs))
	for i, r := range rs {
		order[i] = i
		bare := r
		stripDirectory(&bare)
		b, _ := json.Marshal(bare)
		budget -= len(b)
		if r.Sig != "" {
			sizes[i] = r.dirSize
		}
	}
	slices.SortStableFunc(order, func(a, b int) int { return cmp.Compare(len(rs[a].Path), len(rs[b].Path)) })
	for _, i := range order {
		if sizes[i] <= budget {
			budget -= sizes[i]
			continue
		}
		stripDirectory(&rs[i])
	}
}

// directory is one hub's entry of the directory: its newest signed
// directory, the neighbour its best route came from, and whether another
// hub claims its name.
type directory struct {
	via      string
	r        Route
	conflict bool
}

// directory returns every hub this one reaches with a signed directory,
// other than itself, once per ID: under the name its newest directory
// gives it, with that directory.
func (t *table) directory() []directory {
	t.mu.Lock()
	defer t.mu.Unlock()
	bs := t.bests()
	ids := map[string]int{}
	for k := range bs {
		ids[k.hub]++
	}
	out := []directory{}
	for id, d := range t.newestDirectories() {
		b := bs[ribKey{d.Hub, id}]
		r := copyRoute(b.r)
		setDirectoryOf(&r, d)
		out = append(out, directory{via: b.via, r: r, conflict: ids[d.Hub] > 1 || d.Hub == t.self})
	}
	slices.SortFunc(out, func(a, b directory) int {
		return cmp.Or(cmp.Compare(a.r.Hub, b.r.Hub), cmp.Compare(a.r.ID, b.r.ID))
	})
	return out
}

// newestDirectories returns, by hub ID, the route that carries the newest
// signed directory of that hub any neighbour sent; a tie goes to the
// shorter route, then to the neighbour whose name sorts first. t.mu is
// held.
func (t *table) newestDirectories() map[string]Route {
	type cand struct {
		from string
		r    Route
	}
	best := map[string]cand{}
	t.dirMu.Lock()
	defer t.dirMu.Unlock()
	for from, routes := range t.rib {
		for _, r := range routes {
			if r.Sig == "" {
				continue
			}
			if s, ok := t.seen[r.ID]; ok && r.DirVersion < s.DirVersion {
				// A newer one was seen since, maybe from a neighbour
				// that is gone: an older one is not taken back.
				continue
			}
			c, ok := best[r.ID]
			if !ok || cmp.Or(-cmp.Compare(r.DirVersion, c.r.DirVersion), cmp.Compare(len(r.Path), len(c.r.Path)), cmp.Compare(from, c.from)) < 0 {
				best[r.ID] = cand{from, r}
			}
		}
	}
	out := make(map[string]Route, len(best))
	for id, c := range best {
		out[id] = c.r
	}
	return out
}

// routed lists every hub ID and the names it is reached under now, signed
// or not.
func (t *table) routed() []config.RoutedName {
	t.mu.Lock()
	defer t.mu.Unlock()
	out := []config.RoutedName{}
	for k := range t.bests() {
		out = append(out, config.RoutedName{ID: k.id, Name: k.hub})
	}
	slices.SortFunc(out, func(a, b config.RoutedName) int {
		return cmp.Or(cmp.Compare(a.Name, b.Name), cmp.Compare(a.ID, b.ID))
	})
	return out
}
