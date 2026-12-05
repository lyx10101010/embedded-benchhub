package mesh

import (
	"fmt"
	"net"
	"slices"
	"strconv"
	"sync"
	"time"

	"github.com/lyx10101010/embedded-benchhub/internal/config"
)

const (
	// maxRequests bounds the link requests kept, and maxRequestsPerIP
	// those from one source address: anyone on the network can make a
	// key and ask.
	maxRequests      = 16
	maxRequestsPerIP = 2
	// requestTTL is how long a request is kept after its last attempt.
	requestTTL = 15 * time.Minute
	// maxRequestName bounds the name of a request in messages and pages.
	maxRequestName = 32
)

// Request is a hub without a link here that asked to link with this one:
// it showed its key, so its ID is its own, and was answered pending. An
// admin adds it or ignores it.
type Request struct {
	// ID is the hub's ID, from its key.
	ID string `json:"id"`
	// Name is the name it presented.
	Name string `json:"name"`
	// Address is where it said its web port is: its source IP and the
	// web port it presented; empty when it presented none.
	Address string `json:"address,omitempty"`
	// First and Last are when it asked first and last.
	First time.Time `json:"first"`
	Last  time.Time `json:"last"`
}

// request is a Request with the source IP it is counted against.
type request struct {
	Request
	ip string
}

// requests are the link requests, in memory only, oldest first.
type requests struct {
	mu sync.Mutex
	// now is the clock; tests replace it.
	now  func() time.Time
	list []*request
}

func (q *requests) clock() time.Time {
	if q.now != nil {
		return q.now()
	}
	return time.Now()
}

// pruneLocked drops the requests whose last attempt is older than
// requestTTL.
func (q *requests) pruneLocked(now time.Time) {
	q.list = slices.DeleteFunc(q.list, func(r *request) bool { return now.Sub(r.Last) >= requestTTL })
}

// note records an attempt of the hub id, called name, from the source IP
// ip, which presented webPort. A repeat of a recorded request updates
// it; fresh says the request is new. Past the limits a new request is
// not recorded, and the ones there stay.
func (q *requests) note(id, name, ip string, webPort int) (r Request, fresh, recorded bool) {
	q.mu.Lock()
	defer q.mu.Unlock()
	now := q.clock()
	q.pruneLocked(now)
	name = printable(name, maxRequestName)
	address := ""
	if webPort > 0 {
		address = net.JoinHostPort(ip, strconv.Itoa(webPort))
	}
	for _, e := range q.list {
		if e.ID == id {
			e.Name, e.Address, e.Last, e.ip = name, address, now, ip
			return e.Request, false, true
		}
	}
	fromIP := 0
	for _, e := range q.list {
		if e.ip == ip {
			fromIP++
		}
	}
	r = Request{ID: id, Name: name, Address: address, First: now, Last: now}
	if len(q.list) >= maxRequests || fromIP >= maxRequestsPerIP {
		return r, true, false
	}
	q.list = append(q.list, &request{Request: r, ip: ip})
	return r, true, true
}

// all returns the requests, oldest first.
func (q *requests) all() []Request {
	q.mu.Lock()
	defer q.mu.Unlock()
	q.pruneLocked(q.clock())
	out := make([]Request, len(q.list))
	for i, e := range q.list {
		out[i] = e.Request
	}
	return out
}

// get returns the request of the hub id.
func (q *requests) get(id string) (Request, bool) {
	q.mu.Lock()
	defer q.mu.Unlock()
	q.pruneLocked(q.clock())
	for _, e := range q.list {
		if e.ID == id {
			return e.Request, true
		}
	}
	return Request{}, false
}

// dropWhere drops the requests of the hubs for which drop is true.
func (q *requests) dropWhere(drop func(id string) bool) {
	q.mu.Lock()
	defer q.mu.Unlock()
	q.list = slices.DeleteFunc(q.list, func(r *request) bool { return drop(r.ID) })
}

// Pending returns the link requests, oldest first: hubs that asked to
// link with this one in the last 15 minutes, and that are neither linked
// nor ignored.
func (n *Node) Pending() []Request {
	all := n.reqs.all()
	n.mu.Lock()
	defer n.mu.Unlock()
	return slices.DeleteFunc(all, func(r Request) bool { return n.links[r.ID] != nil || n.ignored[r.ID] })
}

// Forget drops the request of the hub id, if there is one. The hub's
// next attempt is a new request.
func (n *Node) Forget(id string) {
	n.reqs.dropWhere(func(rid string) bool { return rid == id })
}

// noteRequest records the attempt of a hub that was answered pending, and
// reports whether it was a repeat of a recorded request. A new request
// is logged once.
func (n *Node) noteRequest(p peer, from string) (repeat bool) {
	r, fresh, recorded := n.reqs.note(p.ID, p.Name, from, p.WebPort)
	switch {
	case !recorded:
		n.log.Debug("mesh: link request not recorded: too many", "id", p.ID, "name", r.Name, "from", from)
		return false
	case !fresh:
		return true
	}
	n.emit("link_requested", validName(r.Name), fmt.Sprintf("%s (ID %s) at %s asks to link with this hub",
		orOtherHub(r.Name), config.ShortHubID(r.ID), from))
	return false
}
