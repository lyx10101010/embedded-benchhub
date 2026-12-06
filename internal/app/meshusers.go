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
// names and kinds, and its last user renames. The node polls it.
func (a *App) meshDirectory() ([]mesh.User, []config.UserRename) {
	a.mu.Lock()
	defer a.mu.Unlock()
	users := make([]mesh.User, 0, len(a.cfg.Users))
	for _, u := range a.cfg.Users {
		users = append(users, mesh.User{Name: u.Name, Kind: u.Kind})
	}
	var renames []config.UserRename
	if a.cfg.Mesh != nil {
		renames = slices.Clone(a.cfg.Mesh.Renames)
	}
	return users, renames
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

// followHubs applies config.FollowHubs to the hubs this one reaches now,
// saves what changed the way every change of grants is saved, and writes
// each grant it moved to the mesh activity log. Hubs in conflict are left
// out: a grant's hub name cannot tell them apart.
func (a *App) followHubs() {
	var hubs []config.ReachedHub
	dir := a.node.Directory()
	names := map[string]int{}
	for _, h := range dir {
		names[h.ID]++
	}
	for _, h := range dir {
		// A hub seen under two names is being renamed: its old routes
		// have not gone yet.
		if h.Conflict || names[h.ID] > 1 {
			continue
		}
		hubs = append(hubs, config.ReachedHub{ID: h.ID, Name: h.Name, Listed: h.Listed, Renames: h.Renames})
	}
	if len(hubs) == 0 {
		return
	}
	var notes []string
	_, err := a.changeUsers(func(c *config.Config) error {
		var changed bool
		notes, changed = c.FollowHubs(hubs)
		if !changed {
			return errNoChange
		}
		return nil
	})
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
