package mesh

import (
	"strings"
	"time"
	"unicode"
)

// Event is one entry of the mesh activity log: a link up or down, a hub
// asking to link, a refused handshake or tunnel, a name in conflict, LAN
// discovery failing. It never holds a key.
type Event struct {
	// Time is when it happened.
	Time time.Time `json:"time"`
	// Kind is link_up, link_down, link_requested, handshake_refused,
	// tunnel_refused, conflict or discovery (LAN discovery cannot open
	// its port or send, or works again).
	Kind string `json:"kind"`
	// Hub is the hub it is about; empty when the name was not valid.
	Hub string `json:"hub,omitempty"`
	// Detail is the text for a person, naming the hub and, where it
	// matters, the address.
	Detail string `json:"detail"`
}

// emit records an event: to the log, and to Options.OnEvent. Call it
// without n.mu held: OnEvent may call back into the node.
func (n *Node) emit(kind, hub, detail string) {
	e := Event{Time: time.Now(), Kind: kind, Hub: hub, Detail: detail}
	n.log.Info("mesh: "+detail, "kind", kind, "hub", hub)
	if n.opts.OnEvent != nil {
		n.opts.OnEvent(e)
	}
}

// printable keeps a text from another hub fit for a log line: printable
// characters only, and at most max of them.
func printable(s string, max int) string {
	s = strings.Map(func(r rune) rune {
		if unicode.IsPrint(r) {
			return r
		}
		return -1
	}, s)
	if r := []rune(s); len(r) > max {
		s = string(r[:max]) + "…"
	}
	return s
}
