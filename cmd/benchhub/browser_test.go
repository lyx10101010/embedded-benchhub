package main

import (
	"context"
	"testing"
	"time"
)

func TestOpenUnlessShown(t *testing.T) {
	run := func(seen chan struct{}, wait time.Duration) bool {
		opened := false
		openUnlessShown(context.Background(), seen, wait, func() { opened = true })
		return opened
	}
	if !run(make(chan struct{}), 0) {
		t.Fatal("the first start did not open the page")
	}
	if !run(make(chan struct{}), 20*time.Millisecond) {
		t.Fatal("no page showed up, but none was opened")
	}
	shown := make(chan struct{})
	close(shown)
	if run(shown, time.Minute) {
		t.Fatal("a second page was opened although one is open")
	}
	// A page that shows up while waiting counts too.
	late := make(chan struct{})
	go func() { time.Sleep(20 * time.Millisecond); close(late) }()
	if run(late, time.Minute) {
		t.Fatal("a second page was opened although one showed up in time")
	}
	// Stopping benchhub while it waits opens nothing.
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	opened := false
	openUnlessShown(ctx, make(chan struct{}), time.Minute, func() { opened = true })
	if opened {
		t.Fatal("a page was opened while stopping")
	}
}

// The page the launcher opens while setup is needed carries the setup
// code after "#", which never reaches the server or its logs, so the
// person at the bench never types it.
func TestLauncherURLCarriesSetupCode(t *testing.T) {
	if got := launchURL("http://localhost:7300/", "ABCD-EFGH-JKMN"); got != "http://localhost:7300/#setup=ABCD-EFGH-JKMN" {
		t.Fatalf("launch URL while setup is needed: %q", got)
	}
	if got := launchURL("http://localhost:7300/", ""); got != "http://localhost:7300/" {
		t.Fatalf("launch URL after setup: %q", got)
	}
}
