package app

import (
	"cmp"
	"errors"
	"fmt"
	"slices"
	"strings"

	"github.com/lyx10101010/embedded-benchhub/internal/api"
	"github.com/lyx10101010/embedded-benchhub/internal/config"
	"github.com/lyx10101010/embedded-benchhub/internal/mesh"
	"github.com/lyx10101010/embedded-benchhub/internal/target"
)

// ---- api.MeshManager ------------------------------------------------------

// renameNotice is what renaming a hub with links says: the other hubs
// route by its name, so every link closes, and comes back by itself.
const renameNotice = "renaming closed every link; they come back by themselves, and the other hubs learn the new name"

// Mesh describes this hub's place in the mesh for administrators. The
// key is never in it, only the ID it gives.
func (a *App) Mesh() api.MeshInfo {
	a.mu.Lock()
	m := a.cfg.Mesh.Clone()
	a.mu.Unlock()
	return a.meshInfo(m)
}

// meshInfo describes the mesh configuration m, with the state of its
// links and the hubs this hub reaches now.
func (a *App) meshInfo(m *config.Mesh) api.MeshInfo {
	if m == nil {
		m = &config.Mesh{}
	}
	grace, err := m.HolderGraceDuration()
	if err != nil {
		grace = config.DefaultHolderGrace
	}
	var id string
	if m.Key != "" {
		_, id, _ = m.Identity()
	}
	info := api.MeshInfo{
		Name: m.Name, ID: id, HolderGrace: graceText(grace), Discovery: m.DiscoveryOn(),
		Links:   make([]api.LinkInfo, 0, len(m.Links)),
		Hubs:    meshRemote{a.node}.Hubs(),
		Pending: pendingInfo(a.node.Pending()),
		Nearby:  nearbyInfo(a.node.Nearby(), m),
		Known:   knownInfo(m, a.node.Routed()),
	}
	status := map[string]mesh.LinkStatus{}
	for _, s := range a.node.Links() {
		status[s.ID] = s
	}
	for _, l := range m.Links {
		info.Links = append(info.Links, linkInfo(l, status[l.ID]))
	}
	return info
}

// knownInfo is the hubs m follows that are not among routed, the hubs
// reached now, sorted by name.
func knownInfo(m *config.Mesh, routed []config.RoutedName) []api.KnownHub {
	out := []api.KnownHub{}
	for id, name := range m.KnownHubs {
		if !slices.ContainsFunc(routed, func(r config.RoutedName) bool { return r.ID == id }) {
			out = append(out, api.KnownHub{ID: id, Name: name})
		}
	}
	slices.SortFunc(out, func(a, b api.KnownHub) int { return cmp.Or(cmp.Compare(a.Name, b.Name), cmp.Compare(a.ID, b.ID)) })
	return out
}

// ForgetHub forgets the hub that hub names, an ID or a name, as
// config.ForgetHub does, and saves that. Another hub may then be taken on
// under that name; until then its grants follow no hub of the name.
func (a *App) ForgetHub(hub string) error {
	var ids []string
	_, err := a.changeUsers(func(c *config.Config) error {
		var err error
		ids, err = c.ForgetHub(hub)
		if errors.Is(err, config.ErrHubNotKnown) {
			return notKnown{err}
		}
		return err
	})
	if err != nil {
		return err
	}
	for _, id := range ids {
		a.logger.Info("mesh: known hub forgotten", "id", id, "name", hub)
		a.meshEvents.Add(target.Event{Kind: "mesh", Detail: fmt.Sprintf("hub %s forgotten: another hub may now be followed under its name", config.ShortHubID(id))})
	}
	a.wakeFollow()
	return nil
}

// notKnown is config.ErrHubNotKnown, which the API reports as not found.
type notKnown struct{ error }

func (e notKnown) Unwrap() []error { return []error{e.error, target.ErrUnknown} }

// pendingInfo is the link requests as administrators see them, oldest
// first.
func pendingInfo(reqs []mesh.Request) []api.PendingInfo {
	out := make([]api.PendingInfo, 0, len(reqs))
	for _, r := range reqs {
		out = append(out, api.PendingInfo{ID: r.ID, Name: r.Name, Address: r.Address, First: r.First, Last: r.Last})
	}
	return out
}

// nearbyInfo is the hubs heard on the LAN, one entry per ID: a hub heard
// at two addresses (two interfaces, or a moved lease) shows the address
// heard last. Linked says whether m has a link to the ID.
func nearbyInfo(heard []mesh.Nearby, m *config.Mesh) []api.NearbyHub {
	latest := map[string]mesh.Nearby{}
	for _, h := range heard {
		if cur, ok := latest[h.ID]; !ok || h.Seen.After(cur.Seen) {
			latest[h.ID] = h
		}
	}
	out := make([]api.NearbyHub, 0, len(latest))
	for _, h := range latest {
		_, linked := m.LinkByID(h.ID)
		out = append(out, api.NearbyHub{ID: h.ID, Name: h.Name, Address: h.Address, Version: h.Version, Linked: linked})
	}
	slices.SortFunc(out, func(a, b api.NearbyHub) int { return cmp.Or(cmp.Compare(a.Name, b.Name), cmp.Compare(a.ID, b.ID)) })
	return out
}

// linkInfo is the link l in state st.
func linkInfo(l config.Link, st mesh.LinkStatus) api.LinkInfo {
	info := api.LinkInfo{
		ID: l.ID, Name: cmp.Or(st.Name, l.Name), Address: l.Address, Users: slices.Clone(l.Users), Off: l.Off,
		State: st.State, Error: st.Error, Since: st.Since, Version: st.Version,
	}
	if info.State == "" {
		// The node has not taken the link up yet.
		switch {
		case l.Off:
			info.State = "off"
		case l.Address == "":
			info.State = "listening"
		default:
			info.State = "connecting"
		}
	}
	return info
}

// savedLink is the link to the hub with the ID id in m, as
// administrators see it now.
func (a *App) savedLink(m *config.Mesh, id string) api.LinkInfo {
	l, _ := m.LinkByID(id)
	var st mesh.LinkStatus
	for _, s := range a.node.Links() {
		if s.ID == id {
			st = s
		}
	}
	return linkInfo(*l, st)
}

// findLink finds the link a person means by link, its hub's ID or name.
// None is target.ErrUnknown; a name two links present is errConfig.
func findLink(m *config.Mesh, link string) (*config.Link, error) {
	link = strings.TrimSpace(link)
	// Something that is neither is malformed, not merely unknown. The
	// error says what an ID looks like and never shows text that is not
	// hex, in case a key was pasted.
	if _, err := config.ParseHubID(link); err != nil && config.CheckHubName(link) != nil {
		return nil, errConfig{err}
	}
	l, err := m.FindLink(link)
	switch {
	case errors.Is(err, config.ErrNoLink):
		return nil, fmt.Errorf("%w: %w", target.ErrUnknown, err)
	case err != nil:
		return nil, errConfig{err}
	}
	return l, nil
}

// errNoHubName refuses to rename this hub to nothing: a hub is always in
// the mesh, and its name is how the other hubs route to it.
var errNoHubName = errConfig{errors.New("a hub always has a name in the mesh: give it one of lower-case letters, digits and '-'")}

// UpdateMesh renames this hub or changes its holder grace or discovery
// switch. A rename closes every link: the other hubs route by this
// hub's name. An empty name is refused.
func (a *App) UpdateMesh(u api.MeshUpdate) (api.MeshInfo, error) {
	if u.Name != nil && strings.TrimSpace(*u.Name) == "" {
		return api.MeshInfo{}, errNoHubName
	}
	var renamed bool
	var from string
	m, err := a.changeMesh(func(c *config.Config) error {
		from = c.Mesh.Name
		if u.Name != nil {
			c.Mesh.Name = strings.TrimSpace(*u.Name)
		}
		if u.HolderGrace != nil {
			c.Mesh.HolderGrace = strings.TrimSpace(*u.HolderGrace)
		}
		if u.Discovery != nil {
			on := *u.Discovery
			c.Mesh.Discovery = &on
		}
		renamed = from != "" && c.Mesh.Name != from && len(c.Mesh.Links) > 0
		return nil
	})
	if err != nil {
		return api.MeshInfo{}, err
	}
	if m.Name != from {
		a.logger.Info("mesh name changed", "from", from, "to", m.Name)
	}
	info := a.meshInfo(m)
	if renamed {
		info.Notice = renameNotice
	}
	return info, nil
}

// applyLinkUpdate copies the fields of u that are set, other than the ID,
// into l.
func applyLinkUpdate(l *config.Link, u api.LinkUpdate) {
	if u.Address != nil {
		l.Address = strings.TrimSpace(*u.Address)
	}
	if u.Users != nil {
		l.Users = slices.Clone(*u.Users)
	}
	if u.Off != nil {
		l.Off = *u.Off
	}
}

// AddLink adds a link to the hub with the ID u.ID. The hub's name is
// learned when it connects.
func (a *App) AddLink(u api.LinkUpdate) (api.LinkInfo, error) {
	if strings.TrimSpace(u.ID) == "" {
		return api.LinkInfo{}, errConfig{errors.New("a link needs the other hub's ID")}
	}
	id, err := config.ParseHubID(u.ID)
	if err != nil {
		return api.LinkInfo{}, errConfig{err}
	}
	nl := config.Link{ID: id}
	applyLinkUpdate(&nl, u)
	m, err := a.changeMesh(func(c *config.Config) error {
		if _, ok := c.Mesh.LinkByID(id); ok {
			return errConfig{fmt.Errorf("there is already a link to hub %s", config.FormatHubID(id))}
		}
		c.Mesh.Links = append(c.Mesh.Links, nl)
		c.Mesh.Unignore(id)
		return nil
	})
	if err != nil {
		return api.LinkInfo{}, err
	}
	a.logger.Info("mesh link added", "id", id, "address", nl.Address)
	return a.savedLink(m, id), nil
}

// UpdateLink changes the link named by link, its hub's ID or name.
func (a *App) UpdateLink(link string, u api.LinkUpdate) (api.LinkInfo, error) {
	var id string
	m, err := a.changeMesh(func(c *config.Config) error {
		l, err := findLink(c.Mesh, link)
		if err != nil {
			return err
		}
		if strings.TrimSpace(u.ID) != "" {
			if other, err := config.ParseHubID(u.ID); err != nil || other != l.ID {
				return errConfig{errors.New("a link's hub ID cannot change: remove the link and add the other hub")}
			}
		}
		id = l.ID
		applyLinkUpdate(l, u)
		return nil
	})
	if err != nil {
		return api.LinkInfo{}, err
	}
	a.logger.Info("mesh link changed", "id", id)
	return a.savedLink(m, id), nil
}

// RemoveLink removes the link named by link, its hub's ID or name, and
// closes it.
func (a *App) RemoveLink(link string) error {
	var id string
	_, err := a.changeMesh(func(c *config.Config) error {
		l, err := findLink(c.Mesh, link)
		if err != nil {
			return err
		}
		id = l.ID
		c.Mesh.Links = slices.DeleteFunc(c.Mesh.Links, func(l config.Link) bool { return l.ID == id })
		return nil
	})
	if err != nil {
		return err
	}
	a.logger.Info("mesh link removed", "id", id)
	return nil
}

// pendingRequest finds the link request of the hub with the ID raw, which
// people may type grouped. A malformed ID is errConfig; no request, or
// one that expired, is target.ErrUnknown.
func (a *App) pendingRequest(raw string) (mesh.Request, error) {
	id, err := config.ParseHubID(raw)
	if err != nil {
		return mesh.Request{}, errConfig{err}
	}
	for _, r := range a.node.Pending() {
		if r.ID == id {
			return r, nil
		}
	}
	return mesh.Request{}, fmt.Errorf("%w: no hub %s asks to link with this hub", target.ErrUnknown, config.FormatHubID(id))
}

// AcceptRequest links the hub whose request has the ID id: with the name
// it presented, no address, and the users it may speak for (none for
// all). It dials that hub back at the request's address at once, which
// still checks the hub's key; with no address the link listens until the
// hub dials again.
func (a *App) AcceptRequest(id string, users []string) (api.LinkInfo, error) {
	r, err := a.pendingRequest(id)
	if err != nil {
		return api.LinkInfo{}, err
	}
	nl := config.Link{ID: r.ID, Name: r.Name, Users: slices.Clone(users)}
	m, err := a.changeMesh(func(c *config.Config) error {
		if _, ok := c.Mesh.LinkByID(r.ID); ok {
			return errConfig{fmt.Errorf("there is already a link to hub %s", config.FormatHubID(r.ID))}
		}
		c.Mesh.Links = append(c.Mesh.Links, nl)
		c.Mesh.Unignore(r.ID)
		return nil
	})
	if err != nil {
		return api.LinkInfo{}, err
	}
	a.node.Forget(r.ID)
	if r.Address != "" {
		a.node.DialNow(r.ID, r.Address)
	}
	a.logger.Info("mesh link request accepted", "id", r.ID, "name", r.Name, "address", r.Address)
	return a.savedLink(m, r.ID), nil
}

// IgnoreRequest ignores the hub whose request has the ID id: its request
// goes, and its handshakes are refused from now on without a request.
func (a *App) IgnoreRequest(id string) error {
	r, err := a.pendingRequest(id)
	if err != nil {
		return err
	}
	if _, err := a.changeMesh(func(c *config.Config) error {
		c.Mesh.Ignore(r.ID)
		return nil
	}); err != nil {
		return err
	}
	a.node.Forget(r.ID)
	a.logger.Info("mesh link request ignored", "id", r.ID, "name", r.Name)
	return nil
}

// MeshActivity is the recent mesh activity, oldest first.
func (a *App) MeshActivity() []target.Event {
	evs, _ := a.meshEvents.Since(0)
	return evs
}

// changeMesh applies change to a copy of the configuration, which has a
// mesh section, checks the mesh, gives this hub a key if it has none,
// saves, and hands the mesh to the node: a link whose address or off
// changed closes and is set up again, one whose users or name changed
// stays up, a removed one closes, a rename closes them all. It returns
// the mesh now in use, a copy. Nothing changes when change or the check
// fails; a failed check is errConfig.
func (a *App) changeMesh(change func(*config.Config) error) (*config.Mesh, error) {
	// The names the hubs present, read before a changed link closes.
	presented := map[string]string{}
	for _, st := range a.node.Links() {
		presented[st.ID] = st.Name
	}
	m, err := a.applyMesh(change)
	if err == nil {
		a.releaseDisallowed(m, presented)
	}
	return m, err
}

// releaseDisallowed releases, on every board, what users of a linked hub
// hold whom that link may no longer speak for: a holder must not keep a
// board until the idle release once its owner narrowed the link.
// presented holds, by hub ID, the name each linked hub presents on its
// live link, or presented last; it wins over the saved name, which may
// not be saved yet or may have gone stale.
func (a *App) releaseDisallowed(m *config.Mesh, presented map[string]string) {
	for _, l := range m.Links {
		if presented[l.ID] != "" {
			l.Name = presented[l.ID]
		}
		// Holders name the hub they signed in to, so a link whose hub
		// has not presented a name yet has none of them.
		if len(l.Users) == 0 || l.Name == "" {
			continue
		}
		for _, t := range a.Registry.All() {
			ctl := t.Control()
			holders := []*target.Actor{ctl.Holder}
			for _, c := range ctl.Consoles {
				holders = append(holders, c.Holder)
			}
			var names []string
			for _, h := range holders {
				if h != nil && h.Origin == l.Name && !slices.Contains(l.Users, h.Name) && !slices.Contains(names, h.Name) {
					names = append(names, h.Name)
				}
			}
			for _, name := range names {
				why := "control released: " + l.Name + " may no longer speak for " + name + " here"
				if t.ReleaseWhere(func(actor target.Actor) bool { return actor.Origin == l.Name && actor.Name == name }, why) {
					a.meshEvents.Add(target.Event{Kind: "mesh", Detail: "released " + name + "@" + l.Name + " on " + t.Name + ": the link no longer allows them"})
				}
			}
		}
	}
}

// applyMesh is changeMesh without the releases, under a.mu.
func (a *App) applyMesh(change func(*config.Config) error) (*config.Mesh, error) {
	a.mu.Lock()
	defer a.mu.Unlock()
	next := a.cfg.Clone()
	// A hub made without LoadOrCreate, as in tests, gets its section, key
	// and name on its first mesh change. Before the change, so that a
	// change sees the identity the hub will have, and one that renames
	// the hub to nothing is not undone.
	next.EnsureMeshIdentity()
	if err := change(next); err != nil {
		return nil, err
	}
	// CheckMesh's errors never show the key.
	if err := next.CheckMesh(); err != nil {
		return nil, errConfig{err}
	}
	if err := next.CheckOwnHubGrants(); err != nil {
		return nil, errConfig{err}
	}
	if err := next.Save(); err != nil {
		return nil, fmt.Errorf("saving configuration: %w", err)
	}
	a.cfg = next
	// Applied under a.mu, so that two changes reach the node in the
	// order they were saved. That holds only because SetConfig never
	// waits while holding the node's lock and does not call OnLinkName,
	// which takes a.mu: a node calling back from SetConfig would
	// deadlock here.
	if err := a.node.SetConfig(*next.Mesh.Clone()); err != nil {
		a.logger.Warn("the mesh settings are saved but not in use until benchhub restarts", "error", err)
	}
	return next.Mesh.Clone(), nil
}
