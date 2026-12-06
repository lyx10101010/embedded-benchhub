package mesh

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"net/http"
	"strconv"
	"strings"
	"sync"

	"github.com/lyx10101010/embedded-benchhub/internal/auth"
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

// meshHeaders are the headers of a request between hubs.
var meshHeaders = []string{HeaderKind, HeaderAgent, HeaderName, HeaderGone}

// meshHeaderPrefix starts the name of every header between hubs. None
// of them goes on from a caller: the edge sets the ones it means.
const meshHeaderPrefix = "Benchhub-Mesh-"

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

// idSuffix ends the host of a request for a hub named by its ID rather
// than by its name: http://<id>.id.mesh/…. A hub name has no dots, so
// the two never mix.
const idSuffix = ".id" + meshSuffix

// dialHub opens a stream for a request to <hub>.mesh, or to <id>.id.mesh.
// A hub that is a neighbour gets a stream of its link; any other hub a
// stream of the tunnel to it, which is opened first when there is none
// (tunnelTo). It fails with the route table's *Error when the hub is
// unreachable or its name in conflict, with openStream's when the link
// to the next hop is gone or busy, and with tunnelTo's when the tunnel
// cannot be opened.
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
	var next string
	var r Route
	if id, ok := strings.CutSuffix(host, idSuffix); ok {
		next, r, err = n.table.lookupID(id)
	} else if hub, ok := strings.CutSuffix(host, meshSuffix); ok {
		next, r, err = n.table.lookup(hub)
	} else {
		return nil, unreachable(printable(host, 64))
	}
	if err != nil {
		return nil, err
	}
	if len(r.Path) == 1 {
		// The neighbour itself: its link's key is the hub's.
		return n.openStream(ctx, next)
	}
	// A tunnel that closed as it was handed out (its idle end, or the
	// other end) is opened again, once.
	for try := 0; ; try++ {
		t, err := n.tunnelTo(ctx, r.ID, r.Hub, next)
		if err != nil {
			return nil, err
		}
		conn, err := t.open()
		if err == nil || try > 0 || !t.ys.IsClosed() {
			return conn, err
		}
	}
}

// hopTransport carries the requests of this hub's owner or one of its
// agents from this hub, the edge, to another hub.
type hopTransport struct {
	n                    *Node
	hub                  string
	kind, agent, display string
}

// Transport returns the RoundTripper that carries p's requests to hub.
// Whatever URL a request has, it goes to hub with the path and query it
// has, less the query parameter ticket; the caller's credentials stay
// here, and the mesh headers say who it is for: the kind, the agent's ID
// and the name, and for an agent the number of its last gone note. Which hub it comes from is not said: the hub at the other
// end knows it from the key of the link or the tunnel it arrives on.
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
	agent := ""
	if p.Kind == target.KindAgent {
		agent = p.ID
	}
	return &hopTransport{n: n, hub: hub, kind: string(p.Kind), agent: agent, display: p.Name}, nil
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
	for k := range out.Header {
		if strings.HasPrefix(http.CanonicalHeaderKey(k), meshHeaderPrefix) {
			out.Header.Del(k)
		}
	}
	out.Header.Set(HeaderKind, t.kind)
	if t.agent != "" {
		out.Header.Set(HeaderAgent, t.agent)
		if seq := t.n.goneSeqOf(t.agent); seq > 0 {
			out.Header.Set(HeaderGone, strconv.FormatInt(seq, 10))
		}
	}
	out.Header.Set(HeaderName, t.display)
	return t.n.http.RoundTrip(out)
}

// dispatch handles every request that arrives over a link or a tunnel.
// A CONNECT over a link asks for a tunnel (relay); over a tunnel it is
// refused, as a tunnel carries no tunnels. Any other request is from the
// hub at the other end of the link or the tunnel, whose key the
// handshake proved: the link or the tunnel must still be the live one,
// and a note of gone agents (GonePath) is taken as that hub's; any other
// request reaches the inbound handler with the principal of
// that hub's owner or agent (auth.Remote) in its context. The headers
// say only who of that hub it is for, never which hub.
func (n *Node) dispatch(w http.ResponseWriter, r *http.Request) {
	var id, name string
	switch s, t := sessionOf(r.Context()), tunnelOf(r.Context()); {
	case s != nil:
		if !n.liveSession(s) {
			writeMeshErr(w, "", forbidden("", fmt.Sprintf("%s does not take requests from %s now", n.Self(), s.hub)))
			return
		}
		if r.Method == http.MethodConnect {
			n.relay(w, r, s)
			return
		}
		id, name = s.id, s.hub
	case t != nil:
		if !n.liveTunnel(t) {
			writeMeshErr(w, "", forbidden("", fmt.Sprintf("%s does not take requests from %s now", n.Self(), t.hub)))
			return
		}
		if r.Method == http.MethodConnect {
			writeMeshErr(w, "", forbidden("", "a tunnel does not carry tunnels"))
			return
		}
		id, name = t.id, t.hub
	default:
		writeMeshErr(w, "", forbidden("", auth.ErrBadClaim.Error()))
		return
	}
	if r.URL.Path == GonePath {
		n.serveGone(w, r, id, name)
		return
	}
	self := n.Self()
	if n.opts.Auth == nil {
		writeMeshErr(w, self, forbidden(self, auth.ErrBadClaim.Error()))
		return
	}
	p, err := n.opts.Auth.Remote(r.Header.Get(HeaderKind), r.Header.Get(HeaderAgent), r.Header.Get(HeaderName), id, name)
	if err == nil {
		p.GoneSeq, err = goneSeqHeader(r.Header, p.Kind)
	}
	if err != nil {
		writeMeshErr(w, self, forbidden(self, err.Error()))
		return
	}
	n.ownerHandler().ServeHTTP(w, r.WithContext(auth.WithPrincipal(r.Context(), p)))
}

// goneSeqHeader reads HeaderGone: a positive number, for an agent only;
// 0 when absent.
func goneSeqHeader(h http.Header, kind target.Kind) (int64, error) {
	v := h.Get(HeaderGone)
	if v == "" {
		return 0, nil
	}
	seq, err := strconv.ParseInt(v, 10, 64)
	if err != nil || seq <= 0 || kind != target.KindAgent {
		return 0, auth.ErrBadClaim
	}
	return seq, nil
}

// liveSession reports whether s is the live session of its link, and the
// link is on. A session that lost to a duplicate, or was detached and is
// still closing, speaks for nobody.
func (n *Node) liveSession(s *session) bool {
	n.mu.Lock()
	defer n.mu.Unlock()
	ls := n.links[s.id]
	return ls != nil && ls.sess == s && !ls.cfg.Off
}
