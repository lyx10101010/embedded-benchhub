package api

import (
	"context"
	"fmt"
	"net/url"
	"strconv"
	"strings"

	"github.com/lyx10101010/embedded-benchhub/internal/auth"
)

// BoardFilter narrows a list of boards. An agent that lists every board of
// every hub each time pays for it in context, and the hubs it does not
// need are asked for nothing.
type BoardFilter struct {
	// Match keeps the boards whose name or description contains it,
	// ignoring case.
	Match string
	// Hub keeps the boards of that hub, and only that hub is asked. This
	// hub's own name means Local.
	Hub string
	// Local keeps this hub's own boards, and no other hub is asked.
	Local bool
	// Connected keeps the boards whose ports are open.
	Connected bool
}

// FilterFrom reads a filter from a listing's query: match, hub, local and
// connected (a flag: 1, true, 0 or false).
func FilterFrom(q url.Values) (BoardFilter, error) {
	f := BoardFilter{Match: q.Get("match"), Hub: q.Get("hub")}
	for name, v := range map[string]*bool{"local": &f.Local, "connected": &f.Connected} {
		s := q.Get(name)
		if s == "" {
			continue
		}
		b, err := strconv.ParseBool(s)
		if err != nil {
			return BoardFilter{}, fmt.Errorf("%s=%s: give 1 or 0", name, s)
		}
		*v = b
	}
	return f, nil
}

// Keep reports whether b passes the filter.
func (f BoardFilter) Keep(b Board) bool {
	switch {
	case f.Local && b.Hub != "",
		f.Hub != "" && b.Hub != f.Hub,
		f.Connected && !b.Connected:
		return false
	case f.Match == "":
		return true
	}
	m := strings.ToLower(f.Match)
	return strings.Contains(strings.ToLower(b.Name), m) || strings.Contains(strings.ToLower(b.Description), m)
}

// Asks reports whether a listing with the filter asks the hub named hub.
func (f BoardFilter) Asks(hub string) bool {
	return !f.Local && (f.Hub == "" || f.Hub == hub)
}

// Filter returns the boards of bs that pass f.
func (f BoardFilter) Filter(bs []Board) []Board {
	out := []Board{}
	for _, b := range bs {
		if f.Keep(b) {
			out = append(out, b)
		}
	}
	return out
}

// For returns f as this hub (self) reads it: its own name as Hub means
// Local.
func (f BoardFilter) For(self string) BoardFilter {
	if f.Hub != "" && f.Hub == self {
		f.Hub, f.Local = "", true
	}
	return f
}

// Self is the name of this hub.
func (f *Fanout) Self() string { return f.remote.Self() }

// BoardsFor is Boards for a filter (read with For): it asks only the hubs
// the filter can keep boards of. The boards still need the filter.
func (f *Fanout) BoardsFor(ctx context.Context, p auth.Principal, filter BoardFilter) []Board {
	switch {
	case filter.Local:
		return nil
	case filter.Hub == "":
		return f.Boards(ctx, p)
	}
	for _, h := range f.remote.Hubs() {
		if h.Name == filter.Hub && !h.Conflict && h.Name != f.remote.Self() {
			return f.hubBoards(ctx, p, h)
		}
	}
	return nil
}
