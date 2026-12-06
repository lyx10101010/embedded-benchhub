package mesh

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"slices"
	"sync"
	"time"

	"github.com/lyx10101010/embedded-benchhub/internal/config"
)

// GonePath is the path of the request by which a hub tells another that
// one of its agents was removed or got a new token. It is served by the
// dispatcher, as from the hub at the other end of the link or tunnel it
// came over, and never reaches the inbound handler.
const GonePath = "/mesh/v1/agent-gone"

const (
	// maxGone bounds the gone agents a hub keeps telling other hubs
	// about; past it, the oldest is dropped.
	maxGone = 64
	// goneRetry is how often notes not yet delivered are tried again.
	goneRetry = 5 * time.Second
	// goneTimeout bounds one delivery.
	goneTimeout = 5 * time.Second
	// goneWorkers is how many hubs are told at once, so that hubs that
	// do not answer do not hold up the others.
	goneWorkers = 8
	// maxGoneBody bounds the body of a note.
	maxGoneBody = 16 << 10
)

// goneEntry is an agent of this hub that was removed or got a new token,
// when, the number of the note, and the hubs that were told.
type goneEntry struct {
	agent string
	at    time.Time
	seq   int64
	told  map[string]bool
}

// goneMsg is the body of a note: the agents, each with the number of its
// note.
type goneMsg struct {
	Agents []goneAgent `json:"agents"`
}

type goneAgent struct {
	ID  string `json:"id"`
	Seq int64  `json:"seq"`
}

// nextGoneSeqLocked numbers a new note: the time in Unix nanoseconds, so
// numbers still grow across a restart, but always above the last one,
// so they grow when the clock steps back too. n.goneMu is held.
func (n *Node) nextGoneSeqLocked() int64 {
	n.goneLast = max(n.goneLast+1, time.Now().UnixNano())
	return n.goneLast
}

// goneSeqOf is the number of the note about the agent agentID that is
// kept now, 0 for none. Requests of that agent carry it (HeaderGone), so
// the note does not end what they get even when it arrives after them.
func (n *Node) goneSeqOf(agentID string) int64 {
	n.goneMu.Lock()
	defer n.goneMu.Unlock()
	for _, e := range n.gone {
		if e.agent == agentID {
			return e.seq
		}
	}
	return 0
}

// AgentGone tells every hub this one reaches that its agent agentID was
// removed or got a new token, so they release the control it holds and
// end its streams at once. A hub that is not reached now is told when it
// is, until the note is older than the keep time (Options.GoneKeep).
func (n *Node) AgentGone(agentID string) {
	n.goneMu.Lock()
	n.gone = slices.DeleteFunc(n.gone, func(e *goneEntry) bool { return e.agent == agentID })
	n.gone = append(n.gone, &goneEntry{agent: agentID, at: time.Now(), seq: n.nextGoneSeqLocked(), told: map[string]bool{}})
	if len(n.gone) > maxGone {
		n.gone = slices.Delete(n.gone, 0, len(n.gone)-maxGone)
	}
	n.goneMu.Unlock()
	n.kickGone()
}

// kickGone makes the gone loop deliver at once.
func (n *Node) kickGone() {
	select {
	case n.goneNow <- struct{}{}:
	default:
	}
}

// goneKeep is how long a note is kept for hubs not reached yet.
func (n *Node) goneKeep() time.Duration {
	if n.opts.GoneKeep != nil {
		if d := n.opts.GoneKeep(); d > 0 {
			return d
		}
	}
	return config.DefaultAgentIdleRelease
}

// goneLoop delivers the notes when one is added, when the hubs reached
// change, and every goneRetry, until the node closes.
func (n *Node) goneLoop() {
	tick := time.NewTicker(goneRetry)
	defer tick.Stop()
	for {
		select {
		case <-n.ctx.Done():
			return
		case <-n.goneNow:
		case <-tick.C:
		}
		n.deliverGone()
	}
}

// deliverGone tells every hub reached now the notes it was not told yet,
// one request per hub and goneWorkers hubs at once, and drops the notes
// past the keep time.
func (n *Node) deliverGone() {
	keep := n.goneKeep()
	n.goneMu.Lock()
	n.gone = slices.DeleteFunc(n.gone, func(e *goneEntry) bool { return time.Since(e.at) > keep })
	if len(n.gone) == 0 {
		n.goneMu.Unlock()
		return
	}
	n.goneMu.Unlock()
	self := n.ID()
	ids := map[string]bool{}
	for _, h := range n.table.hubs() {
		ids[h.ID] = true
		for _, c := range h.Claims {
			ids[c.ID] = true
		}
	}
	delete(ids, self)
	work := make(chan string)
	var wg sync.WaitGroup
	for range min(goneWorkers, len(ids)) {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for id := range work {
				n.tellGone(id)
			}
		}()
	}
	for id := range ids {
		work <- id
	}
	close(work)
	wg.Wait()
}

// tellGone sends the hub with ID id the notes it was not told yet.
func (n *Node) tellGone(id string) {
	n.goneMu.Lock()
	var msg goneMsg
	var sent []*goneEntry
	for _, e := range n.gone {
		if !e.told[id] {
			msg.Agents = append(msg.Agents, goneAgent{ID: e.agent, Seq: e.seq})
			sent = append(sent, e)
		}
	}
	n.goneMu.Unlock()
	if len(sent) == 0 || !n.sendGone(id, msg) {
		return
	}
	n.goneMu.Lock()
	for _, e := range sent {
		e.told[id] = true
	}
	n.goneMu.Unlock()
}

// sendGone posts msg to the hub with ID id, over its link or the tunnel
// to it, and reports whether that hub took it.
func (n *Node) sendGone(id string, msg goneMsg) bool {
	body, _ := json.Marshal(msg)
	ctx, cancel := context.WithTimeout(n.ctx, goneTimeout)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, "http://"+id+idSuffix+GonePath, bytes.NewReader(body))
	if err != nil {
		return false
	}
	req.Header.Set("Content-Type", "application/json")
	resp, err := n.http.RoundTrip(req)
	if err != nil {
		n.log.Debug("mesh: agent note not delivered", "id", id, "err", err)
		return false
	}
	io.Copy(io.Discard, io.LimitReader(resp.Body, maxGoneBody))
	resp.Body.Close()
	return resp.StatusCode == http.StatusNoContent
}

// serveGone takes a note from the hub with ID origin, called name, whose
// key the link or tunnel it came over proved: each agent it names is
// that hub's own, and Options.OnAgentGone releases what it holds here.
func (n *Node) serveGone(w http.ResponseWriter, r *http.Request, origin, name string) {
	if r.Method != http.MethodPost {
		writeMeshErr(w, "", forbidden("", "a note of gone agents is a POST"))
		return
	}
	var msg goneMsg
	if err := json.NewDecoder(io.LimitReader(r.Body, maxGoneBody)).Decode(&msg); err != nil || len(msg.Agents) > maxGone {
		writeMeshErr(w, "", forbidden("", "a malformed note of gone agents"))
		return
	}
	for _, a := range msg.Agents {
		if config.CheckAgentID(a.ID) != nil || a.Seq <= 0 {
			continue
		}
		if n.opts.OnAgentGone != nil {
			n.opts.OnAgentGone(origin, name, a.ID, a.Seq)
		}
	}
	w.WriteHeader(http.StatusNoContent)
}
