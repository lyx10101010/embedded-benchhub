package app

import (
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
// know it by its name, so their links to it stay down until they change.
const renameNotice = "renaming closed every link; the other hubs must change their link to this hub's new name"

// Mesh describes this hub's place in the mesh for administrators. A
// link's secret is never in it, only whether it has one.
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
	info := api.MeshInfo{
		Name: m.Name, ID: m.ID, HolderGrace: graceText(grace),
		Links: make([]api.LinkInfo, 0, len(m.Links)),
		Hubs:  meshRemote{a.node}.Hubs(),
	}
	status := map[string]mesh.LinkStatus{}
	for _, s := range a.node.Links() {
		status[s.Hub] = s
	}
	for _, l := range m.Links {
		info.Links = append(info.Links, linkInfo(l, status[l.Hub]))
	}
	return info
}

// linkInfo is the link l in state st, without its secret.
func linkInfo(l config.Link, st mesh.LinkStatus) api.LinkInfo {
	info := api.LinkInfo{
		Hub: l.Hub, Address: l.Address, Users: slices.Clone(l.Users), Off: l.Off,
		SecretSet: l.Secret != "",
		State:     st.State, Error: st.Error, Since: st.Since, Version: st.Version,
	}
	if info.State == "" {
		// The node has not taken the link up yet.
		info.State = "waiting"
		if l.Off {
			info.State = "off"
		}
	}
	return info
}

// savedLink is the link to hub in m, as administrators see it now.
func (a *App) savedLink(m *config.Mesh, hub string) api.LinkInfo {
	l, _ := m.Link(hub)
	var st mesh.LinkStatus
	for _, s := range a.node.Links() {
		if s.Hub == hub {
			st = s
		}
	}
	return linkInfo(*l, st)
}

// noLink is the error for a link that does not exist.
func noLink(hub string) error {
	return fmt.Errorf("%w: no link to hub %q", target.ErrUnknown, hub)
}

// linkExists refuses a second link to one hub.
func linkExists(hub string) error {
	return errConfig{fmt.Errorf("there is already a link to hub %q", hub)}
}

// UpdateMesh renames this hub or changes its holder grace. A rename
// closes every link: the other hubs know this one by its name.
func (a *App) UpdateMesh(u api.MeshUpdate) (api.MeshInfo, error) {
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

// applyLinkUpdate copies the fields of u that are set into l. A blank
// secret is no secret: the caller decides what that means.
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
	if u.Secret != nil && strings.TrimSpace(*u.Secret) != "" {
		l.Secret = strings.TrimSpace(*u.Secret)
	}
}

// AddLink adds a link. Without a secret it generates one, which only
// this reply shows; a pasted secret is not shown back.
func (a *App) AddLink(u api.LinkUpdate) (api.LinkCreated, error) {
	nl := config.Link{Hub: strings.TrimSpace(u.Hub)}
	applyLinkUpdate(&nl, u)
	var generated string
	if nl.Secret == "" {
		generated = config.NewLinkSecret()
		nl.Secret = generated
	}
	m, err := a.changeMesh(func(c *config.Config) error {
		if _, ok := c.Mesh.Link(nl.Hub); ok {
			return linkExists(nl.Hub)
		}
		c.Mesh.Links = append(c.Mesh.Links, nl)
		return nil
	})
	if err != nil {
		return api.LinkCreated{}, err
	}
	a.logger.Info("mesh link added", "hub", nl.Hub, "address", nl.Address, "generated_secret", generated != "")
	return api.LinkCreated{LinkInfo: a.savedLink(m, nl.Hub), Secret: generated}, nil
}

// UpdateLink changes the link to hub. A new name in u.Hub renames the
// link, for when the other hub was renamed.
func (a *App) UpdateLink(hub string, u api.LinkUpdate) (api.LinkInfo, error) {
	name := hub
	m, err := a.changeMesh(func(c *config.Config) error {
		l, ok := c.Mesh.Link(hub)
		if !ok {
			return noLink(hub)
		}
		if h := strings.TrimSpace(u.Hub); h != "" && h != hub {
			if _, dup := c.Mesh.Link(h); dup {
				return linkExists(h)
			}
			l.Hub, name = h, h
		}
		applyLinkUpdate(l, u)
		return nil
	})
	if err != nil {
		return api.LinkInfo{}, err
	}
	a.logger.Info("mesh link changed", "hub", hub, "now", name)
	return a.savedLink(m, name), nil
}

// RemoveLink removes the link to hub and closes it.
func (a *App) RemoveLink(hub string) error {
	_, err := a.changeMesh(func(c *config.Config) error {
		if _, ok := c.Mesh.Link(hub); !ok {
			return noLink(hub)
		}
		c.Mesh.Links = slices.DeleteFunc(c.Mesh.Links, func(l config.Link) bool { return l.Hub == hub })
		return nil
	})
	if err != nil {
		return err
	}
	a.logger.Info("mesh link removed", "hub", hub)
	return nil
}

// RotateLinkSecret gives the link to hub a new secret, which only this
// reply shows. The link closes and stays down until the other hub has
// the new secret.
func (a *App) RotateLinkSecret(hub string) (api.LinkCreated, error) {
	secret := config.NewLinkSecret()
	m, err := a.changeMesh(func(c *config.Config) error {
		l, ok := c.Mesh.Link(hub)
		if !ok {
			return noLink(hub)
		}
		l.Secret = secret
		return nil
	})
	if err != nil {
		return api.LinkCreated{}, err
	}
	a.logger.Info("mesh link secret replaced", "hub", hub)
	return api.LinkCreated{LinkInfo: a.savedLink(m, hub), Secret: secret}, nil
}

// MeshActivity is the recent mesh activity, oldest first.
func (a *App) MeshActivity() []target.Event {
	evs, _ := a.meshEvents.Since(0)
	return evs
}

// changeMesh applies change to a copy of the configuration, which has a
// mesh section, checks the mesh, gives this hub an ID if it has none,
// saves, and hands the mesh to the node: a changed link closes and is set
// up again, a removed one closes, a rename closes them all. It returns
// the mesh now in use, a copy. Nothing changes when change or the check
// fails; a failed check is errConfig.
func (a *App) changeMesh(change func(*config.Config) error) (*config.Mesh, error) {
	m, err := a.applyMesh(change)
	if err == nil {
		a.releaseDisallowed(m)
	}
	return m, err
}

// releaseDisallowed releases, on every board, what users of a linked hub
// hold whom that link may no longer speak for: a holder must not keep a
// board until the idle release once its owner narrowed the link.
func (a *App) releaseDisallowed(m *config.Mesh) {
	for _, l := range m.Links {
		if len(l.Users) == 0 {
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
				if h != nil && h.Origin == l.Hub && !slices.Contains(l.Users, h.Name) && !slices.Contains(names, h.Name) {
					names = append(names, h.Name)
				}
			}
			for _, name := range names {
				why := "control released: " + l.Hub + " may no longer speak for " + name + " here"
				if t.ReleaseWhere(func(actor target.Actor) bool { return actor.Origin == l.Hub && actor.Name == name }, why) {
					a.meshEvents.Add(target.Event{Kind: "mesh", Detail: "released " + name + "@" + l.Hub + " on " + t.Name + ": the link no longer allows them"})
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
	if next.Mesh == nil {
		next.Mesh = &config.Mesh{}
	}
	if err := change(next); err != nil {
		return nil, err
	}
	// CheckMesh's errors never show a secret.
	if err := next.CheckMesh(); err != nil {
		return nil, errConfig{err}
	}
	if next.Mesh.ID == "" {
		next.Mesh.ID = config.NewHubID()
	}
	if err := next.Save(); err != nil {
		return nil, fmt.Errorf("saving configuration: %w", err)
	}
	a.cfg = next
	// The node never waits while holding its lock, and calls nothing
	// that takes a.mu, so it is applied under a.mu: two changes reach
	// it in the order they were saved.
	if err := a.node.SetConfig(*next.Mesh.Clone()); err != nil {
		a.logger.Warn("the mesh settings are saved but not in use until benchhub restarts", "error", err)
	}
	return next.Mesh.Clone(), nil
}
