package app

import (
	"cmp"
	"context"
	"errors"
	"slices"
	"time"

	"github.com/lyx10101010/embedded-benchhub/internal/api"
	"github.com/lyx10101010/embedded-benchhub/internal/config"
	"github.com/lyx10101010/embedded-benchhub/internal/mesh"
	"github.com/lyx10101010/embedded-benchhub/internal/target"
)

// meshDirectory is what this hub's route says about its users: their
// names and kinds, and its last user renames, with the name and version
// they are signed with. The node polls it.
func (a *App) meshDirectory() mesh.OwnDirectory {
	a.mu.Lock()
	defer a.mu.Unlock()
	d := mesh.OwnDirectory{Users: make([]mesh.User, 0, len(a.cfg.Users))}
	for _, u := range a.cfg.Users {
		d.Users = append(d.Users, mesh.User{Name: u.Name, Kind: u.Kind})
	}
	if m := a.cfg.Mesh; m != nil {
		d.Name, d.Version, d.Renames = m.Name, m.DirectoryVersion, slices.Clone(m.Renames)
	}
	return d
}

// followEvery is how often followLoop looks without being woken: a grant
// added to a user of another hub starts being followed within it.
const followEvery = 2 * time.Second

// followLoop moves grants to users of other hubs along when those users
// or their hubs are renamed, each time the route table changed and every
// followEvery, until ctx ends.
func (a *App) followLoop(ctx context.Context) {
	tick := time.NewTicker(followEvery)
	defer tick.Stop()
	for {
		a.followHubs()
		select {
		case <-ctx.Done():
			return
		case <-a.meshUsersChanged:
		case <-tick.C:
		}
	}
}

// followHubs applies config.FollowHubs to the hubs this one reaches now
// that signed their directories, saves what changed the way every change
// of grants is saved, and writes each grant it moved to the mesh activity
// log. Hubs in conflict are left out: a grant's hub name cannot tell them
// apart. A hub rename it had to skip is logged once, until the cause
// goes away.
func (a *App) followHubs() {
	var hubs []config.ReachedHub
	for _, h := range a.node.Directory() {
		if !h.Conflict {
			hubs = append(hubs, config.ReachedHub{ID: h.ID, Name: h.Name, Version: h.Version, Renames: h.Renames})
		}
	}
	// Even with no hub reached: names no grant uses any more are
	// forgotten, and hubs that sign nothing are remembered.
	routed := a.node.Routed()
	var notes, skipped []string
	_, err := a.changeUsers(func(c *config.Config) error {
		var changed bool
		notes, skipped, changed = c.FollowHubs(hubs, routed)
		if !changed {
			return errNoChange
		}
		return nil
	})
	a.noteSkipped(skipped)
	switch {
	case errors.Is(err, errNoChange):
		return
	case err != nil:
		a.logger.Warn("grants to users of other hubs not moved", "error", err)
		a.meshEvents.Add(target.Event{Kind: "mesh", Detail: "grants to renamed users of other hubs not moved: " + err.Error()})
		return
	}
	for _, n := range notes {
		a.logger.Info("mesh: " + n)
		a.meshEvents.Add(target.Event{Kind: "mesh", Detail: n})
	}
}

// wakeFollow makes followLoop look now.
func (a *App) wakeFollow() {
	select {
	case a.meshUsersChanged <- struct{}{}:
	default:
	}
}

// noteSkipped logs the hub renames followHubs skipped that it did not
// log last time. Only followLoop calls it.
func (a *App) noteSkipped(skipped []string) {
	now := make(map[string]bool, len(skipped))
	for _, s := range skipped {
		now[s] = true
		if !a.followSkipped[s] {
			a.logger.Warn("mesh: " + s)
			a.meshEvents.Add(target.Event{Kind: "mesh", Detail: s})
		}
	}
	a.followSkipped = now
}

// MeshUsers lists the users a grant may name: this hub's, then those of
// every hub it reaches, each as far as the link it is reached through
// may speak for them. Hubs in conflict are left out.
func (a *App) MeshUsers() []api.MeshUser {
	self := a.node.Self()
	a.mu.Lock()
	out := make([]api.MeshUser, 0, len(a.cfg.Users))
	for _, u := range a.cfg.Users {
		out = append(out, api.MeshUser{Hub: self, Name: u.Name, Kind: u.Kind, Local: true})
	}
	a.mu.Unlock()
	slices.SortFunc(out, func(x, y api.MeshUser) int { return cmp.Compare(x.Name, y.Name) })
	for _, h := range a.node.Directory() {
		if h.Conflict {
			continue
		}
		for _, u := range h.Users {
			out = append(out, api.MeshUser{Hub: h.Name, Name: u.Name, Kind: u.Kind})
		}
	}
	return out
}
