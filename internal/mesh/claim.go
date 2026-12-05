package mesh

import (
	"fmt"
	"slices"
	"strings"
)

// The headers of a request between hubs. The edge sets them, every hop
// checks them, and the public HTTP port deletes them from every request,
// so a browser or an agent cannot send them through. HeaderHub, the
// handshake's, is not among them.
const (
	// HeaderTo names the hub the request is for.
	HeaderTo = "Benchhub-Mesh-To"
	// HeaderUser names the user the request is for: a user name, or
	// local@<edge> for the browser on the edge's bench machine.
	HeaderUser = "Benchhub-Mesh-User"
	// HeaderKind is the user's kind as the edge knows it: human or agent.
	HeaderKind = "Benchhub-Mesh-Kind"
	// HeaderOrigin names the edge: the hub the user signed in to.
	HeaderOrigin = "Benchhub-Mesh-Origin"
	// HeaderVia lists the hubs the request passed so far, edge first,
	// separated by commas.
	HeaderVia = "Benchhub-Mesh-Via"
)

// maxUserText bounds a claimed user name in messages and logs.
const maxUserText = 64

// checkClaim reports whether the link from neighbour lets it speak for
// user here: its users list holds user, or is empty. A neighbour without
// a configured link speaks for nobody. When refused, refusal is the text
// for the caller and the activity log.
func (n *Node) checkClaim(neighbour, user string) (refusal string, ok bool) {
	n.mu.Lock()
	self := n.self.Name
	ls := n.links[neighbour]
	ok = ls != nil && !ls.cfg.Off && (len(ls.cfg.Users) == 0 || slices.Contains(ls.cfg.Users, user))
	n.mu.Unlock()
	if ok {
		return "", true
	}
	return fmt.Sprintf("%s does not let %s speak for %s here", self, neighbour, printable(user, maxUserText)), false
}

// splitVia parses a Via header: the hubs a request passed so far.
func splitVia(v string) []string {
	if strings.TrimSpace(v) == "" {
		return nil
	}
	parts := strings.Split(v, ",")
	for i, p := range parts {
		parts[i] = strings.TrimSpace(p)
	}
	return parts
}
