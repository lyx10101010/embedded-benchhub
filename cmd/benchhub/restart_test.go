package main

import (
	"errors"
	"testing"
)

// After an update benchhub restarts even when stopping failed, as when a
// page's request did not end in time on a bench nobody was at.
func TestRestartAfterAFailedStop(t *testing.T) {
	again := &restartError{exe: "benchhub.exe", reconnect: []string{"pico2w"}}
	var re *restartError
	if err := afterServe(errors.New("context deadline exceeded"), again); !errors.As(err, &re) || re != again {
		t.Fatalf("after a failed stop with an update: %v", err)
	}
	if err := afterServe(nil, again); !errors.As(err, &re) {
		t.Fatalf("after a clean stop with an update: %v", err)
	}
	failed := errors.New("port in use")
	if err := afterServe(failed, nil); err != failed {
		t.Fatalf("a failure without an update: %v", err)
	}
	if err := afterServe(nil, nil); err != nil {
		t.Fatalf("a clean stop: %v", err)
	}
}
