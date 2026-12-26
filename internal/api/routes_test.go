package api

import (
	"net/http"
	"net/http/httptest"
	"regexp"
	"slices"
	"strings"
	"testing"

	"github.com/lyx10101010/embedded-benchhub/internal/auth"
	"github.com/lyx10101010/embedded-benchhub/internal/target"
)

// Stand-ins for the parts that turn routes on. A refused request never
// reaches them, so their methods are never called.
type (
	routeManager   struct{ Manager }
	routeUpdater   struct{ Updater }
	routeMeshAdmin struct{ MeshManager }
	routeSetup     struct{ Setup }
)

// openRoutes need no credential: signing in, creating the first
// administrator, the health check, the mesh link (which proves the other
// hub with its key), MCP (which checks tokens itself) and the page.
var openRoutes = []string{
	"POST /api/v1/login",
	"GET /api/v1/setup",
	"POST /api/v1/setup",
	"GET /healthz",
	"GET /mesh/v1/link",
	"/mcp",
	"/",
}

var wildcard = regexp.MustCompile(`\{[^}]*\}`)

// Every route but the open ones refuses a request without a credential,
// even one that carries the old X-Benchhub-Local header from this
// machine, addressed to localhost: there is no administrator without a
// login any more. The routes are walked as registered, so a route added
// later is covered without being listed here.
//
// The walk sees what Server.routes registers, on the API mux and the root
// mux, with every optional part turned on. It does not see the "/api/"
// catch-all that handler adds around the API mux (it goes through the
// same middleware), nor handlers served outside api.Server: internal/app
// adds none today, and one it adds needs its own test.
func TestEveryAPIRouteNeedsCredential(t *testing.T) {
	ok := http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusTeapot) })
	s := &Server{
		Registry:  target.NewRegistry(),
		Auth:      auth.New(auth.Owner{Name: "ada", Token: "admin-secret-0123456789"}, nil),
		Manager:   routeManager{},
		Updater:   routeUpdater{},
		MeshAdmin: routeMeshAdmin{},
		Setup:     routeSetup{},
		MeshLink:  ok,
		MCP:       ok,
		Web:       ok,
	}
	var patterns []string
	h := s.handler(func(p string) { patterns = append(patterns, p) })
	for _, want := range []string{"GET /api/v1/admin/agents", "PUT /api/v1/admin/mesh", "GET /api/v1/admin/update", "GET /api/v1/targets/{target}/notes", "GET /ws/targets/{target}/consoles/{console}"} {
		if !slices.Contains(patterns, want) {
			t.Fatalf("the walk misses %q; it found %d routes", want, len(patterns))
		}
	}
	for _, p := range patterns {
		if slices.Contains(openRoutes, p) {
			continue
		}
		method, path, found := strings.Cut(p, " ")
		if !found {
			method, path = "GET", p
		}
		// {$} first: the wildcard pattern would turn it into "x".
		path = wildcard.ReplaceAllString(strings.ReplaceAll(path, "{$}", ""), "x")
		req := httptest.NewRequest(method, "http://localhost:7300"+path, strings.NewReader("{}"))
		req.RemoteAddr = "127.0.0.1:50000"
		req.Header.Set(auth.LocalHeader, "1")
		if !auth.IsLocal(req) {
			t.Fatalf("%s: not a request from this machine", p)
		}
		rec := httptest.NewRecorder()
		if reached := serve(h, rec, req); reached != nil {
			t.Errorf("%s (%s %s) without a credential reached its handler: %v", p, method, path, reached)
			continue
		}
		if rec.Code != http.StatusUnauthorized {
			t.Errorf("%s (%s %s) without a credential: %d %s", p, method, path, rec.Code, strings.TrimSpace(rec.Body.String()))
		}
	}
}

// serve serves req, and returns what a handler panicked with: only the
// handler of a request that got through calls the stand-ins.
func serve(h http.Handler, w http.ResponseWriter, req *http.Request) (reached any) {
	defer func() { reached = recover() }()
	h.ServeHTTP(w, req)
	return nil
}
