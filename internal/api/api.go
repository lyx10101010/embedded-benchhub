// Package api serves benchhub over HTTP: a REST API for scripts, a WebSocket
// feed for the browser terminal, the MCP endpoint and the web UI itself.
package api

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"regexp"
	"strconv"
	"time"

	"github.com/lyx10101010/embedded-benchhub/internal/audit"
	"github.com/lyx10101010/embedded-benchhub/internal/auth"
	"github.com/lyx10101010/embedded-benchhub/internal/bluetooth"
	"github.com/lyx10101010/embedded-benchhub/internal/folder"
	"github.com/lyx10101010/embedded-benchhub/internal/stream"
	"github.com/lyx10101010/embedded-benchhub/internal/target"
	"github.com/lyx10101010/embedded-benchhub/internal/uploads"
	"github.com/lyx10101010/embedded-benchhub/internal/xfer"
)

// Server wires the HTTP handlers together.
type Server struct {
	Registry *target.Registry
	Auth     *auth.Auth
	// LogFor returns the session log of a target, or nil.
	LogFor func(target string) *audit.Log
	// ListPorts lists local serial ports; it may be nil.
	ListPorts func() (any, error)
	// ListRelays lists the USB HID relay boards that are plugged in; it
	// may be nil.
	ListRelays func() (any, error)
	// Manager changes devices, the owner, agents and settings for the
	// owner. The admin API is disabled when it is nil.
	Manager Manager
	// Updater checks for and installs newer releases, for the owner; nil
	// leaves the update endpoints out.
	Updater Updater
	// MeshAdmin administers this hub's links, for the owner; nil leaves
	// the mesh's admin endpoints out.
	MeshAdmin MeshManager
	// Uploads stores firmware files for flashing; may be nil.
	Uploads *uploads.Store
	// AgentsMayUse says whether the bench's owner lets agents use a group
	// of tools that is off by default (programming and erasing chips); nil
	// means yes. It does not limit people.
	AgentsMayUse func(group string) bool
	// Bluetooth is the bench's Bluetooth LE adapter; nil when the system
	// has no Bluetooth support.
	Bluetooth *bluetooth.Hub
	// MCP is mounted at /mcp when set. It does its own authentication.
	MCP http.Handler
	// Remote reaches the boards of other hubs; nil when this hub is in no
	// mesh.
	Remote Remote
	// Fanout lists the boards of other hubs next to this hub's own; nil
	// lists this hub's only.
	Fanout *Fanout
	// MeshMCP is mounted at /mcp of MeshHandler when set: the MCP server
	// for the owners and agents of other hubs, who come with a principal
	// in the context.
	MeshMCP http.Handler
	// MeshLink is mounted at GET /mesh/v1/link when set, outside the auth
	// middleware: other hubs open their links there, proving themselves
	// with the link's secret.
	MeshLink http.Handler
	// Setup sets the owner's first password with the setup code; nil
	// leaves GET and POST /api/v1/setup out.
	Setup Setup
	// Web serves the browser UI at / when set.
	Web     http.Handler
	Version string
}

// Handler returns the root HTTP handler.
func (s *Server) Handler() http.Handler { return s.handler(nil) }

// router is where routes are registered: an http.ServeMux, or one that
// also tells each pattern to a test.
type router interface {
	Handle(pattern string, h http.Handler)
	HandleFunc(pattern string, h func(http.ResponseWriter, *http.Request))
}

// notingMux is an http.ServeMux that tells note every pattern registered.
type notingMux struct {
	*http.ServeMux
	note func(pattern string)
}

func (m notingMux) Handle(pattern string, h http.Handler) {
	m.note(pattern)
	m.ServeMux.Handle(pattern, h)
}

func (m notingMux) HandleFunc(pattern string, h func(http.ResponseWriter, *http.Request)) {
	m.note(pattern)
	m.ServeMux.HandleFunc(pattern, h)
}

// handler is Handler; note, when set, is told every route's pattern, so a
// test can walk all of them.
func (s *Server) handler(note func(pattern string)) http.Handler {
	mux, api := http.NewServeMux(), http.NewServeMux()
	var root, apiRoutes router = mux, api
	if note != nil {
		root, apiRoutes = notingMux{mux, note}, notingMux{api, note}
	}
	s.routes(root, apiRoutes)
	mux.Handle("/api/", s.Auth.Middleware(s.forward(api)))
	return stripMeshHeaders(s.headers(mux))
}

// routes registers the routes: those of the API on api, which is served
// to signed-in callers only, and the others on root.
func (s *Server) routes(root, api router) {
	api.HandleFunc("GET /api/v1/whoami", s.whoami)
	api.HandleFunc("POST /api/v1/logout", s.logout)
	api.HandleFunc("GET /api/v1/ports", s.ports)
	api.HandleFunc("GET /api/v1/relays", s.relays)
	api.HandleFunc("POST /api/v1/ws-ticket", s.wsTicket)
	api.HandleFunc("GET /api/v1/targets", s.listTargets)
	api.HandleFunc("GET /api/v1/mesh/hubs", s.meshHubs)
	s.targetRoutes(api)
	s.bleRoutes(api)
	if s.Manager != nil {
		s.adminRoutes(api)
	}
	if s.MeshAdmin != nil {
		s.meshAdminRoutes(func(pattern string, h http.HandlerFunc) {
			api.Handle(pattern, auth.RequireOwner(h))
		})
	}

	// Signing in is how a browser gets its credentials.
	root.HandleFunc("POST /api/v1/login", s.login)
	if s.Setup != nil {
		// So is setting the owner's first password, while nobody can.
		root.HandleFunc("GET /api/v1/setup", s.setupNeeded)
		root.HandleFunc("POST /api/v1/setup", s.setup)
	}
	// Browsers authenticate the WebSocket with a ticket, not a header.
	root.HandleFunc("GET /ws/targets/{target}/consoles/{console}", s.websocket)
	root.HandleFunc("GET /healthz", func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte("ok\n"))
	})
	if s.MeshLink != nil {
		root.Handle("GET /mesh/v1/link", s.MeshLink)
	}
	if s.MCP != nil {
		root.Handle("/mcp", s.MCP)
	}
	if s.Web != nil {
		root.Handle("/", s.Web)
	}
}

// targetRoutes registers the routes of one board: its status, control,
// connection, timeline, log, consoles, probe, power switch and file
// transfers. The public port and MeshHandler both have exactly these,
// with the same handlers, so every access and control check is the same
// for a user of another hub as for one of this hub.
func (s *Server) targetRoutes(api router) {
	api.HandleFunc("GET /api/v1/targets/{target}", s.getTarget)
	api.HandleFunc("GET /api/v1/targets/{target}/notes", s.notes)
	api.HandleFunc("POST /api/v1/targets/{target}/control/acquire", s.acquire)
	api.HandleFunc("POST /api/v1/targets/{target}/control/release", s.release)
	api.HandleFunc("POST /api/v1/targets/{target}/connect", s.connect)
	api.HandleFunc("POST /api/v1/targets/{target}/disconnect", s.disconnect)
	api.HandleFunc("GET /api/v1/targets/{target}/events", s.events)
	api.HandleFunc("GET /api/v1/targets/{target}/log", s.log)
	c := "/api/v1/targets/{target}/consoles/{console}"
	api.HandleFunc("GET "+c+"/read", s.read)
	api.HandleFunc("POST "+c+"/write", s.write)
	api.HandleFunc("POST "+c+"/expect", s.expect)
	api.HandleFunc("POST "+c+"/expect_send", s.expectSend)
	api.HandleFunc("POST "+c+"/exec", s.exec)
	api.HandleFunc("POST "+c+"/break", s.breakLine)
	api.HandleFunc("POST "+c+"/lines", s.lines)
	api.HandleFunc("POST "+c+"/config", s.config)
	s.probeRoutes(api)
	s.powerRoutes(api)
	s.transferRoutes(api)
}

// VersionHeader names the running version on every response. An open web
// page compares it with the version it was loaded from and loads itself
// again after an update.
const VersionHeader = "X-Benchhub-Version"

func (s *Server) headers(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		h := w.Header()
		if s.Version != "" {
			h.Set(VersionHeader, s.Version)
		}
		h.Set("X-Content-Type-Options", "nosniff")
		h.Set("X-Frame-Options", "DENY")
		h.Set("Referrer-Policy", "no-referrer")
		next.ServeHTTP(w, r)
	})
}

// ErrorBody is the JSON shape of every error response.
type ErrorBody struct {
	Error  string        `json:"error"`
	Code   string        `json:"code"`
	Holder *target.Actor `json:"holder,omitempty"`
	// Resource is what the holder holds that stood in the way ("held"): a
	// console, or "board".
	Resource string `json:"resource,omitempty"`
	// Partial is the output seen before a timeout.
	Partial string `json:"partial,omitempty"`
	// Device is the device that uses a port this one needs ("in_use").
	Device string `json:"device,omitempty"`
}

// Classify maps an error to an HTTP status and a stable code. The MCP server
// uses the same codes in its error messages.
func Classify(err error) (int, ErrorBody) {
	body := ErrorBody{Error: err.Error()}
	var me meshError
	if errors.As(err, &me) {
		body.Code = me.MeshCode()
		return meshStatus(body.Code), body
	}
	var held *target.HeldError
	var inUse *target.InUseError
	var bleInUse *bluetooth.InUseError
	switch {
	case errors.Is(err, auth.ErrTooManyAttempts):
		body.Code = "too_many_attempts"
		return http.StatusTooManyRequests, body
	case errors.Is(err, ErrBadLogin):
		body.Code = "bad_login"
		return http.StatusUnauthorized, body
	case errors.Is(err, ErrBadSetupCode):
		body.Code = "bad_setup_code"
		return http.StatusUnauthorized, body
	case errors.Is(err, ErrSetupDone):
		body.Code = "setup_done"
		return http.StatusConflict, body
	case errors.As(err, &held):
		body.Code, body.Holder, body.Resource = "held", &held.Holder, held.Resource
		return http.StatusConflict, body
	case errors.As(err, &inUse):
		body.Code, body.Device = "in_use", inUse.Device
		return http.StatusConflict, body
	case errors.Is(err, target.ErrDisconnected):
		body.Code = "disconnected"
		return http.StatusConflict, body
	case errors.Is(err, target.ErrNotHolder):
		body.Code = "not_holder"
		return http.StatusConflict, body
	case errors.Is(err, target.ErrRevoked):
		body.Code = "revoked"
		return http.StatusConflict, body
	case errors.Is(err, target.ErrForbidden):
		body.Code = "forbidden"
		return http.StatusForbidden, body
	case errors.Is(err, stream.ErrContinuation):
		body.Code = "continuation_prompt"
		return http.StatusConflict, body
	case errors.Is(err, stream.ErrBusy):
		body.Code = "console_busy"
		return http.StatusConflict, body
	case errors.Is(err, stream.ErrTimeout):
		body.Code = "timeout"
		return http.StatusRequestTimeout, body
	case errors.Is(err, stream.ErrNotConnected):
		body.Code = "not_connected"
		return http.StatusServiceUnavailable, body
	case errors.Is(err, stream.ErrNotTakingInput):
		body.Code = "not_taking_input"
		return http.StatusGatewayTimeout, body
	case errors.Is(err, stream.ErrUnsupported):
		body.Code = "unsupported"
		return http.StatusNotImplemented, body
	case errors.Is(err, target.ErrTransfer):
		body.Code = "transfer_running"
		return http.StatusConflict, body
	case errors.Is(err, xfer.ErrNoReceiver):
		body.Code = "no_receiver"
		return http.StatusConflict, body
	case errors.Is(err, xfer.ErrRefused), errors.Is(err, xfer.ErrTooManyRetries):
		body.Code = "transfer_failed"
		return http.StatusConflict, body
	case errors.As(err, new(*folder.Error)):
		body.Code = "folder_not_writable"
		return http.StatusInternalServerError, body
	case errors.As(err, new(*target.FileError)):
		body.Code = "file_failed"
		return http.StatusConflict, body
	case errors.Is(err, ErrShareChanged), errors.Is(err, ErrShareRevisionMissing):
		body.Code = "conflict"
		return http.StatusConflict, body
	case errors.Is(err, ErrCannotUpdate):
		body.Code = "cannot_update"
		return http.StatusConflict, body
	case errors.Is(err, ErrUpdateFailed):
		body.Code = "update_failed"
		return http.StatusBadGateway, body
	case errors.Is(err, ErrToolOff):
		body.Code = "tool_off"
		return http.StatusForbidden, body
	case errors.Is(err, target.ErrUpdating):
		body.Code = "updating"
		return http.StatusConflict, body
	case errors.Is(err, target.ErrFlashing):
		body.Code = "flash_running"
		return http.StatusConflict, body
	case errors.Is(err, target.ErrNoFlasher):
		body.Code = "no_flasher"
		return http.StatusNotFound, body
	case errors.As(err, new(*target.ToolMissingError)):
		body.Code = "tool_missing"
		return http.StatusServiceUnavailable, body
	case errors.As(err, new(*target.ToolFailedError)):
		body.Code = "tool_failed"
		return http.StatusBadGateway, body
	case errors.As(err, &bleInUse):
		body.Code, body.Holder = "ble_in_use", &bleInUse.Owner
		return http.StatusConflict, body
	case errors.Is(err, bluetooth.ErrNotConnected):
		body.Code = "ble_not_connected"
		return http.StatusConflict, body
	case errors.Is(err, bluetooth.ErrTooMany):
		body.Code = "ble_too_many"
		return http.StatusConflict, body
	case errors.Is(err, bluetooth.ErrUnsupported):
		body.Code = "ble_unsupported"
		return http.StatusNotImplemented, body
	case errors.As(err, new(*bluetooth.DeviceError)):
		body.Code = "ble_failed"
		return http.StatusBadGateway, body
	case errors.Is(err, target.ErrNoPower):
		body.Code = "no_power"
		return http.StatusNotFound, body
	case errors.Is(err, target.ErrNoSuchCore):
		body.Code = "no_such_core"
		return http.StatusNotFound, body
	case errors.Is(err, target.ErrNoProbe):
		body.Code = "no_probe"
		return http.StatusNotFound, body
	case errors.Is(err, target.ErrDebugger):
		body.Code = "debugger_attached"
		return http.StatusConflict, body
	case errors.Is(err, target.ErrProbeNotReady):
		body.Code = "probe_not_ready"
		return http.StatusServiceUnavailable, body
	case errors.Is(err, target.ErrTargetRunning):
		body.Code = "target_running"
		return http.StatusConflict, body
	case errors.Is(err, target.ErrCoreHalted):
		body.Code = "core_halted"
		return http.StatusConflict, body
	case errors.Is(err, uploads.ErrNotFound):
		body.Code = "not_found"
		return http.StatusNotFound, body
	case errors.Is(err, target.ErrRemoved):
		body.Code = "removed"
		return http.StatusConflict, body
	case errors.Is(err, errNotFound), errors.Is(err, target.ErrUnknown):
		body.Code = "not_found"
		return http.StatusNotFound, body
	}
	body.Code = "bad_request"
	return http.StatusBadRequest, body
}

var errNotFound = errors.New("not found")

// ErrBadLogin refuses a login with the wrong password.
var ErrBadLogin = auth.ErrBadLogin

// ErrShareChanged refuses a device save whose sharing (share and agents)
// was loaded before someone else changed it, so the save does not bring
// back a share that was taken away.
var ErrShareChanged = errors.New("the sharing of this device changed since you opened it; reopen the device")

// ErrShareRevisionMissing refuses a device save that carries share or
// agents but not the revision of the sharing it replaces: without it, a
// change made meanwhile cannot be noticed.
var ErrShareRevisionMissing = errors.New("share_revision is required with share or agents: send back the share_revision that GET returned")

// ErrToolOff means the bench's owner keeps agents from this operation.
var ErrToolOff = errors.New("this is turned off for agents on this bench")

// Tool groups that are off for agents until the owner turns them on. The
// names are those of internal/mcpserver.
const (
	groupFlash       = "flash"
	groupSerialFlash = "serial_flash"
	groupBLE         = "ble"
)

// toolOff is ErrToolOff for one group of tools, saying what is off.
type toolOff struct{ what string }

func (e toolOff) Error() string {
	return e.what + " turned off for agents on this bench; its owner can turn it on under Settings, AI tools"
}

func (e toolOff) Unwrap() error { return ErrToolOff }

var offText = map[string]string{
	groupFlash:       "flashing and erasing are",
	groupSerialFlash: "flashing and erasing are",
	groupBLE:         "Bluetooth LE is",
}

// agentMayUse refuses an agent when the owner has not turned the group of
// tools on. Hiding the MCP tools alone would leave this way around them.
func (s *Server) agentMayUse(w http.ResponseWriter, r *http.Request, group string) bool {
	if actor(r).Kind != target.KindAgent || s.AgentsMayUse == nil || s.AgentsMayUse(group) {
		return true
	}
	writeErr(w, toolOff{offText[group]})
	return false
}

type notFound struct{ error }

func (n notFound) Unwrap() error { return errNotFound }

func writeJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	enc := json.NewEncoder(w)
	enc.SetEscapeHTML(false)
	_ = enc.Encode(v)
}

func writeErr(w http.ResponseWriter, err error) {
	status, body := Classify(err)
	writeJSON(w, status, body)
}

func principal(r *http.Request) auth.Principal {
	p, _ := auth.From(r.Context())
	return p
}

func actor(r *http.Request) target.Actor { return principal(r).Actor }

// target looks up the request's target among those the caller may see.
// Over the mesh a missing board is named hub/board, and the error does
// not list the boards the caller may see: a reply names boards only as
// hub/board.
func (s *Server) target(r *http.Request) (*target.Target, error) {
	name := r.PathValue("target")
	t, err := s.Registry.GetFor(actor(r), name)
	if err != nil {
		if servedHub(r.Context()) != "" {
			return nil, notFound{unknownTarget{qualify(r.Context(), name)}}
		}
		return nil, notFound{err}
	}
	return t, nil
}

func decode(r *http.Request, v any) error {
	r.Body = http.MaxBytesReader(nil, r.Body, 1<<20)
	dec := json.NewDecoder(r.Body)
	dec.DisallowUnknownFields()
	if err := dec.Decode(v); err != nil {
		return errors.New("invalid JSON body: " + err.Error())
	}
	return nil
}

func (s *Server) whoami(w http.ResponseWriter, r *http.Request) {
	p := principal(r)
	// hub_id lets the page tell the signed-in user, whom another hub's
	// boards know with this hub's ID as origin, from that hub's own
	// people, who have no origin there.
	hub, hubID := "", ""
	if s.Remote != nil {
		hub, hubID = s.Remote.Self(), s.Remote.SelfID()
	}
	writeJSON(w, http.StatusOK, map[string]any{"actor": p.Actor, "owner": p.IsOwner(), "ble": p.MayUseBLE(), "version": s.Version, "hub": hub, "hub_id": hubID})
}

// loginRequest is the body of POST /api/v1/login.
type loginRequest struct {
	Password string `json:"password"`
}

// login starts a browser session for the owner's password.
func (s *Server) login(w http.ResponseWriter, r *http.Request) {
	var req loginRequest
	if err := decode(r, &req); err != nil {
		writeErr(w, err)
		return
	}
	session, p, err := s.Auth.Login(remoteIP(r.RemoteAddr), req.Password)
	if err != nil {
		var many *auth.TooManyAttemptsError
		if errors.As(err, &many) {
			w.Header().Set("Retry-After", strconv.Itoa(many.RetrySeconds()))
		}
		writeErr(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"token": session, "actor": p.Actor, "owner": p.IsOwner()})
}

// Setup sets the owner's first password: while the owner has none,
// anyone with the setup code, which benchhub printed when it started, may
// set it. internal/app implements it.
type Setup interface {
	// SetupNeeded says the owner has no password, so nobody can sign in
	// to the page.
	SetupNeeded() bool
	// CompleteSetup checks the setup code from the address from and sets
	// the owner's password. It returns a session for the owner. It fails
	// with ErrSetupDone when setup is not needed, with ErrBadSetupCode, or
	// with a *auth.TooManyAttemptsError.
	CompleteSetup(from, code, password string) (session string, p auth.Principal, err error)
}

var (
	// ErrSetupDone refuses a setup when the owner has a password.
	ErrSetupDone = errors.New("this hub's owner has a password already; sign in instead")
	// ErrBadSetupCode refuses a setup with the wrong setup code. It
	// never says what the code is.
	ErrBadSetupCode = errors.New("wrong setup code; it is in the window benchhub started in, in setup-code.txt next to its configuration and, on Windows, behind Show setup code in the tray menu")
)

// setupNeeded tells the page whether to offer setup. It never shows the
// code.
func (s *Server) setupNeeded(w http.ResponseWriter, _ *http.Request) {
	writeJSON(w, http.StatusOK, map[string]bool{"needed": s.Setup.SetupNeeded()})
}

// setupRequest is the body of POST /api/v1/setup.
type setupRequest struct {
	Code     string `json:"code"`
	Password string `json:"password"`
}

// setup sets the owner's first password and signs the page in, as login
// does.
func (s *Server) setup(w http.ResponseWriter, r *http.Request) {
	var req setupRequest
	if err := decode(r, &req); err != nil {
		writeErr(w, err)
		return
	}
	session, p, err := s.Setup.CompleteSetup(remoteIP(r.RemoteAddr), req.Code, req.Password)
	if err != nil {
		var many *auth.TooManyAttemptsError
		if errors.As(err, &many) {
			w.Header().Set("Retry-After", strconv.Itoa(many.RetrySeconds()))
		}
		writeErr(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"token": session, "actor": p.Actor, "owner": p.IsOwner()})
}

// remoteIP is the address part of host:port, which failed logins are
// counted by.
func remoteIP(addr string) string {
	if host, _, err := net.SplitHostPort(addr); err == nil {
		return host
	}
	return addr
}

// logout ends the caller's session. A personal token stays valid: it is
// not the browser's to end.
func (s *Server) logout(w http.ResponseWriter, r *http.Request) {
	if secret, ok := auth.Bearer(r); ok {
		s.Auth.Logout(secret)
	}
	w.WriteHeader(http.StatusNoContent)
}

func (s *Server) ports(w http.ResponseWriter, _ *http.Request) {
	if s.ListPorts == nil {
		writeJSON(w, http.StatusOK, []any{})
		return
	}
	p, err := s.ListPorts()
	if err != nil {
		writeErr(w, err)
		return
	}
	writeJSON(w, http.StatusOK, p)
}

func (s *Server) relays(w http.ResponseWriter, _ *http.Request) {
	if s.ListRelays == nil {
		writeJSON(w, http.StatusOK, []any{})
		return
	}
	// A system without HID relay support has none to offer.
	p, err := s.ListRelays()
	if err != nil {
		writeJSON(w, http.StatusOK, []any{})
		return
	}
	writeJSON(w, http.StatusOK, p)
}

func (s *Server) wsTicket(w http.ResponseWriter, r *http.Request) {
	writeJSON(w, http.StatusOK, map[string]string{"ticket": s.Auth.IssueTicket(principal(r))})
}

// listTargets lists the boards the caller may see: this hub's, then
// those of the other hubs. A request that came over the mesh gets this
// hub's boards only, so a listing never travels on from hub to hub.
//
// The query narrows the list (see FilterFrom); a listing that keeps no
// board of a hub does not ask that hub.
func (s *Server) listTargets(w http.ResponseWriter, r *http.Request) {
	filter, err := FilterFrom(r.URL.Query())
	if err != nil {
		writeErr(w, err)
		return
	}
	mesh := s.Fanout != nil && servedHub(r.Context()) == ""
	if mesh {
		filter = filter.For(s.Fanout.Self())
	}
	out := []Board{}
	for _, t := range s.Registry.Visible(actor(r)) {
		out = append(out, Board{Status: s.statusFor(r, t)})
	}
	if mesh {
		out = append(out, s.Fanout.BoardsFor(r.Context(), principal(r), filter)...)
	}
	writeJSON(w, http.StatusOK, filter.Filter(out))
}

func (s *Server) getTarget(w http.ResponseWriter, r *http.Request) {
	t, err := s.target(r)
	if err != nil {
		writeErr(w, err)
		return
	}
	writeJSON(w, http.StatusOK, s.statusFor(r, t))
}

// notes answers with what the board's owner wrote for whoever works on it.
func (s *Server) notes(w http.ResponseWriter, r *http.Request) {
	t, err := s.target(r)
	if err != nil {
		writeErr(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]string{"notes": t.Notes()})
}

func (s *Server) acquire(w http.ResponseWriter, r *http.Request) {
	t, err := s.target(r)
	if err != nil {
		writeErr(w, err)
		return
	}
	consoles, err := decodeConsoles(r)
	if err != nil {
		writeErr(w, err)
		return
	}
	if _, err := t.Acquire(actor(r), consoles); err != nil {
		writeErr(w, err)
		return
	}
	// Control as the caller may see it, not what Acquire answers for the
	// whole bench.
	writeJSON(w, http.StatusOK, t.ControlFor(actor(r)))
}

// consolesRequest is the optional body of POST .../control/acquire and
// .../control/release.
type consolesRequest struct {
	// Consoles are the consoles to take or give back. None means the
	// whole board.
	Consoles []string `json:"consoles"`
}

// decodeConsoles reads the optional body of acquire and release: a missing
// body, like an empty list, means the whole board (nil).
func decodeConsoles(r *http.Request) ([]string, error) {
	var req consolesRequest
	dec := json.NewDecoder(http.MaxBytesReader(nil, r.Body, 1<<20))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&req); err != nil {
		if errors.Is(err, io.EOF) {
			return nil, nil
		}
		return nil, errors.New("invalid JSON body: " + err.Error())
	}
	return req.Consoles, nil
}

// connectRequest is the body of POST .../connect.
type connectRequest struct {
	// TakeOver disconnects other devices that use the same serial port or
	// J-Link first.
	TakeOver bool `json:"take_over"`
}

func (s *Server) connect(w http.ResponseWriter, r *http.Request) {
	t, err := s.target(r)
	if err != nil {
		writeErr(w, err)
		return
	}
	var req connectRequest
	if r.ContentLength != 0 {
		if err := decode(r, &req); err != nil {
			writeErr(w, err)
			return
		}
	}
	if err := t.Connect(r.Context(), actor(r), req.TakeOver); err != nil {
		// Over the mesh the device in the way is named hub/device, as
		// a user of another hub addresses it.
		var inUse *target.InUseError
		if errors.As(err, &inUse) && servedHub(r.Context()) != "" && inUse.Device != "" {
			q := *inUse
			q.Device = qualify(r.Context(), q.Device)
			err = &q
		}
		writeErr(w, err)
		return
	}
	writeJSON(w, http.StatusOK, s.statusFor(r, t))
}

func (s *Server) disconnect(w http.ResponseWriter, r *http.Request) {
	t, err := s.target(r)
	if err != nil {
		writeErr(w, err)
		return
	}
	if err := t.Disconnect(r.Context(), actor(r)); err != nil {
		writeErr(w, err)
		return
	}
	writeJSON(w, http.StatusOK, s.statusFor(r, t))
}

func (s *Server) release(w http.ResponseWriter, r *http.Request) {
	t, err := s.target(r)
	if err != nil {
		writeErr(w, err)
		return
	}
	consoles, err := decodeConsoles(r)
	if err != nil {
		writeErr(w, err)
		return
	}
	if err := t.CheckConsoles(consoles); err != nil {
		writeErr(w, err)
		return
	}
	t.Release(actor(r), consoles)
	writeJSON(w, http.StatusOK, t.ControlFor(actor(r)))
}

func (s *Server) events(w http.ResponseWriter, r *http.Request) {
	t, err := s.target(r)
	if err != nil {
		writeErr(w, err)
		return
	}
	since, _ := strconv.ParseInt(r.URL.Query().Get("since"), 10, 64)
	evs, _ := t.Events().Since(since)
	out := []target.Event{}
	for _, e := range evs {
		if t.MaySee(actor(r), e) {
			out = append(out, e)
		}
	}
	writeJSON(w, http.StatusOK, out)
}

// ReadLog reads a's view of t's session log l: the entries of the
// consoles a may watch and, when a may watch the whole board, the board's
// own events, less those naming the holder of a console a may not watch
// (target.MaySee). A q.Allow of the caller narrows that further. Asking
// for a console a may not watch is forbidden.
func ReadLog(l *audit.Log, t *target.Target, a target.Actor, q audit.Query) ([]audit.Entry, error) {
	if q.Console != "" {
		if err := t.MayRead(a, q.Console); err != nil {
			return nil, err
		}
	}
	also, may := q.Allow, MayReadEntry(t, a)
	q.Allow = func(e audit.Entry) bool { return (also == nil || also(e)) && may(e) }
	return l.Read(q)
}

func (s *Server) log(w http.ResponseWriter, r *http.Request) {
	t, err := s.target(r)
	if err != nil {
		writeErr(w, err)
		return
	}
	var l *audit.Log
	if s.LogFor != nil {
		l = s.LogFor(t.Name)
	}
	if l == nil {
		writeJSON(w, http.StatusOK, []audit.Entry{})
		return
	}
	q := r.URL.Query()
	limit, _ := strconv.Atoi(q.Get("limit"))
	if q.Has("since") || q.Has("until") || q.Has("pattern") || q.Has("with") {
		s.searchLog(w, r, t, limit)
		return
	}
	entries, err := ReadLog(l, t, actor(r), audit.Query{Day: q.Get("day"), Console: q.Get("console"), Limit: limit})
	if err != nil {
		writeErr(w, err)
		return
	}
	if entries == nil {
		entries = []audit.Entry{}
	}
	writeJSON(w, http.StatusOK, entries)
}

func (s *Server) read(w http.ResponseWriter, r *http.Request) {
	t, err := s.target(r)
	if err != nil {
		writeErr(w, err)
		return
	}
	q := r.URL.Query()
	var since *int64
	if v := q.Get("since"); v != "" {
		n, err := strconv.ParseInt(v, 10, 64)
		if err != nil {
			writeErr(w, errors.New("since must be an integer offset"))
			return
		}
		since = &n
	}
	maxBytes, _ := strconv.Atoi(q.Get("max_bytes"))
	waitMS, _ := strconv.Atoi(q.Get("wait_ms"))
	raw := q.Get("raw") == "1" || q.Get("raw") == "true"
	res, err := t.Read(r.Context(), actor(r), r.PathValue("console"), since, maxBytes, time.Duration(waitMS)*time.Millisecond, raw)
	if errors.Is(err, target.ErrForbidden) {
		writeErr(w, err)
		return
	}
	if err != nil {
		writeErr(w, notFound{err})
		return
	}
	writeJSON(w, http.StatusOK, res)
}

// WriteRequest is the body of the write endpoint.
type WriteRequest struct {
	Data string `json:"data"`
	// Literal disables C-style escape decoding of Data.
	Literal bool `json:"literal,omitempty"`
}

func (s *Server) write(w http.ResponseWriter, r *http.Request) {
	t, err := s.target(r)
	if err != nil {
		writeErr(w, err)
		return
	}
	var req WriteRequest
	if err := decode(r, &req); err != nil {
		writeErr(w, err)
		return
	}
	data := []byte(req.Data)
	if !req.Literal {
		if data, err = stream.DecodeEscapes(req.Data); err != nil {
			writeErr(w, err)
			return
		}
	}
	// Report the offset from before the write: output caused by these keys
	// starts there, so callers pass it as "since" to expect. An offset taken
	// after the write can already be past a fast reply, such as a prompt.
	_, since := mustConsoleEnd(t, r.PathValue("console"))
	if err := t.Write(r.Context(), actor(r), r.PathValue("console"), data, target.WriteOptions{}); err != nil {
		writeErr(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"written": len(data), "since": since})
}

func mustConsoleEnd(t *target.Target, name string) (int64, int64) {
	c, err := t.Console(name)
	if err != nil {
		return 0, 0
	}
	return c.Ring().Bounds()
}

// ExpectRequest is the body of the expect and expect_send endpoints.
type ExpectRequest struct {
	Pattern string `json:"pattern"`
	// Since is the stream offset to search from; omit to search only output
	// that arrives after the call.
	Since *int64 `json:"since,omitempty"`
	// Send is the reply for expect_send, with C-style escapes.
	Send      string `json:"send,omitempty"`
	TimeoutMS int    `json:"timeout_ms,omitempty"`
}

func (s *Server) expectParams(w http.ResponseWriter, r *http.Request) (*target.Target, *ExpectRequest, *regexp.Regexp, int64, bool) {
	t, err := s.target(r)
	if err != nil {
		writeErr(w, err)
		return nil, nil, nil, 0, false
	}
	var req ExpectRequest
	if err := decode(r, &req); err != nil {
		writeErr(w, err)
		return nil, nil, nil, 0, false
	}
	re, err := regexp.Compile(req.Pattern)
	if err != nil || req.Pattern == "" {
		writeErr(w, errors.New("pattern must be a non-empty valid regular expression"))
		return nil, nil, nil, 0, false
	}
	var since int64
	if req.Since != nil {
		since = *req.Since
	} else {
		_, since = mustConsoleEnd(t, r.PathValue("console"))
	}
	return t, &req, re, since, true
}

func writeMatch(w http.ResponseWriter, m stream.Match, err error) {
	if err != nil {
		status, body := Classify(err)
		body.Partial = m.Before
		writeJSON(w, status, body)
		return
	}
	writeJSON(w, http.StatusOK, m)
}

func (s *Server) expect(w http.ResponseWriter, r *http.Request) {
	t, req, re, since, ok := s.expectParams(w, r)
	if !ok {
		return
	}
	m, err := t.Expect(r.Context(), actor(r), r.PathValue("console"), since, re, target.ClampWait(req.TimeoutMS))
	writeMatch(w, m, err)
}

func (s *Server) expectSend(w http.ResponseWriter, r *http.Request) {
	t, req, re, since, ok := s.expectParams(w, r)
	if !ok {
		return
	}
	reply, err := stream.DecodeEscapes(req.Send)
	if err != nil {
		writeErr(w, err)
		return
	}
	m, err := t.ExpectSend(r.Context(), actor(r), r.PathValue("console"), since, re, reply, target.ClampWait(req.TimeoutMS))
	writeMatch(w, m, err)
}

// ExecRequest is the body of the exec endpoint.
type ExecRequest struct {
	Cmd string `json:"cmd"`
	// Prompt overrides the console's configured prompt regexp.
	Prompt    string `json:"prompt,omitempty"`
	TimeoutMS int    `json:"timeout_ms,omitempty"`
	// Interrupt sends Ctrl-C first when the console is busy or the shell
	// waits for the rest of a line.
	Interrupt bool `json:"interrupt,omitempty"`
}

func (s *Server) exec(w http.ResponseWriter, r *http.Request) {
	t, err := s.target(r)
	if err != nil {
		writeErr(w, err)
		return
	}
	var req ExecRequest
	if err := decode(r, &req); err != nil {
		writeErr(w, err)
		return
	}
	var prompt *regexp.Regexp
	if req.Prompt != "" {
		if prompt, err = regexp.Compile(req.Prompt); err != nil {
			writeErr(w, err)
			return
		}
	}
	res, err := t.Exec(r.Context(), actor(r), r.PathValue("console"), req.Cmd, prompt, target.ClampWait(req.TimeoutMS), req.Interrupt)
	if err != nil {
		if res.Warning != "" {
			err = fmt.Errorf("%w (warning: %s)", err, res.Warning)
		}
		status, body := Classify(err)
		body.Partial = res.Output
		writeJSON(w, status, body)
		return
	}
	writeJSON(w, http.StatusOK, res)
}

func (s *Server) breakLine(w http.ResponseWriter, r *http.Request) {
	t, err := s.target(r)
	if err != nil {
		writeErr(w, err)
		return
	}
	var req struct {
		MS int `json:"ms"`
	}
	if r.ContentLength != 0 {
		if err := decode(r, &req); err != nil {
			writeErr(w, err)
			return
		}
	}
	if err := t.Break(r.Context(), actor(r), r.PathValue("console"), time.Duration(req.MS)*time.Millisecond); err != nil {
		writeErr(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]bool{"ok": true})
}

func (s *Server) lines(w http.ResponseWriter, r *http.Request) {
	t, err := s.target(r)
	if err != nil {
		writeErr(w, err)
		return
	}
	var req struct {
		DTR *bool `json:"dtr"`
		RTS *bool `json:"rts"`
	}
	if err := decode(r, &req); err != nil {
		writeErr(w, err)
		return
	}
	if err := t.SetLines(r.Context(), actor(r), r.PathValue("console"), req.DTR, req.RTS); err != nil {
		writeErr(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]bool{"ok": true})
}

func (s *Server) config(w http.ResponseWriter, r *http.Request) {
	t, err := s.target(r)
	if err != nil {
		writeErr(w, err)
		return
	}
	var req struct {
		Baud int `json:"baud"`
	}
	if err := decode(r, &req); err != nil {
		writeErr(w, err)
		return
	}
	if err := t.SetBaud(r.Context(), actor(r), r.PathValue("console"), req.Baud); err != nil {
		writeErr(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]bool{"ok": true})
}
