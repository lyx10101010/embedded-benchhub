package mesh

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"net/http"
	"net/http/httputil"
	"slices"
	"strings"
	"sync"

	"github.com/lyx10101010/embedded-benchhub/internal/auth"
	"github.com/lyx10101010/embedded-benchhub/internal/config"
	"github.com/lyx10101010/embedded-benchhub/internal/target"
)

// meshSuffix ends the host of every request between hubs: the request
// for lab-c goes to http://lab-c.mesh/…, and the hop transport's dialer
// finds the next hop for it.
const meshSuffix = ".mesh"

// copyBuffer is the size of the buffers that copy bodies in transit.
const copyBuffer = 32 << 10

// credentialHeaders carry a caller's credentials for the edge. None of them
// goes on to another hub: the mesh headers say who the request is for.
// auth.LocalHeader grants nothing any more, but an older hub would
// honour it.
var credentialHeaders = []string{"Authorization", "Cookie", auth.LocalHeader, "Proxy-Authorization"}

// meshHeaders are the headers between hubs.
var meshHeaders = []string{HeaderTo, HeaderOrigin, HeaderOriginName, HeaderKind, HeaderAgent, HeaderName, HeaderVia}

// statusOf is the HTTP status that answers a mesh error code.
func statusOf(code string) int {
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

// forbidden refuses a request: one the link may not send, one for
// someone no hub could be, or one for a principal that is never
// forwarded.
func forbidden(hub, msg string) *Error {
	return &Error{Code: "forbidden", Hub: hub, Msg: msg}
}

// writeMeshErr answers a request with a mesh error, in the shape of every
// API error: {"error": …, "code": …}. An error that is no *Error, such as
// a stream that broke on the way, is mesh_unreachable for hub.
func writeMeshErr(w http.ResponseWriter, hub string, err error) {
	var me *Error
	if !errors.As(err, &me) {
		me = &Error{Code: "mesh_unreachable", Hub: hub, Msg: fmt.Sprintf("hub %q did not answer", hub)}
	}
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(statusOf(me.Code))
	enc := json.NewEncoder(w)
	enc.SetEscapeHTML(false)
	_ = enc.Encode(map[string]string{"error": me.Msg, "code": me.Code})
}

// bufferPool hands out the copy buffers of transit.
type bufferPool struct{ p sync.Pool }

// Get returns a buffer of copyBuffer bytes.
func (b *bufferPool) Get() []byte {
	if v, ok := b.p.Get().(*[]byte); ok {
		return *v
	}
	return make([]byte, copyBuffer)
}

// Put takes a buffer back.
func (b *bufferPool) Put(buf []byte) {
	if cap(buf) >= copyBuffer {
		buf = buf[:copyBuffer]
		b.p.Put(&buf)
	}
}

var transitBuffers = &bufferPool{}

// newHTTPTransport is the node's one transport for requests to other
// hubs. Every request gets a stream of its own (no keep-alive), no proxy
// is ever used, and bodies pass as they are: in transit nothing is
// compressed or decompressed.
func (n *Node) newHTTPTransport() *http.Transport {
	return &http.Transport{
		Proxy:                  nil,
		DialContext:            n.dialHub,
		DisableKeepAlives:      true,
		DisableCompression:     true,
		MaxResponseHeaderBytes: 64 << 10,
		WriteBufferSize:        copyBuffer,
		ReadBufferSize:         copyBuffer,
	}
}

// dialHub opens a stream for a request to <hub>.mesh, to the next hop on
// the way to hub. It fails with the route table's *Error when hub is
// unreachable or in conflict, and with openStream's when the link to the
// next hop is gone or busy.
//
// Opening a stream does not wait for the neighbour's acknowledgement.
// yamux closes the whole link when one does not come within 5 s
// (StreamOpenTimeout): a neighbour that acknowledges nothing for that
// long is not reading the link at all, and the request then fails as
// mesh_unreachable, as it would when keep-alives end the link.
func (n *Node) dialHub(ctx context.Context, _, addr string) (net.Conn, error) {
	host, _, err := net.SplitHostPort(addr)
	if err != nil {
		host = addr
	}
	hub, ok := strings.CutSuffix(host, meshSuffix)
	if !ok {
		return nil, unreachable(printable(host, 64))
	}
	next, _, err := n.table.lookup(hub)
	if err != nil {
		return nil, err
	}
	return n.openStream(ctx, next)
}

// hopTransport carries the requests of this hub's owner or one of its
// agents from this hub, the edge, to another hub.
type hopTransport struct {
	n                    *Node
	hub, self, selfID    string
	kind, agent, display string
}

// Transport returns the RoundTripper that carries p's requests to hub.
// Whatever URL a request has, it goes to hub with the path and query it
// has, less the query parameter ticket; the caller's credentials stay
// here, and the mesh headers say who it is for: this hub's ID, the kind,
// the agent's ID and the name.
//
// It fails before any I/O, with an *Error: forbidden for benchhub
// itself, for the person on a loopback GDB port (auth.LocalName), who did
// not sign in, for a principal without a name or kind and for one that
// arrived from another hub (it is never forwarded again); the route
// table's error when hub is unreachable or in conflict.
func (n *Node) Transport(p auth.Principal, hub string) (http.RoundTripper, error) {
	switch {
	case p.OriginID != "" || p.Origin != "":
		return nil, forbidden(hub, fmt.Sprintf("a caller of %s cannot be sent on to another hub", p.Origin))
	case p.Kind == target.KindHuman && (p.ID == auth.SystemID || p.Name == auth.SystemName):
		return nil, forbidden(hub, "benchhub itself does not act on other hubs")
	case p.Kind == target.KindHuman && (p.ID != "" || p.Name == "" || p.Name == auth.LocalName):
		return nil, forbidden(hub, "only a signed-in owner or agent can use other hubs")
	case p.Kind == target.KindAgent && (p.ID == "" || p.Name == ""):
		return nil, forbidden(hub, "only a signed-in owner or agent can use other hubs")
	case p.Kind != target.KindHuman && p.Kind != target.KindAgent:
		return nil, forbidden(hub, "only a signed-in owner or agent can use other hubs")
	}
	if _, _, err := n.table.lookup(hub); err != nil {
		return nil, err
	}
	self := n.selfPeer()
	agent := ""
	if p.Kind == target.KindAgent {
		agent = p.ID
	}
	return &hopTransport{n: n, hub: hub, self: self.Name, selfID: self.ID, kind: string(p.Kind), agent: agent, display: p.Name}, nil
}

// RoundTrip sends a copy of req to the hub.
func (t *hopTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	out := req.Clone(req.Context())
	out.RequestURI = ""
	out.URL.Scheme = "http"
	out.URL.Host = t.hub + meshSuffix
	out.URL.User = nil
	out.Host = ""
	if q := out.URL.Query(); q.Has("ticket") {
		q.Del("ticket")
		out.URL.RawQuery = q.Encode()
	}
	for _, k := range credentialHeaders {
		out.Header.Del(k)
	}
	for _, k := range meshHeaders {
		out.Header.Del(k)
	}
	out.Header.Set(HeaderTo, t.hub)
	out.Header.Set(HeaderOrigin, t.selfID)
	out.Header.Set(HeaderOriginName, t.self)
	out.Header.Set(HeaderKind, t.kind)
	if t.agent != "" {
		out.Header.Set(HeaderAgent, t.agent)
	}
	out.Header.Set(HeaderName, t.display)
	out.Header.Set(HeaderVia, t.self)
	return t.n.http.RoundTrip(out)
}

// dispatch handles every request a neighbour sends over a link. In
// order: the link must be live and the request for someone its path can
// vouch for (checkClaim); the request must not have passed this hub, nor
// MaxPath hubs; a request for another hub goes on to it (transit); a
// request for this hub reaches the inbound handler with the caller's
// principal in its context.
func (n *Node) dispatch(w http.ResponseWriter, r *http.Request) {
	s := sessionOf(r.Context())
	if s == nil {
		writeMeshErr(w, "", forbidden("", auth.ErrBadClaim.Error()))
		return
	}
	neighbour := s.hub
	origin := r.Header.Get(HeaderOrigin)
	via := splitVia(strings.Join(r.Header.Values(HeaderVia), ","))
	if refusal, ok := n.checkClaim(s, origin, via); !ok {
		if more, log := n.refusals.note(neighbour, origin); log {
			detail := refusal
			if more > 0 {
				detail += fmt.Sprintf(" (%d more refused since the last entry)", more)
			}
			n.emit("claim_refused", neighbour, detail)
		}
		writeMeshErr(w, "", forbidden("", refusal))
		return
	}
	self := n.Self()
	if slices.Contains(via, self) || len(via) >= MaxPath {
		writeMeshErr(w, self, loop(self))
		return
	}
	if to := r.Header.Get(HeaderTo); to != self {
		n.transit(w, r, to, append(via, self))
		return
	}
	if n.opts.Auth == nil {
		writeMeshErr(w, self, forbidden(self, auth.ErrBadClaim.Error()))
		return
	}
	p, err := n.opts.Auth.Remote(r.Header.Get(HeaderKind), r.Header.Get(HeaderAgent), r.Header.Get(HeaderName), origin, r.Header.Get(HeaderOriginName))
	if err != nil {
		writeMeshErr(w, self, forbidden(self, err.Error()))
		return
	}
	n.ownerHandler().ServeHTTP(w, r.WithContext(auth.WithPrincipal(r.Context(), p)))
}

// transit sends a request on to the hub to, unchanged apart from Via,
// which gets this hub, and the URL's host. Streamed replies and
// upgraded connections pass as they come.
func (n *Node) transit(w http.ResponseWriter, r *http.Request, to string, via []string) {
	if config.CheckHubName(to) != nil {
		writeMeshErr(w, "", unreachable(printable(to, 64)))
		return
	}
	rp := &httputil.ReverseProxy{
		Rewrite: func(pr *httputil.ProxyRequest) {
			pr.Out.URL.Scheme = "http"
			pr.Out.URL.Host = to + meshSuffix
			pr.Out.Header.Set(HeaderVia, strings.Join(via, ","))
		},
		Transport:     n.http,
		FlushInterval: -1,
		BufferPool:    transitBuffers,
		ErrorLog:      slog.NewLogLogger(n.log.Handler(), slog.LevelDebug),
		ErrorHandler: func(w http.ResponseWriter, _ *http.Request, err error) {
			writeMeshErr(w, to, err)
		},
	}
	rp.ServeHTTP(w, r)
}
