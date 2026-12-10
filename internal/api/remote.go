package api

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"net/http"
	"net/http/httputil"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/coder/websocket"
	"golang.org/x/sync/singleflight"

	"github.com/lyx10101010/embedded-benchhub/internal/auth"
	"github.com/lyx10101010/embedded-benchhub/internal/config"
	"github.com/lyx10101010/embedded-benchhub/internal/target"
)

// SplitName splits a target argument. hub is "" for this hub's own boards
// (a bare name, or self as the prefix); ok is false for a malformed address.
func SplitName(name, self string) (hub, board string, ok bool) {
	hub, board, found := strings.Cut(name, "/")
	if !found {
		return "", name, true
	}
	if board == "" || strings.Contains(board, "/") || config.CheckHubName(hub) != nil {
		return "", "", false
	}
	if hub == self {
		return "", board, true
	}
	return hub, board, true
}

// meshError is an error about reaching another hub, with a stable code:
// internal/mesh's *Error, and the edge's own (a link lost mid-request).
type meshError interface {
	error
	MeshCode() string
}

// meshStatus is the HTTP status that answers a mesh error code.
func meshStatus(code string) int {
	switch code {
	case "mesh_conflict":
		return http.StatusConflict
	case "mesh_busy":
		return http.StatusServiceUnavailable
	case "mesh_loop":
		return http.StatusLoopDetected
	case "forbidden":
		return http.StatusForbidden
	}
	return http.StatusBadGateway
}

// edgeError is a mesh error the edge finds itself.
type edgeError struct{ code, msg string }

func (e edgeError) Error() string    { return e.msg }
func (e edgeError) MeshCode() string { return e.code }

// linkLost says the way to hub broke while a request was on it.
func linkLost(hub string) error {
	return edgeError{"mesh_unreachable", "link to " + hub + " lost"}
}

// targetsPrefix starts the path of every route of one board.
const targetsPrefix = "/api/v1/targets/"

// forward sends requests for a board of another hub (hub/board) there,
// and serves a board of this hub named with its own prefix as the bare
// name. It runs inside the auth middleware, so the principal is known;
// only the paths of boards are looked at, never /api/v1/admin/….
func (s *Server) forward(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		self := s.meshSelf()
		if self == "" {
			next.ServeHTTP(w, r)
			return
		}
		rest, ok := strings.CutPrefix(r.URL.EscapedPath(), targetsPrefix)
		if !ok {
			next.ServeHTTP(w, r)
			return
		}
		seg, tail, found := strings.Cut(rest, "/")
		if found {
			tail = "/" + tail
		}
		name, err1 := url.PathUnescape(seg)
		plainTail, err2 := url.PathUnescape(tail)
		hub, board, ok := SplitName(name, self)
		if err1 != nil || err2 != nil || !ok {
			writeErr(w, notFound{unknownTarget{name}})
			return
		}
		if hub == "" {
			if board != name {
				r = withPath(r, targetsPrefix+board+plainTail, targetsPrefix+url.PathEscape(board)+tail)
			}
			next.ServeHTTP(w, r)
			return
		}
		if group, ok := agentGroup(tail); ok && !s.agentMayUse(w, r, group) {
			return
		}
		rt, err := s.Remote.Transport(principal(r), hub)
		if err != nil {
			writeErr(w, err)
			return
		}
		s.proxy(w, r, hub, rt, targetsPrefix+board+plainTail, targetsPrefix+url.PathEscape(board)+tail, isCoreRoute(tail))
	})
}

// meshSelf is this hub's name in the mesh; "" when it is in none, and
// then names with a hub are boards like any other, which do not exist.
func (s *Server) meshSelf() string {
	if s.Remote == nil {
		return ""
	}
	return s.Remote.Self()
}

// withPath is r with another path, escaped and not.
func withPath(r *http.Request, path, raw string) *http.Request {
	r2 := new(http.Request)
	*r2 = *r
	u := *r.URL
	u.Path, u.RawPath = path, raw
	r2.URL = &u
	return r2
}

// agentGroup is the group of tools off for agents that a board route,
// given by what follows the board's name as it is escaped, belongs to:
// the edge's owner keeps its agents from flashing on any hub. It splits
// the path and unescapes each segment, as the owner's router matches
// it: a console name may hold an escaped "/".
func agentGroup(escTail string) (string, bool) {
	segs, ok := tailSegments(escTail)
	if !ok {
		return "", false
	}
	switch {
	case len(segs) == 2 && segs[0] == "probe" && (segs[1] == "flash" || segs[1] == "erase"):
		return groupFlash, true
	case len(segs) == 4 && segs[0] == "probe" && segs[1] == "cores" && (segs[3] == "flash" || segs[3] == "erase"):
		return groupFlash, true
	case len(segs) == 3 && segs[0] == "consoles" && segs[2] == "flash":
		return groupSerialFlash, true
	}
	return "", false
}

// tailSegments splits what follows a board's name in a path, as it is
// escaped, and unescapes each segment, as the owner's router matches it.
func tailSegments(escTail string) ([]string, bool) {
	segs := strings.Split(strings.TrimPrefix(escTail, "/"), "/")
	for i, seg := range segs {
		var err error
		if segs[i], err = url.PathUnescape(seg); err != nil {
			return nil, false
		}
	}
	return segs, true
}

// isCoreRoute tells whether a board route is one of a probe core's.
func isCoreRoute(escTail string) bool {
	segs, ok := tailSegments(escTail)
	return ok && len(segs) >= 3 && segs[0] == "probe" && segs[1] == "cores"
}

// noCores is the answer to a core route of a hub from before cores, whose
// router answers it with a plain 404. A current hub answers 404 in JSON.
func noCores(resp *http.Response, hub string) {
	if resp.StatusCode != http.StatusNotFound || strings.HasPrefix(resp.Header.Get("Content-Type"), "application/json") {
		return
	}
	b, _ := json.Marshal(ErrorBody{Error: fmt.Sprintf("hub %s does not support cores; update it", hub), Code: "no_such_core"})
	_ = resp.Body.Close()
	resp.Body = io.NopCloser(bytes.NewReader(b))
	resp.ContentLength = int64(len(b))
	resp.Header.Set("Content-Type", "application/json")
	resp.Header.Set("Content-Length", strconv.Itoa(len(b)))
}

// edgeHeaders are the headers the edge sets on every reply. The owner's
// values are dropped, so a page never sees two versions and takes the
// owner's for an update of its own hub.
var edgeHeaders = []string{VersionHeader, "X-Content-Type-Options", "X-Frame-Options", "Referrer-Policy"}

// discardLog swallows the reverse proxy's own messages: every failure it
// reports reaches the caller as an error reply.
var discardLog = log.New(io.Discard, "", 0)

// proxy sends r to hub through rt with the given path, and copies the
// reply back as it comes. coreRoute marks a route of a probe core, which
// a hub from before cores does not know.
func (s *Server) proxy(w http.ResponseWriter, r *http.Request, hub string, rt http.RoundTripper, path, raw string, coreRoute bool) {
	rp := &httputil.ReverseProxy{
		Rewrite: func(pr *httputil.ProxyRequest) {
			pr.Out.URL.Scheme = "http"
			pr.Out.URL.Host = hub + ".mesh"
			pr.Out.URL.Path, pr.Out.URL.RawPath = path, raw
			pr.Out.Host = ""
			// The transport drops them too; they are this hub's.
			for _, k := range []string{"Authorization", "Cookie", auth.LocalHeader, "Proxy-Authorization"} {
				pr.Out.Header.Del(k)
			}
		},
		Transport:     rt,
		FlushInterval: -1,
		ErrorLog:      discardLog,
		ModifyResponse: func(resp *http.Response) error {
			for _, k := range edgeHeaders {
				resp.Header.Del(k)
			}
			if coreRoute {
				noCores(resp, hub)
			}
			return nil
		},
		ErrorHandler: func(w http.ResponseWriter, _ *http.Request, err error) {
			var me meshError
			switch {
			case errors.Is(err, context.Canceled):
				// The caller went away; nobody reads an answer.
			case errors.As(err, &me):
				writeErr(w, err)
			default:
				writeErr(w, linkLost(hub))
			}
		},
	}
	rp.ServeHTTP(w, r)
}

// sameOrigin is the check websocket.Accept makes: a page may open a
// stream only on the host it came from. The edge makes it before it
// forwards a stream, because the owning hub cannot: the Origin names a
// page of this hub.
func sameOrigin(r *http.Request) bool {
	origin := r.Header.Get("Origin")
	if origin == "" {
		return true
	}
	u, err := url.Parse(origin)
	return err == nil && strings.EqualFold(u.Host, r.Host)
}

// wsReadLimit is the largest WebSocket message either side may send.
const wsReadLimit = 64 << 10

// wsWriteTimeout is how long a stalled reader may hold up a write.
const wsWriteTimeout = 10 * time.Second

// relayConsole streams a console of board on hub to p: it opens the
// stream at the owning hub first, so a refusal comes back as the owner's
// answer, then accepts the browser and copies message by message. The
// edge, not the owner, ends the stream when p is removed here or the
// link breaks, and says why.
func (s *Server) relayConsole(w http.ResponseWriter, r *http.Request, p auth.Principal, usersCh <-chan struct{}, hub, board string) {
	if !sameOrigin(r) {
		writeJSON(w, http.StatusForbidden, ErrorBody{Error: "a page of another site may not open this console", Code: "forbidden"})
		return
	}
	rt, err := s.Remote.Transport(p, hub)
	if err != nil {
		writeErr(w, err)
		return
	}
	ctx, cancel := context.WithCancel(r.Context())
	defer cancel()
	u := "ws://" + hub + ".mesh/ws/targets/" + url.PathEscape(board) + "/consoles/" + url.PathEscape(r.PathValue("console"))
	owner, resp, err := websocket.Dial(ctx, u, &websocket.DialOptions{HTTPClient: &http.Client{Transport: rt}})
	if err != nil {
		var me meshError
		switch {
		case resp != nil && resp.StatusCode != http.StatusSwitchingProtocols:
			// The owner's (or a transit hub's) refusal, as it gave it.
			if ct := resp.Header.Get("Content-Type"); ct != "" {
				w.Header().Set("Content-Type", ct)
			}
			w.WriteHeader(resp.StatusCode)
			if resp.Body != nil {
				_, _ = io.Copy(w, resp.Body)
			}
		case errors.Is(err, context.Canceled):
		case errors.As(err, &me):
			writeErr(w, err)
		default:
			writeErr(w, linkLost(hub))
		}
		return
	}
	defer owner.CloseNow()
	browser, err := websocket.Accept(w, r, nil)
	if err != nil {
		return
	}
	defer browser.CloseNow()
	owner.SetReadLimit(wsReadLimit)
	browser.SetReadLimit(wsReadLimit)

	fromOwner := make(chan relayEnd, 1)
	fromBrowser := make(chan relayEnd, 1)
	go func() { fromOwner <- relay(ctx, owner, browser) }()
	go func() { fromBrowser <- relay(ctx, browser, owner) }()
	for {
		select {
		case end := <-fromOwner:
			if !end.read {
				// The browser does not take what it is sent.
				return
			}
			if code := websocket.CloseStatus(end.err); code != -1 {
				var ce websocket.CloseError
				errors.As(end.err, &ce)
				_ = browser.Close(sendable(code), ce.Reason)
				return
			}
			_ = browser.Close(websocket.StatusGoingAway, "link to "+hub+" lost")
			return
		case end := <-fromBrowser:
			if end.read {
				code := websocket.CloseStatus(end.err)
				if code == -1 {
					code = websocket.StatusGoingAway
				}
				_ = owner.Close(sendable(code), "")
			}
			return
		case <-usersCh:
			usersCh = s.Auth.Changed()
			if _, ok := s.Auth.Current(p); !ok {
				send := func(m wsMessage) error {
					b, _ := json.Marshal(m)
					wctx, c := context.WithTimeout(ctx, wsWriteTimeout)
					defer c()
					return browser.Write(wctx, websocket.MessageText, b)
				}
				s.endUserGone(p, send, browser)
				return
			}
		}
	}
}

// relayEnd is why one direction of a relayed stream stopped: read says
// it was reading from its source (not writing to the other side).
type relayEnd struct {
	read bool
	err  error
}

// relay copies messages from src to dst, as they are, until either side
// fails.
func relay(ctx context.Context, src, dst *websocket.Conn) relayEnd {
	for {
		typ, data, err := src.Read(ctx)
		if err != nil {
			return relayEnd{read: true, err: err}
		}
		wctx, cancel := context.WithTimeout(ctx, wsWriteTimeout)
		err = dst.Write(wctx, typ, data)
		cancel()
		if err != nil {
			return relayEnd{err: err}
		}
	}
}

// sendable is code if it may go in a close frame, else a normal closure:
// a peer that closed without a status, for example.
func sendable(code websocket.StatusCode) websocket.StatusCode {
	switch {
	case code == websocket.StatusNoStatusRcvd, code == websocket.StatusAbnormalClosure,
		code == websocket.StatusTLSHandshake, code < websocket.StatusNormalClosure, code >= 5000:
		return websocket.StatusNormalClosure
	}
	return code
}

// Board is a board as listed: a target's status, and for a board of
// another hub, which hub and how it is reached.
type Board struct {
	target.Status
	// Hub is the hub the board is on; empty for this hub's own boards.
	Hub string `json:"hub,omitempty"`
	// Path lists the hubs a request passes to reach it, ending with Hub.
	Path []string `json:"path,omitempty"`
}

// HubState is another hub as users see it next to the list of boards:
// whether it answered the last listing, or shares its name with another.
type HubState struct {
	Name    string   `json:"name"`
	ID      string   `json:"id,omitempty"` // administrators only
	Path    []string `json:"path"`
	Version string   `json:"version,omitempty"`
	State   string   `json:"state"` // ok, no_answer, conflict
	Error   string   `json:"error,omitempty"`
}

// Hub states, as HubState.State gives them.
const (
	hubOK       = "ok"
	hubNoAnswer = "no_answer"
	hubConflict = "conflict"
)

const (
	// listTimeout is how long a listing waits for each hub.
	listTimeout = 3 * time.Second
	// listCacheTTL is how long one user's answer from one hub is kept:
	// the page asks every 3 s.
	listCacheTTL = 2 * time.Second
	// listRefusedTTL is how long a hub's refusal of a user is kept. Each
	// refused listing lands in that hub's activity log; the user's access
	// there changes only when its owner edits a link.
	listRefusedTTL = time.Minute
	// maxListReply is the largest list of boards read from a hub.
	maxListReply = 16 << 20
	// maxHubError is the longest error text kept from a hub.
	maxHubError = 200
)

// Fanout lists the boards of the other hubs for a user: it asks every
// reachable hub at once, keeps each answer briefly per user and hub, and
// asks each hub once for concurrent listings of the same user.
type Fanout struct {
	remote  Remote
	group   singleflight.Group
	timeout time.Duration
	ttl     time.Duration
	now     func() time.Time

	mu      sync.Mutex
	cache   map[string]listed
	lastErr map[string]string // by hub: why its last listing failed
}

// listed is one user's boards on one hub, as that hub listed them.
type listed struct {
	boards []target.Status
	until  time.Time // when to ask again
}

// NewFanout returns a Fanout that reaches the other hubs through r.
func NewFanout(r Remote) *Fanout {
	return &Fanout{
		remote:  r,
		timeout: listTimeout,
		ttl:     listCacheTTL,
		now:     time.Now,
		cache:   map[string]listed{},
		lastErr: map[string]string{},
	}
}

// Boards lists p's boards on every reachable hub that is not in
// conflict, hub by hub in the order Remote.Hubs gives. A hub that does
// not answer in time adds nothing; States says why.
func (f *Fanout) Boards(ctx context.Context, p auth.Principal) []Board {
	self := f.remote.Self()
	hubs := f.remote.Hubs()
	parts := make([][]Board, len(hubs))
	var wg sync.WaitGroup
	for i, h := range hubs {
		if h.Conflict || h.Name == self {
			continue
		}
		wg.Add(1)
		go func() {
			defer wg.Done()
			parts[i] = f.hubBoards(ctx, p, h)
		}()
	}
	wg.Wait()
	var out []Board
	for _, part := range parts {
		out = append(out, part...)
	}
	return out
}

// hubBoards is p's boards on h, from the cache or from h.
func (f *Fanout) hubBoards(ctx context.Context, p auth.Principal, h Hub) []Board {
	key := string(p.Kind) + ":" + p.Name + "|" + h.Name
	sts, ok := f.cached(key)
	if !ok {
		ch := f.group.DoChan(key, func() (any, error) {
			sts, refused, err := f.fetch(p, h.Name)
			f.record(key, h.Name, sts, refused, err)
			return sts, err
		})
		select {
		case <-ctx.Done():
			return nil
		case res := <-ch:
			if res.Err != nil {
				return nil
			}
			sts = res.Val.([]target.Status)
		}
	}
	out := make([]Board, 0, len(sts))
	for _, st := range sts {
		out = append(out, Board{Status: st, Hub: h.Name, Path: slices.Clone(h.Path)})
	}
	return out
}

func (f *Fanout) cached(key string) ([]target.Status, bool) {
	f.mu.Lock()
	defer f.mu.Unlock()
	e, ok := f.cache[key]
	if !ok || !f.now().Before(e.until) {
		return nil, false
	}
	return e.boards, true
}

// record keeps a listing's outcome: the boards for key, and whether hub
// answered. A refusal is kept for listRefusedTTL, other answers for ttl.
func (f *Fanout) record(key, hub string, sts []target.Status, refused bool, err error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	now := f.now()
	if err != nil {
		f.lastErr[hub] = err.Error()
		return
	}
	delete(f.lastErr, hub)
	for k, e := range f.cache {
		if !now.Before(e.until) {
			delete(f.cache, k)
		}
	}
	keep := f.ttl
	if refused {
		keep = max(keep, listRefusedTTL)
	}
	f.cache[key] = listed{boards: sts, until: now.Add(keep)}
}

// fetch asks hub for p's boards. Names that do not start with hub/ are
// dropped: a hub lists only its own boards. A hub that refuses p
// answered all the same; it just has no boards for p, and refused is set.
func (f *Fanout) fetch(p auth.Principal, hub string) (sts []target.Status, refused bool, err error) {
	sts, err = f.fetchList(p, hub)
	if errors.Is(err, errRefused) {
		return []target.Status{}, true, nil
	}
	return sts, false, err
}

// errRefused is fetchList's error for a hub that answered 403.
var errRefused = errors.New("refused")

func (f *Fanout) fetchList(p auth.Principal, hub string) ([]target.Status, error) {
	rt, err := f.remote.Transport(p, hub)
	if err != nil {
		return nil, err
	}
	// Not the caller's context: other callers may wait for this answer.
	ctx, cancel := context.WithTimeout(context.Background(), f.timeout)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, "http://"+hub+".mesh/api/v1/targets", nil)
	if err != nil {
		return nil, err
	}
	noAnswer := func(err error) error {
		var me meshError
		switch {
		case ctx.Err() != nil:
			return fmt.Errorf("%s did not answer within %v", hub, f.timeout)
		case errors.As(err, &me):
			return err
		}
		return linkLost(hub)
	}
	resp, err := rt.RoundTrip(req)
	if err != nil {
		return nil, noAnswer(err)
	}
	defer resp.Body.Close()
	body, err := io.ReadAll(io.LimitReader(resp.Body, maxListReply))
	if err != nil {
		return nil, noAnswer(err)
	}
	if resp.StatusCode >= 500 {
		var eb ErrorBody
		if json.Unmarshal(body, &eb) != nil || eb.Error == "" {
			eb.Error = fmt.Sprintf("%s answered %s", hub, resp.Status)
		}
		return nil, errors.New(clip(eb.Error))
	}
	if resp.StatusCode == http.StatusForbidden {
		return nil, errRefused
	}
	if resp.StatusCode != http.StatusOK {
		return []target.Status{}, nil
	}
	var sts []target.Status
	if err := json.Unmarshal(body, &sts); err != nil {
		return nil, fmt.Errorf("%s sent a list that is not one", hub)
	}
	out := make([]target.Status, 0, len(sts))
	for _, st := range sts {
		if h, _, ok := SplitName(st.Name, ""); ok && h == hub {
			out = append(out, st)
		}
	}
	return out, nil
}

// clip shortens a hub's error text to what a list can show.
func clip(s string) string {
	r := []rune(s)
	if len(r) > maxHubError {
		return string(r[:maxHubError]) + "…"
	}
	return s
}

// States lists the reachable hubs and the names in conflict, with the
// outcome of the last listing of each. Only administrators see hub IDs,
// also in the text of a conflict.
func (f *Fanout) States(admin bool) []HubState {
	hubs := f.remote.Hubs()
	f.mu.Lock()
	defer f.mu.Unlock()
	out := make([]HubState, 0, len(hubs))
	for _, h := range hubs {
		st := HubState{Name: h.Name, Path: slices.Clone(h.Path), Version: h.Version, State: hubOK}
		if st.Path == nil {
			st.Path = []string{}
		}
		if admin {
			st.ID = h.ID
		}
		if h.Conflict {
			st.State, st.Error = hubConflict, conflictText(h, admin)
		} else if e, ok := f.lastErr[h.Name]; ok {
			st.State, st.Error = hubNoAnswer, e
		}
		out = append(out, st)
	}
	return out
}

// conflictText says that more than one hub has h's name; for an
// administrator, with their IDs and the neighbours they came from.
func conflictText(h Hub, admin bool) string {
	if !admin || len(h.Claims) == 0 {
		return fmt.Sprintf("two hubs are called %q; one of them must be renamed", h.Name)
	}
	parts := make([]string, len(h.Claims))
	for i, c := range h.Claims {
		id := c.ID
		if len(id) > 8 {
			id = id[:8]
		}
		parts[i] = "ID " + id
		if c.Via != "" {
			parts[i] += " via " + c.Via
		} else {
			parts[i] += " (this hub)"
		}
	}
	return fmt.Sprintf("two hubs are called %q (%s); one of them must be renamed", h.Name, strings.Join(parts, "; "))
}

// meshHubs answers GET /api/v1/mesh/hubs: the other hubs and their state,
// for every signed-in user.
func (s *Server) meshHubs(w http.ResponseWriter, r *http.Request) {
	if s.Fanout == nil {
		writeJSON(w, http.StatusOK, []HubState{})
		return
	}
	writeJSON(w, http.StatusOK, s.Fanout.States(principal(r).IsOwner()))
}
