package api

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"regexp"
	"time"

	"github.com/coder/websocket"

	"github.com/lyx10101010/embedded-benchhub/internal/auth"
	"github.com/lyx10101010/embedded-benchhub/internal/stream"
	"github.com/lyx10101010/embedded-benchhub/internal/target"
)

// replayBytes is how much console history a new browser connection receives.
const replayBytes = 64 << 10

// recentEvents is how many timeline events a new browser connection receives.
const recentEvents = 50

// wsMessage is a JSON message exchanged with the browser. Console output
// travels separately as binary frames.
type wsMessage struct {
	Type string `json:"type"`

	// Server to client.
	You     *target.Actor         `json:"you,omitempty"`
	Control *target.Control       `json:"control,omitempty"`
	Status  *stream.ConsoleStatus `json:"status,omitempty"`
	Event   *target.Event         `json:"event,omitempty"`
	Error   string                `json:"error,omitempty"`
	Code    string                `json:"code,omitempty"`
	Lost    int64                 `json:"lost,omitempty"`
	Admin   bool                  `json:"admin,omitempty"`

	// Client to server.
	Data string `json:"data,omitempty"`
	MS   int    `json:"ms,omitempty"`
	// Scope is what "take" and "release" act on: "console" (the default)
	// is this stream's console, "board" is the whole board.
	Scope string `json:"scope,omitempty"`
}

// websocket streams one console to a browser and accepts its keystrokes.
//
// Protocol: the client connects with ?ticket=<from POST /api/v1/ws-ticket>.
// A board of another hub (hub/board) is streamed from there, message by
// message, by relayConsole.
// The server sends a "hello" message, then binary frames with console output
// and JSON messages of type "control", "status", "event" and "error". The
// client sends {"type":"input","data":...}, {"type":"take"},
// {"type":"release"} and {"type":"break","ms":...}. "take" and "release"
// take an optional "scope": "console" (the default) or "board". Every
// "control" is the whole board's, as the user may see it.
func (s *Server) websocket(w http.ResponseWriter, r *http.Request) {
	// Taken before the user is looked up, so no change after the lookup
	// goes unnoticed. The loop below takes the next one as soon as this
	// one fires, before it looks the user up again: a channel taken
	// anywhere else could be one that a change already replaced.
	usersCh := s.Auth.Changed()
	p, ok := s.Auth.RedeemTicket(r.URL.Query().Get("ticket"))
	if ok {
		// The user may have changed since the ticket was issued.
		p, ok = s.Auth.Current(p)
	}
	if !ok {
		http.Error(w, "invalid or expired ticket", http.StatusUnauthorized)
		return
	}
	if self := s.meshSelf(); self != "" {
		name := r.PathValue("target")
		hub, board, ok := SplitName(name, self)
		switch {
		case !ok:
			writeErr(w, notFound{unknownTarget{name}})
			return
		case hub != "":
			s.relayConsole(w, r, p, usersCh, hub, board)
			return
		}
		// This hub's own name as the prefix: the board here.
		r.SetPathValue("target", board)
	}
	s.serveConsole(w, r, p, usersCh)
}

// serveConsole streams one console to p, an authenticated user as
// configured now, by the protocol websocket describes. usersCh is the
// Auth.Changed channel taken before p was looked up.
func (s *Server) serveConsole(w http.ResponseWriter, r *http.Request, p auth.Principal, usersCh <-chan struct{}) {
	actor := p.Actor
	// p stands in for the auth middleware, so the target lookup sees who
	// is asking.
	r = r.WithContext(auth.WithPrincipal(r.Context(), p))
	t, err := s.target(r)
	if err != nil {
		writeErr(w, err)
		return
	}
	console, err := t.Console(r.PathValue("console"))
	if err != nil {
		writeErr(w, err)
		return
	}
	if err := t.MayRead(actor, console.Name()); err != nil {
		writeErr(w, err)
		return
	}
	var opts *websocket.AcceptOptions
	if servedHub(r.Context()) != "" {
		// The request came over an authenticated link, carrying the
		// Origin of the page on the user's own hub. That hub checked
		// who the user is; this hub's Host means nothing to that page.
		opts = &websocket.AcceptOptions{InsecureSkipVerify: true}
	}
	conn, err := websocket.Accept(w, r, opts)
	if err != nil {
		return
	}
	conn.SetReadLimit(64 << 10)
	ctx, cancel := context.WithCancel(r.Context())
	defer cancel()
	defer conn.CloseNow()

	send := func(m wsMessage) error {
		b, _ := json.Marshal(m)
		wctx, c := context.WithTimeout(ctx, 10*time.Second)
		defer c()
		return conn.Write(wctx, websocket.MessageText, b)
	}

	ctl := t.ControlFor(actor)
	st := console.Status()
	if send(wsMessage{Type: "hello", You: &actor, Admin: p.Admin, Control: &ctl, Status: &st}) != nil {
		return
	}

	// gone ends the stream of a user who was removed meanwhile; the page
	// shows why, and signing in again fails. A renamed user's stream ends
	// too, since it was opened under the old name, and the page opens it
	// again under the new one.
	gone := func() { s.endUserGone(p, send, conn) }
	go s.wsReader(ctx, cancel, conn, t, console.Name(), p, send, gone)

	ring := console.Ring()
	_, end := ring.Bounds()
	pos := max(0, end-replayBytes)
	// Replay the recent timeline so a new viewer sees what just happened.
	_, lastSeq := latestEvent(t)
	lastSeq = max(0, lastSeq-recentEvents)
	lastState, lastError := st.State, st.LastError
	live := false
	// The port's state is polled, often enough that "Connected" follows
	// the port's opening without a noticeable delay.
	ticker := time.NewTicker(250 * time.Millisecond)
	defer ticker.Stop()
	// viewer is who the timeline is filtered for, as the user is now.
	viewer := actor
	for {
		ringCh := ring.Changed()
		evs, evCh := t.Events().Since(lastSeq)
		for i := range evs {
			e := evs[i]
			lastSeq = e.Seq
			if !t.MaySee(viewer, e) {
				continue
			}
			msg := wsMessage{Type: "event", Event: &e}
			if e.Kind == "control" {
				c := t.ControlFor(viewer)
				msg.Control = &c
			}
			if send(msg) != nil {
				return
			}
		}
		for {
			data, next, lost := ring.ReadFrom(pos, 32<<10)
			if lost > 0 && send(wsMessage{Type: "lost", Lost: lost}) != nil {
				return
			}
			if len(data) == 0 {
				break
			}
			pos = next
			wctx, c := context.WithTimeout(ctx, 10*time.Second)
			err := conn.Write(wctx, websocket.MessageBinary, data)
			c()
			if err != nil {
				return
			}
		}
		if !live {
			// Everything sent so far was history. The browser must not
			// answer terminal queries (such as "where is the cursor?")
			// found in it: those answers would be typed into the device.
			live = true
			if send(wsMessage{Type: "live"}) != nil {
				return
			}
		}
		select {
		case <-ctx.Done():
			return
		case <-t.Done():
			// The device was removed or reconfigured; the browser reloads
			// its device list and reconnects.
			_ = send(wsMessage{Type: "reload"})
			_ = conn.Close(websocket.StatusNormalClosure, "device changed")
			return
		case <-usersCh:
			usersCh = s.Auth.Changed()
			now, ok := s.Auth.Current(p)
			if !ok {
				gone()
				return
			}
			// A grant may have changed with the users; a console the
			// user may no longer watch stops streaming.
			if err := t.MayRead(now.Actor, console.Name()); err != nil {
				_ = send(wsMessage{Type: "error", Error: err.Error(), Code: "forbidden"})
				_ = conn.Close(websocket.StatusPolicyViolation, "forbidden")
				return
			}
			viewer = now.Actor
		case <-ringCh:
		case <-evCh:
		case <-ticker.C:
			st := console.Status()
			if st.State != lastState || st.LastError != lastError {
				lastState, lastError = st.State, st.LastError
				if send(wsMessage{Type: "status", Status: &st}) != nil {
					return
				}
			}
		}
	}
}

func latestEvent(t *target.Target) (target.Event, int64) {
	evs, _ := t.Events().Since(0)
	if len(evs) == 0 {
		return target.Event{}, 0
	}
	e := evs[len(evs)-1]
	return e, e.Seq
}

// errUserGone ends the stream of a user who was removed.
var errUserGone = errors.New("your user was removed from this bench; sign in again")

// errTokenReplaced ends a stream opened with a token that was replaced.
var errTokenReplaced = errors.New("the token this connection signed in with was replaced; sign in with the new one")

// endUserGone ends conn, the stream of p's user, who is gone meanwhile.
// A removed user's page shows why, and signing in again fails. A renamed
// user's stream was opened under the old name: the page is told the new
// one and opens the stream again, as the session follows the rename.
func (s *Server) endUserGone(p auth.Principal, send func(wsMessage) error, conn *websocket.Conn) {
	if to, ok := s.Auth.RenamedTo(p); ok {
		_ = send(wsMessage{Type: "error", Error: "your user was renamed to " + to + "; reconnecting", Code: "renamed"})
		_ = conn.Close(websocket.StatusNormalClosure, "user renamed")
		return
	}
	if s.Auth.TokenReplaced(p) {
		_ = send(wsMessage{Type: "error", Error: errTokenReplaced.Error(), Code: "unauthorized"})
		_ = conn.Close(websocket.StatusPolicyViolation, "token replaced")
		return
	}
	_ = send(wsMessage{Type: "error", Error: errUserGone.Error(), Code: "unauthorized"})
	_ = conn.Close(websocket.StatusPolicyViolation, "user removed")
}

// wsReader acts on the browser's messages as p's user is configured at
// that moment, not as when the stream opened: rights lost meanwhile are
// gone, and a removed user's stream ends.
func (s *Server) wsReader(ctx context.Context, cancel context.CancelFunc, conn *websocket.Conn, t *target.Target, console string, p auth.Principal, send func(wsMessage) error, gone func()) {
	defer cancel()
	for {
		typ, data, err := conn.Read(ctx)
		if err != nil {
			return
		}
		if typ != websocket.MessageText {
			continue
		}
		var m wsMessage
		if json.Unmarshal(data, &m) != nil {
			continue
		}
		now, ok := s.Auth.Current(p)
		if !ok {
			gone()
			return
		}
		actor := now.Actor
		var opErr error
		switch m.Type {
		case "input":
			if IsTerminalReport(m.Data) {
				// A terminal answering a query is not a person typing: never
				// take control for it, and drop it unless we hold control.
				if !t.Holds(actor, console) {
					continue
				}
			}
			opErr = t.Write(ctx, actor, console, []byte(m.Data), target.WriteOptions{AutoAcquire: true, Quiet: true})
		case "take":
			_, opErr = t.Acquire(actor, scopeConsoles(m.Scope, console))
		case "release":
			t.Release(actor, scopeConsoles(m.Scope, console))
		case "break":
			opErr = t.Break(ctx, actor, console, time.Duration(m.MS)*time.Millisecond)
		case "ping":
		}
		if opErr != nil {
			_, body := Classify(opErr)
			msg := wsMessage{Type: "error", Error: body.Error, Code: body.Code}
			if body.Holder != nil {
				c := t.ControlFor(actor)
				msg.Control = &c
			}
			if send(msg) != nil {
				return
			}
		}
	}
}

// scopeConsoles is the consoles a "take" or "release" with scope acts on
// from the stream of console: that console, unless the scope is "board",
// which is every resource (nil).
func scopeConsoles(scope, console string) []string {
	if scope == "board" {
		return nil
	}
	return []string{console}
}

// terminalReport matches replies a terminal emulator sends on its own:
// cursor position (ESC [ row ; col R), device attributes (ESC [ ? ... c,
// ESC [ > ... c), device status (ESC [ 0 n) and focus in/out (ESC [ I/O).
var terminalReport = regexp.MustCompile(`^\x1b\[(?:\d+;\d+R|[?>][\d;]*c|\d*n|[IO])$`)

// IsTerminalReport reports whether data is a reply generated by the
// browser's terminal emulator rather than a key a person pressed.
func IsTerminalReport(data string) bool { return terminalReport.MatchString(data) }
