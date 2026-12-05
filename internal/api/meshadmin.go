package api

import (
	"net/http"
	"time"

	"github.com/lyx10101010/embedded-benchhub/internal/target"
)

// MeshManager administers this hub's links. It is separate from Manager,
// so the existing fakes do not change; nil leaves the routes out.
//
// A link's secret leaves it only in a LinkCreated, when it was generated:
// it is never in a MeshInfo or a LinkInfo, nor in an error.
type MeshManager interface {
	// Mesh describes this hub's place in the mesh: its name and ID, its
	// links and their state, and the hubs it reaches.
	Mesh() MeshInfo
	// UpdateMesh renames this hub or changes its holder grace. Renaming
	// closes every link, which MeshInfo.Notice then says.
	UpdateMesh(u MeshUpdate) (MeshInfo, error)
	// AddLink adds a link. Without a secret it generates one and returns
	// it, this once.
	AddLink(l LinkUpdate) (LinkCreated, error)
	// UpdateLink changes the link to hub; fields left out stay as they
	// are. A Hub other than hub renames the link.
	UpdateLink(hub string, l LinkUpdate) (LinkInfo, error)
	// RemoveLink removes the link to hub and closes it.
	RemoveLink(hub string) error
	// RotateLinkSecret gives the link to hub a new secret and returns it,
	// this once. The link stays down until the other hub has it.
	RotateLinkSecret(hub string) (LinkCreated, error)
	// MeshActivity is the recent mesh activity: links up and down,
	// refused handshakes and claims, names in conflict.
	MeshActivity() []target.Event
}

// MeshInfo is this hub's place in the mesh, as administrators see it.
type MeshInfo struct {
	// Name is this hub's name in the mesh; empty when it is in none.
	Name string `json:"name"`
	// ID tells two hubs of one name apart.
	ID string `json:"id"`
	// HolderGrace is how long control held by users of an unreachable
	// hub is kept, as a Go duration.
	HolderGrace string     `json:"holder_grace"`
	Links       []LinkInfo `json:"links"`
	// Hubs are the hubs this one reaches, and names in conflict, with
	// the competing claims.
	Hubs []Hub `json:"hubs"`
	// Notice says what a change did besides what was asked, such as
	// closing every link on a rename.
	Notice string `json:"notice,omitempty"`
}

// LinkInfo is one link as administrators see it: never with its secret.
type LinkInfo struct {
	// Hub is the name the other hub must present.
	Hub string `json:"hub"`
	// Address is where this hub dials it; empty when it only accepts.
	Address string `json:"address,omitempty"`
	// Users are the users the other hub may speak for here; empty is all.
	Users []string `json:"users,omitempty"`
	// Off keeps the link configured but down.
	Off bool `json:"off,omitempty"`
	// SecretSet says the link has a secret.
	SecretSet bool `json:"secret_set"`
	// State is connected, dialing, waiting, refused or off.
	State string `json:"state"`
	// Error is why the link is not connected, when known.
	Error string `json:"error,omitempty"`
	// Since is when State last changed.
	Since time.Time `json:"since"`
	// Version is the other hub's benchhub version, as last seen.
	Version string `json:"version,omitempty"`
}

// LinkUpdate adds a link or changes one; fields left out stay as they are.
type LinkUpdate struct {
	// Hub is the other hub's name. It is needed to add a link; in a
	// change, a different name renames the link.
	Hub     string    `json:"hub"`
	Address *string   `json:"address,omitempty"`
	Users   *[]string `json:"users,omitempty"`
	Off     *bool     `json:"off,omitempty"`
	// Secret is the other hub's generated secret, pasted. Left out or
	// blank, a new link gets a new secret and a changed one keeps its own.
	Secret *string `json:"secret,omitempty"`
}

// LinkCreated is a link just added or given a new secret.
type LinkCreated struct {
	LinkInfo
	// Secret is the secret this hub generated, shown this once; empty
	// when it was pasted.
	Secret string `json:"secret,omitempty"` // only when generated
}

// MeshUpdate is a partial change of this hub's mesh settings.
type MeshUpdate struct {
	// Name renames this hub; "" takes it out of the mesh, which needs it
	// to have no links.
	Name *string `json:"name,omitempty"`
	// HolderGrace is a Go duration; "" is the default.
	HolderGrace *string `json:"holder_grace,omitempty"`
}

// meshAdminRoutes administer this hub's links. They are on the public
// port only, behind RequireAdmin: MeshHandler, for users of other hubs,
// has none of them.
func (s *Server) meshAdminRoutes(admin func(string, http.HandlerFunc)) {
	m := s.MeshAdmin
	reply := func(w http.ResponseWriter, status int, v any, err error) {
		if err != nil {
			writeErr(w, err)
			return
		}
		writeJSON(w, status, v)
	}
	admin("GET /api/v1/admin/mesh", func(w http.ResponseWriter, _ *http.Request) {
		writeJSON(w, http.StatusOK, m.Mesh())
	})
	admin("PUT /api/v1/admin/mesh", func(w http.ResponseWriter, r *http.Request) {
		var u MeshUpdate
		if err := decode(r, &u); err != nil {
			writeErr(w, err)
			return
		}
		out, err := m.UpdateMesh(u)
		reply(w, http.StatusOK, out, err)
	})
	admin("GET /api/v1/admin/mesh/activity", func(w http.ResponseWriter, _ *http.Request) {
		evs := m.MeshActivity()
		if evs == nil {
			evs = []target.Event{}
		}
		writeJSON(w, http.StatusOK, evs)
	})
	admin("POST /api/v1/admin/mesh/links", func(w http.ResponseWriter, r *http.Request) {
		var l LinkUpdate
		if err := decode(r, &l); err != nil {
			writeErr(w, err)
			return
		}
		out, err := m.AddLink(l)
		reply(w, http.StatusCreated, out, err)
	})
	admin("PUT /api/v1/admin/mesh/links/{hub}", func(w http.ResponseWriter, r *http.Request) {
		var l LinkUpdate
		if err := decode(r, &l); err != nil {
			writeErr(w, err)
			return
		}
		out, err := m.UpdateLink(r.PathValue("hub"), l)
		reply(w, http.StatusOK, out, err)
	})
	admin("DELETE /api/v1/admin/mesh/links/{hub}", func(w http.ResponseWriter, r *http.Request) {
		if err := m.RemoveLink(r.PathValue("hub")); err != nil {
			writeErr(w, err)
			return
		}
		w.WriteHeader(http.StatusNoContent)
	})
	admin("POST /api/v1/admin/mesh/links/{hub}/secret", func(w http.ResponseWriter, r *http.Request) {
		out, err := m.RotateLinkSecret(r.PathValue("hub"))
		reply(w, http.StatusOK, out, err)
	})
}
