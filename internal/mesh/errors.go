package mesh

import (
	"fmt"
	"strings"
)

// Error is a failure to reach a hub across the mesh. Its code is stable
// and goes to the caller as the "code" of an API error.
type Error struct {
	// Code is the stable error code, for example "mesh_unreachable".
	Code string
	// Hub is the hub the request was for.
	Hub string
	// Msg is the message for a person.
	Msg string
}

// Error returns the message.
func (e *Error) Error() string { return e.Msg }

// MeshCode returns the stable error code.
func (e *Error) MeshCode() string { return e.Code }

// unreachable says no route to hub is known.
func unreachable(hub string) *Error {
	return &Error{Code: "mesh_unreachable", Hub: hub, Msg: fmt.Sprintf("hub %q is unreachable", hub)}
}

// conflict says two hubs claim the name hub. A claim without a neighbour
// is this hub's own.
func conflict(hub string, claims []Claim) *Error {
	parts := make([]string, len(claims))
	for i, c := range claims {
		parts[i] = "ID " + shortID(c.ID)
		if c.Via != "" {
			parts[i] += " via " + c.Via
		} else {
			parts[i] += " (this hub)"
		}
	}
	return &Error{
		Code: "mesh_conflict",
		Hub:  hub,
		Msg:  fmt.Sprintf("two hubs are called %q (%s); one of them must be renamed", hub, strings.Join(parts, "; ")),
	}
}

// busy says the link to the next hop has no stream to spare.
func busy(hub string) *Error {
	return &Error{Code: "mesh_busy", Hub: hub, Msg: fmt.Sprintf("too many requests on the link to %q; try again", hub)}
}

// loop says the request already passed hub.
func loop(hub string) *Error {
	return &Error{Code: "mesh_loop", Hub: hub, Msg: fmt.Sprintf("request loop through %q", hub)}
}

// shortID is the part of a hub ID that people compare: its first 8 hex
// digits.
func shortID(id string) string {
	if len(id) > 8 {
		return id[:8]
	}
	return id
}
