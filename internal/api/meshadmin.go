package api

import (
	"net/http"
	"time"

	"github.com/lyx10101010/embedded-benchhub/internal/target"
)

// MeshManager administers this hub's links. It is separate from Manager,
// so the existing fakes do not change; nil leaves the routes out.
//
// A link is to a hub ID; the key that ID comes from is never in a
// MeshInfo or a LinkInfo, nor in an error.
type MeshManager interface {
	// Mesh describes this hub's place in the mesh: its name and ID, its
	// links and their state, and the hubs it reaches.
	Mesh() MeshInfo
	// UpdateMesh renames this hub or changes its holder grace. Renaming
	// closes every link, which MeshInfo.Notice then says.
	UpdateMesh(u MeshUpdate) (MeshInfo, error)
	// AddLink adds a link to the hub with the ID l.ID.
	AddLink(l LinkUpdate) (LinkInfo, error)
	// UpdateLink changes a link, named by its hub's ID or name; fields
	// left out stay as they are.
	UpdateLink(link string, l LinkUpdate) (LinkInfo, error)
	// RemoveLink removes a link, named by its hub's ID or name, and
	// closes it.
	RemoveLink(link string) error
	// MeshActivity is the recent mesh activity: links up and down,
	// refused handshakes and claims, names in conflict.
	MeshActivity() []target.Event
}

// MeshInfo is this hub's place in the mesh, as administrators see it.
type MeshInfo struct {
	// Name is this hub's name in the mesh; empty when it is in none.
	Name string `json:"name"`
	// ID is this hub's ID, which other hubs link to.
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

// LinkInfo is one link as administrators see it.
type LinkInfo struct {
	// ID is the ID of the hub the link is to.
	ID string `json:"id"`
	// Name is the name that hub presents; empty before first contact.
	Name string `json:"name,omitempty"`
	// Address is where this hub dials it; empty when it waits to be
	// dialed.
	Address string `json:"address,omitempty"`
	// Users are the users the other hub may speak for here; empty is all.
	Users []string `json:"users,omitempty"`
	// Off keeps the link configured but down.
	Off bool `json:"off,omitempty"`
	// State is connected, connecting, pending, listening, unreachable,
	// refused or off.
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
	// ID is the other hub's ID, in any of the spellings a person writes.
	// It is needed to add a link; a change cannot give a link another.
	ID      string    `json:"id"`
	Address *string   `json:"address,omitempty"`
	Users   *[]string `json:"users,omitempty"`
	Off     *bool     `json:"off,omitempty"`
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
	admin("PUT /api/v1/admin/mesh/links/{link}", func(w http.ResponseWriter, r *http.Request) {
		var l LinkUpdate
		if err := decode(r, &l); err != nil {
			writeErr(w, err)
			return
		}
		out, err := m.UpdateLink(r.PathValue("link"), l)
		reply(w, http.StatusOK, out, err)
	})
	admin("DELETE /api/v1/admin/mesh/links/{link}", func(w http.ResponseWriter, r *http.Request) {
		if err := m.RemoveLink(r.PathValue("link")); err != nil {
			writeErr(w, err)
			return
		}
		w.WriteHeader(http.StatusNoContent)
	})
}
