package auth

import (
	"fmt"
	"testing"
)

// remoteOf builds the principal of a caller of the hub origin.
func remoteOf(t *testing.T, a *Auth, origin, kind, id, name string) Principal {
	t.Helper()
	p, err := a.Remote(kind, id, name, origin, "lab-x")
	if err != nil {
		t.Fatal(err)
	}
	return p
}

// An agent of another hub that its hub says is gone is no longer current
// in any principal built before: its streams end. One built after, as
// with a new token, is. The same note again changes nothing, and other
// callers of that hub, and the same agent ID of another hub, stay.
func TestRemoteAgentGone(t *testing.T) {
	a := testAuth(t)
	remote := func(origin, kind, id, name string) Principal { return remoteOf(t, a, origin, kind, id, name) }
	before := remote(hubA, "agent", botID, "claude")
	otherHub := remote(hubB, "agent", botID, "claude")
	owner := remote(hubA, "human", "", "alice")
	changed := a.Changed()
	if !a.RemoteAgentGone(hubA, botID, 1000) {
		t.Fatal("the first note is not new")
	}
	select {
	case <-changed:
	default:
		t.Fatal("Changed did not fire")
	}
	if _, ok := a.Current(before); ok {
		t.Fatal("the gone agent is still current")
	}
	for name, p := range map[string]Principal{"the same agent ID of another hub": otherHub, "the hub's owner": owner} {
		if _, ok := a.Current(p); !ok {
			t.Errorf("%s is not current", name)
		}
	}
	after := remote(hubA, "agent", botID, "claude")
	if _, ok := a.Current(after); !ok {
		t.Fatal("the agent with its new token is not current")
	}
	changed = a.Changed()
	if a.RemoteAgentGone(hubA, botID, 1000) || a.RemoteAgentGone(hubA, botID, 999) {
		t.Fatal("the same or an older note counted again")
	}
	select {
	case <-changed:
		t.Fatal("a repeated note fired Changed")
	default:
	}
	if _, ok := a.Current(after); !ok {
		t.Fatal("a repeated note ended the agent's new connections")
	}
	if !a.RemoteAgentGone(hubA, botID, 1001) {
		t.Fatal("a newer note is not new")
	}
	if _, ok := a.Current(after); ok {
		t.Fatal("the agent is current after a newer note")
	}
}

// A request the agent's hub sent after its note, with the agent's new
// token, can arrive before the note does. The note then does not end
// what that request got: its hub said it came after the note.
func TestRemoteAgentGoneLateNote(t *testing.T) {
	a := testAuth(t)
	old := remoteOf(t, a, hubA, "agent", botID, "claude")
	old.GoneSeq = 1000
	renewed := remoteOf(t, a, hubA, "agent", botID, "claude")
	renewed.GoneSeq = 2000
	if !a.RemoteAgentGone(hubA, botID, 2000) {
		t.Fatal("the note is not new")
	}
	if _, ok := a.Current(old); ok {
		t.Fatal("a request sent before the note is still current")
	}
	if _, ok := a.Current(renewed); !ok {
		t.Fatal("a request sent after the note ended when the note arrived late")
	}
}

// The notes are bounded per hub and overall. One hub's notes never make
// another hub's be forgotten, so a note of that hub sent again still
// counts as known.
func TestRemoteAgentGoneBounded(t *testing.T) {
	a := testAuth(t)
	if !a.RemoteAgentGone(hubA, botID, 5) {
		t.Fatal("the first note is not new")
	}
	for i := range maxRemoteGonePerHub + 10 {
		a.RemoteAgentGone(hubB, fmt.Sprintf("%032x", i), 1)
	}
	a.mu.RLock()
	nB := len(a.gone[hubB])
	a.mu.RUnlock()
	if nB != maxRemoteGonePerHub {
		t.Fatalf("%d notes of one hub kept", nB)
	}
	if a.RemoteAgentGone(hubA, botID, 5) {
		t.Fatal("another hub's notes made this hub's be forgotten")
	}

	for h := range maxRemoteGone/maxRemoteGonePerHub + 2 {
		hub := fmt.Sprintf("%032x", 1000+h)
		for i := range maxRemoteGonePerHub {
			a.RemoteAgentGone(hub, fmt.Sprintf("%032x", i), 1)
		}
	}
	a.mu.RLock()
	total := 0
	for _, agents := range a.gone {
		total += len(agents)
	}
	a.mu.RUnlock()
	if total != maxRemoteGone {
		t.Fatalf("%d notes kept", total)
	}
}
