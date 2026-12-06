package mesh

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"slices"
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
	// maxGoneBody bounds the body of a note.
	maxGoneBody = 16 << 10
)

// goneEntry is an agent of this hub that was removed or got a new token,
// when, and the hubs that were told.
type goneEntry struct {
	agent string
	at    time.Time
	told  map[string]bool
}

// goneMsg is the body of a note: the agents and when each went, in Unix
// nanoseconds of the sending hub's clock.
type goneMsg struct {
	Agents []goneAgent `json:"agents"`
}

type goneAgent struct {
	ID string `json:"id"`
	At int64  `json:"at"`
}

// AgentGone tells every hub this one reaches that its agent agentID was
// removed or got a new token, so they release the control it holds and
// end its streams at once. A hub that is not reached now is told when it
// is, until the note is older than the keep time (Options.GoneKeep).
func (n *Node) AgentGone(agentID string) {
	n.goneMu.Lock()
	n.gone = slices.DeleteFunc(n.gone, func(e *goneEntry) bool { return e.agent == agentID })
	n.gone = append(n.gone, &goneEntry{agent: agentID, at: time.Now(), told: map[string]bool{}})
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
// one request per hub, and drops the notes past the keep time.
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
	for id := range ids {
		n.goneMu.Lock()
		var msg goneMsg
		var sent []*goneEntry
		for _, e := range n.gone {
			if !e.told[id] {
				msg.Agents = append(msg.Agents, goneAgent{ID: e.agent, At: e.at.UnixNano()})
				sent = append(sent, e)
			}
		}
		n.goneMu.Unlock()
		if len(sent) == 0 || !n.sendGone(id, msg) {
			continue
		}
		n.goneMu.Lock()
		for _, e := range sent {
			e.told[id] = true
		}
		n.goneMu.Unlock()
	}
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
		if config.CheckAgentID(a.ID) != nil {
			continue
		}
		if n.opts.OnAgentGone != nil {
			n.opts.OnAgentGone(origin, name, a.ID, time.Unix(0, a.At))
		}
	}
	w.WriteHeader(http.StatusNoContent)
}
