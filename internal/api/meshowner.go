package api

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"strings"

	"github.com/lyx10101010/embedded-benchhub/internal/auth"
	"github.com/lyx10101010/embedded-benchhub/internal/target"
)

// Hub is another hub this one can reach over the mesh, as listed for
// the page and agents. It mirrors internal/mesh's Hub: api does not import mesh.
type Hub struct {
	// Name is the hub's name.
	Name string `json:"name"`
	// ID is the hub's ID; for a hub in conflict, the first claim's.
	ID string `json:"id"`
	// Path lists the hubs a request passes, ending with Name.
	Path []string `json:"path"`
	// Groups are the MCP tool groups the hub offers to agents.
	Groups []string `json:"groups"`
	// Version is the hub's benchhub version.
	Version string `json:"version"`
	// Conflict is set when more than one hub claims Name.
	Conflict bool `json:"conflict,omitempty"`
	// Claims are the competing hubs of a name in conflict, so Settings →
	// Mesh can show both IDs and the neighbours they came from. Only
	// administrators are shown them.
	Claims []HubClaim `json:"claims,omitempty"`
}

// HubClaim is one hub's claim on a name in conflict.
type HubClaim struct {
	// ID is the claiming hub's ID.
	ID string `json:"id"`
	// Via is the neighbour the claim came from; empty for this hub's own.
	Via string `json:"via"`
}

// Remote reaches the boards of other hubs. internal/app adapts
// *mesh.Node to it.
type Remote interface {
	// Self is this hub's name in the mesh; empty when it is in none.
	Self() string
	// SelfID is this hub's ID: the origin other hubs give this hub's
	// owner and agents on their boards.
	SelfID() string
	// Hubs lists the hubs this one can reach, and names in conflict.
	Hubs() []Hub
	// Transport carries p's requests to hub. It fails, before any I/O,
	// for a principal that may not be sent on and for a hub that is not
	// reachable.
	Transport(p auth.Principal, hub string) (http.RoundTripper, error)
}

// meshHeaderPrefix starts every header between hubs (internal/mesh's
// HeaderTo and the others). The public port deletes them from every
// request: only the mesh dispatcher may say who a request is for.
const meshHeaderPrefix = "Benchhub-Mesh-"

// stripMeshHeaders deletes the mesh headers from a request on the public
// port, before anything else sees it: all of them, so a header added to
// the mesh later is covered too.
func stripMeshHeaders(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		for k := range r.Header {
			if strings.HasPrefix(k, meshHeaderPrefix) {
				r.Header.Del(k)
			}
		}
		next.ServeHTTP(w, r)
	})
}

// servedKey marks a request served for another hub's owner or agent,
// with this hub's name.
type servedKey struct{}

// servedHub is this hub's name when r came over the mesh, else "".
func servedHub(ctx context.Context) string {
	s, _ := ctx.Value(servedKey{}).(string)
	return s
}

// qualify is name as a caller of another hub addresses it: hub/name.
func qualify(ctx context.Context, name string) string {
	if hub := servedHub(ctx); hub != "" && name != "" {
		return hub + "/" + name
	}
	return name
}

// errNoMesh answers a mesh request on a hub that is in no mesh.
var errNoMesh = errors.New("this hub is not in a mesh")

// MeshHandler serves the requests the owners and agents of other hubs
// send to this hub's boards, which the mesh dispatcher passes on with the
// caller's principal in the context. It is an allow list: the target routes (the same
// handlers as on the public port), the list of this hub's boards, the
// console WebSocket and /mcp. Login, tickets, administration, settings,
// update, ports, relays and Bluetooth are not on it, and it never looks
// at credentials. A request without a principal is refused, and so is a
// principal of this hub's own (one without OriginID). Rights on this hub
// never come from another one: such a principal is never the owner here
// and has no Bluetooth (Principal.IsOwner, MayUseBLE). Replies name boards
// as this-hub/board.
func (s *Server) MeshHandler() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("GET /api/v1/targets", s.listTargets)
	s.targetRoutes(mux)
	mux.HandleFunc("GET /ws/targets/{target}/consoles/{console}", s.meshConsole)
	if s.MeshMCP != nil {
		mux.Handle("/mcp", s.MeshMCP)
	}
	return s.headers(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		p, ok := auth.From(r.Context())
		switch {
		case !ok:
			writeJSON(w, http.StatusUnauthorized, ErrorBody{Error: "nobody signed in for this request", Code: "unauthorized"})
			return
		case p.OriginID == "":
			writeJSON(w, http.StatusForbidden, ErrorBody{Error: "only callers of other hubs come this way", Code: "forbidden"})
			return
		}
		hub := ""
		if s.Remote != nil {
			hub = s.Remote.Self()
		}
		if hub == "" {
			writeErr(w, notFound{errNoMesh})
			return
		}
		ctx := auth.WithPrincipal(context.WithValue(r.Context(), servedKey{}, hub), p)
		mux.ServeHTTP(w, r.WithContext(ctx))
	}))
}

// meshConsole is the console WebSocket for a caller of another hub: the
// principal is the one the dispatcher put in the context, as this hub
// knows it now.
func (s *Server) meshConsole(w http.ResponseWriter, r *http.Request) {
	usersCh := s.Auth.Changed()
	p, ok := s.Auth.Current(principal(r))
	if !ok {
		writeJSON(w, http.StatusUnauthorized, ErrorBody{Error: errUserGone.Error(), Code: "unauthorized"})
		return
	}
	s.serveConsole(w, r, p, usersCh)
}

// statusFor is t's status as the caller sees it; over the mesh it names
// the board this-hub/board.
func (s *Server) statusFor(r *http.Request, t *target.Target) target.Status {
	st := t.StatusFor(actor(r))
	st.Name = qualify(r.Context(), st.Name)
	if servedHub(r.Context()) != "" {
		st.Probe = withoutGDBPort(st.Probe)
	}
	return st
}

// withoutGDBPort is ps without the GDB port, for a caller of another hub:
// the port is on this hub's PC, and localhost:<port> on theirs may be
// one of their own boards.
func withoutGDBPort(ps *target.ProbeStatus) *target.ProbeStatus {
	if ps == nil || ps.GDBPort == 0 {
		return ps
	}
	q := *ps
	q.GDBPort = 0
	return &q
}

// unknownTarget is a board a caller of another hub asked for that does not
// exist here or is hidden from them. Unlike the local error it lists no
// other boards.
type unknownTarget struct{ name string }

func (e unknownTarget) Error() string { return fmt.Sprintf("unknown target %q", e.name) }

func (e unknownTarget) Unwrap() error { return target.ErrUnknown }
