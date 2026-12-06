package api

import (
	"bytes"
	"encoding/json"
	"errors"
	"io"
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
	// UpdateMesh renames this hub or changes its holder grace or its
	// discovery switch. Renaming closes every link, which MeshInfo.Notice
	// then says.
	UpdateMesh(u MeshUpdate) (MeshInfo, error)
	// AddLink adds a link to the hub with the ID l.ID.
	AddLink(l LinkUpdate) (LinkInfo, error)
	// UpdateLink changes a link, named by its hub's ID or name; fields
	// left out stay as they are.
	UpdateLink(link string, l LinkUpdate) (LinkInfo, error)
	// RemoveLink removes a link, named by its hub's ID or name, and
	// closes it.
	RemoveLink(link string) error
	// AcceptRequest links the hub that asked to link with this one,
	// named by its ID, for the given users (none: all). A hub that did
	// not ask, or whose request expired, is target.ErrUnknown.
	AcceptRequest(id string, users []string) (LinkInfo, error)
	// IgnoreRequest drops the request of the hub with this ID and
	// refuses it from now on.
	IgnoreRequest(id string) error
	// MeshActivity is the recent mesh activity: links up and down,
	// refused handshakes and claims, names in conflict.
	MeshActivity() []target.Event
	// MeshUsers lists the users a grant may name: this hub's, then
	// those of every hub it reaches, as far as the link each is reached
	// through may speak for them.
	MeshUsers() []MeshUser
	// ForgetHub forgets a hub this one follows the renames of, named by
	// its ID or name, so that another hub may be taken on under its
	// name. A hub that is not known is target.ErrUnknown.
	ForgetHub(hub string) error
}

// KnownHub is a hub whose renames this hub follows, because grants name
// its users, and that it does not reach now.
type KnownHub struct {
	// ID is the hub's ID.
	ID string `json:"id"`
	// Name is the name it had when this hub last reached it.
	Name string `json:"name"`
}

// MeshUser is a user a grant may name.
type MeshUser struct {
	// Hub is the name of the user's hub; for this hub's users, this
	// hub's name, which is empty when it is in no mesh.
	Hub string `json:"hub"`
	// Name is the user's name on that hub.
	Name string `json:"name"`
	// Kind is human or agent.
	Kind string `json:"kind"`
	// Local marks this hub's users, whom a grant names alone.
	Local bool `json:"local,omitempty"`
}

// MeshInfo is this hub's place in the mesh, as administrators see it.
type MeshInfo struct {
	// Name is this hub's name in the mesh; empty when it is in none.
	Name string `json:"name"`
	// ID is this hub's ID, which other hubs link to.
	ID string `json:"id"`
	// Discovery is whether this hub announces itself on the local network
	// and listens for others.
	Discovery bool `json:"discovery"`
	// HolderGrace is how long control held by users of an unreachable
	// hub is kept, as a Go duration.
	HolderGrace string     `json:"holder_grace"`
	Links       []LinkInfo `json:"links"`
	// Pending are the hubs that asked to link with this one and wait for
	// an administrator to add or ignore them.
	Pending []PendingInfo `json:"pending"`
	// Nearby are the hubs heard on the local network, one entry each.
	Nearby []NearbyHub `json:"nearby"`
	// Hubs are the hubs this one reaches, and names in conflict, with
	// the competing claims.
	Hubs []Hub `json:"hubs"`
	// Known are the hubs this hub follows that it does not reach now. A
	// hub set up again under the same name is not followed until the
	// old one is forgotten.
	Known []KnownHub `json:"known"`
	// Notice says what a change did besides what was asked, such as
	// closing every link on a rename.
	Notice string `json:"notice,omitempty"`
}

// PendingInfo is a hub that asked to link with this one.
type PendingInfo struct {
	// ID is the hub's ID, from the key it showed.
	ID string `json:"id"`
	// Name is the name it presented.
	Name string `json:"name"`
	// Address is where it said its web port is; empty when it said none.
	Address string `json:"address,omitempty"`
	// First and Last are when it asked first and last.
	First time.Time `json:"first"`
	Last  time.Time `json:"last"`
}

// NearbyHub is a hub heard on the local network. Only a hint: its ID is
// whatever it announced, and a link to it still checks its key.
type NearbyHub struct {
	ID   string `json:"id"`
	Name string `json:"name"`
	// Address is where it was heard last, with the web port it announced.
	Address string `json:"address"`
	Version string `json:"version,omitempty"`
	// Linked is whether this hub has a link to that ID already.
	Linked bool `json:"linked"`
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
	// Name renames this hub. A hub is always in the mesh: "" is refused.
	Name *string `json:"name,omitempty"`
	// HolderGrace is a Go duration; "" is the default.
	HolderGrace *string `json:"holder_grace,omitempty"`
	// Discovery turns on or off announcing this hub on the local network
	// and listening for others.
	Discovery *bool `json:"discovery,omitempty"`
}

// LinkAccept is the body of accepting a request. It may be left out.
type LinkAccept struct {
	// Users are the users the new hub may speak for here; empty is all.
	Users []string `json:"users,omitempty"`
}

// decodeOptional is decode for a body that may be empty.
func decodeOptional(r *http.Request, v any) error {
	r.Body = http.MaxBytesReader(nil, r.Body, 1<<20)
	raw, err := io.ReadAll(r.Body)
	if err != nil {
		return errors.New("invalid JSON body: " + err.Error())
	}
	if len(bytes.TrimSpace(raw)) == 0 {
		return nil
	}
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.DisallowUnknownFields()
	if err := dec.Decode(v); err != nil {
		return errors.New("invalid JSON body: " + err.Error())
	}
	return nil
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
	admin("GET /api/v1/admin/mesh/users", func(w http.ResponseWriter, _ *http.Request) {
		users := m.MeshUsers()
		if users == nil {
			users = []MeshUser{}
		}
		writeJSON(w, http.StatusOK, users)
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
	admin("POST /api/v1/admin/mesh/pending/{id}/accept", func(w http.ResponseWriter, r *http.Request) {
		var a LinkAccept
		if err := decodeOptional(r, &a); err != nil {
			writeErr(w, err)
			return
		}
		out, err := m.AcceptRequest(r.PathValue("id"), a.Users)
		reply(w, http.StatusOK, out, err)
	})
	admin("DELETE /api/v1/admin/mesh/known/{hub}", func(w http.ResponseWriter, r *http.Request) {
		if err := m.ForgetHub(r.PathValue("hub")); err != nil {
			writeErr(w, err)
			return
		}
		w.WriteHeader(http.StatusNoContent)
	})
	admin("POST /api/v1/admin/mesh/pending/{id}/ignore", func(w http.ResponseWriter, r *http.Request) {
		if err := m.IgnoreRequest(r.PathValue("id")); err != nil {
			writeErr(w, err)
			return
		}
		w.WriteHeader(http.StatusNoContent)
	})
}
