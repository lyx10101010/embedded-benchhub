package app

import (
	"context"
	"errors"
	"net/http"
	"strings"
	"time"

	"github.com/lyx10101010/embedded-benchhub/internal/api"
	"github.com/lyx10101010/embedded-benchhub/internal/audit"
	"github.com/lyx10101010/embedded-benchhub/internal/auth"
	"github.com/lyx10101010/embedded-benchhub/internal/config"
	"github.com/lyx10101010/embedded-benchhub/internal/mesh"
	"github.com/lyx10101010/embedded-benchhub/internal/target"
)

// meshLogName is the folder of the mesh activity log among the devices'
// session logs. Device names start with a letter or digit, so it is never
// one of theirs.
const meshLogName = "_mesh"

// meshEventsKept is how many mesh activity entries are kept in memory,
// for Settings → Mesh.
const meshEventsKept = 500

// meshDiscovery is how the mesh finds other hubs on the LAN; the zero
// value is the real network. Tests replace it, so that no test opens UDP
// port 7300 or broadcasts.
var meshDiscovery mesh.DiscoveryNet

// meshRemote adapts *mesh.Node to api.Remote: api does not import mesh.
type meshRemote struct{ n *mesh.Node }

// Self is this hub's name in the mesh; empty when it is in none.
func (r meshRemote) Self() string { return r.n.Self() }

// Hubs lists the hubs this one can reach, and names in conflict.
func (r meshRemote) Hubs() []api.Hub {
	hs := r.n.Hubs()
	out := make([]api.Hub, 0, len(hs))
	for _, h := range hs {
		ah := api.Hub{Name: h.Name, ID: h.ID, Path: h.Path, Groups: h.Groups, Version: h.Version, Conflict: h.Conflict}
		for _, c := range h.Claims {
			ah.Claims = append(ah.Claims, api.HubClaim{ID: c.ID, Via: c.Via})
		}
		out = append(out, ah)
	}
	return out
}

// Transport carries p's requests to hub.
func (r meshRemote) Transport(p auth.Principal, hub string) (http.RoundTripper, error) {
	return r.n.Transport(p, hub)
}

// newMesh builds this hub's node from the configuration, or a node in no
// mesh when there is none, and the activity log it writes to. a.Auth must
// be set.
func (a *App) newMesh(cfg *config.Config) (*mesh.Node, error) {
	a.meshEvents = target.NewEventLog(meshEventsKept)
	if lg, err := audit.Open(cfg.ResolvedLogDir(), meshLogName); err != nil {
		a.logger.Warn("no mesh activity log", "error", err)
	} else {
		lg.Follow(a.meshEvents)
		a.meshLog = lg
	}
	var m config.Mesh
	if cfg.Mesh != nil {
		m = *cfg.Mesh.Clone()
	}
	events := a.meshEvents
	a.meshUsersChanged = make(chan struct{}, 1)
	return mesh.New(m, mesh.Options{
		Version:   a.version,
		Auth:      a.Auth,
		Logger:    a.logger,
		Groups:    a.localGroups,
		Directory: a.meshDirectory,
		OnDirectory: func() {
			select {
			case a.meshUsersChanged <- struct{}{}:
			default:
			}
		},
		OnEvent: func(e mesh.Event) {
			events.Add(target.Event{Kind: "mesh", Time: e.Time, Detail: e.Detail})
		},
		OnLinkName: a.learnLinkName,
		Discovery:  meshDiscovery,
	})
}

// errNoChange stops a change of the configuration that turned out to
// change nothing.
var errNoChange = errors.New("nothing to change")

// learnLinkName saves name as the name of the link to the hub id: the
// name that hub presented when its link came up. The node keeps the link
// up, as only the name changed.
func (a *App) learnLinkName(id, name string) {
	_, err := a.changeMesh(func(c *config.Config) error {
		l, ok := c.Mesh.LinkByID(id)
		if !ok || l.Name == name {
			return errNoChange // removed meanwhile, or saved already
		}
		l.Name = name
		return nil
	})
	switch {
	case err == nil:
		a.logger.Info("mesh link name learned", "id", id, "name", name)
	case !errors.Is(err, errNoChange):
		a.logger.Warn("the name of a mesh link is not saved", "id", id, "name", name, "error", err)
	}
}

// holderGrace is how long control held by users of a hub is kept after
// that hub became unreachable.
func (a *App) holderGrace() time.Duration {
	a.mu.Lock()
	defer a.mu.Unlock()
	d, err := a.cfg.Mesh.HolderGraceDuration()
	if err != nil {
		return config.DefaultHolderGrace
	}
	return d
}

// graceTick is how often the grace loop looks: often enough to release
// within about half the grace, and at least every 10 s.
func graceTick(grace time.Duration) time.Duration {
	return min(10*time.Second, max(grace/2, 100*time.Millisecond))
}

// graceLoop releases what users of hubs this one has not reached for
// longer than the holder grace hold, until ctx ends. The grace is read
// again every time, so a change of the setting applies at once.
func (a *App) graceLoop(ctx context.Context) {
	for {
		grace := a.holderGrace()
		select {
		case <-ctx.Done():
			return
		case <-time.After(graceTick(grace)):
		}
		a.releaseLost(grace)
	}
}

// releaseLost releases, on every board, what users of each hub lost for
// longer than grace hold, and records each board where it released
// something in the mesh activity log.
func (a *App) releaseLost(grace time.Duration) {
	for _, hub := range a.node.Lost(grace) {
		why := "control released: " + hub + " unreachable for " + graceText(grace)
		for _, t := range a.Registry.All() {
			if t.ReleaseWhere(func(actor target.Actor) bool { return actor.Origin == hub }, why) {
				a.meshEvents.Add(target.Event{Kind: "mesh", Detail: "released holders of " + hub + " on " + t.Name})
			}
		}
	}
}

// graceText is a duration as people write it: 2m, 1m30s, 1h, not 2m0s.
func graceText(d time.Duration) string {
	s := d.String()
	if strings.HasSuffix(s, "m0s") {
		s = strings.TrimSuffix(s, "0s")
	}
	if strings.HasSuffix(s, "h0m") {
		s = strings.TrimSuffix(s, "0m")
	}
	return s
}
