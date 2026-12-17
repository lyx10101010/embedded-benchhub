package api

import (
	"fmt"
	"net/http"
	"testing"

	"github.com/lyx10101010/embedded-benchhub/internal/stream"
	"github.com/lyx10101010/embedded-benchhub/internal/target"
)

// A device that takes no input is a code an agent can act on, not a 400.
func TestADeviceThatTakesNoInputHasItsOwnCode(t *testing.T) {
	err := fmt.Errorf("write: %w: it took nothing for 5s", stream.ErrNotTakingInput)
	status, body := Classify(err)
	if status != http.StatusGatewayTimeout || body.Code != "not_taking_input" {
		t.Fatalf("got %d %+v", status, body)
	}
}

// A serial tool that ran and failed is not the caller's mistake: its own
// output says what went wrong.
func TestAFailedSerialToolHasItsOwnCode(t *testing.T) {
	err := &target.ToolFailedError{Err: fmt.Errorf("espefuse failed (exit status 2): A fatal error occurred")}
	status, body := Classify(err)
	if status != http.StatusBadGateway || body.Code != "tool_failed" {
		t.Fatalf("got %d %+v", status, body)
	}
}
