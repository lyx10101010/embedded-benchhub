package auth

import (
	"testing"
	"time"
)

// An agent of another hub that its hub says is gone is no longer current
// in any principal built before: its streams end. One built after, as
// with a new token, is. The same note again changes nothing, and other
// callers of that hub, and the same agent ID of another hub, stay.
func TestRemoteAgentGone(t *testing.T) {
	a := testAuth(t)
	remote := func(origin, kind, id, name string) Principal {
		t.Helper()
		p, err := a.Remote(kind, id, name, origin, "lab-x")
		if err != nil {
			t.Fatal(err)
		}
		return p
	}
	before := remote(hubA, "agent", botID, "claude")
	otherHub := remote(hubB, "agent", botID, "claude")
	owner := remote(hubA, "human", "", "alice")
	changed := a.Changed()
	at := time.Unix(1000, 0)
	if !a.RemoteAgentGone(hubA, botID, at) {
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
	if a.RemoteAgentGone(hubA, botID, at) || a.RemoteAgentGone(hubA, botID, at.Add(-time.Second)) {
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
	if !a.RemoteAgentGone(hubA, botID, at.Add(time.Second)) {
		t.Fatal("a newer note is not new")
	}
	if _, ok := a.Current(after); ok {
		t.Fatal("the agent is current after a newer note")
	}
}

// The notes are bounded: past maxRemoteGone, the first noted goes.
func TestRemoteAgentGoneBounded(t *testing.T) {
	a := testAuth(t)
	for i := range maxRemoteGone + 10 {
		a.RemoteAgentGone(hubA, string(rune('a'+i%26))+string(rune(i)), time.Unix(1, 0))
	}
	a.mu.RLock()
	n := len(a.gone)
	a.mu.RUnlock()
	if n != maxRemoteGone {
		t.Fatalf("%d notes kept", n)
	}
}
