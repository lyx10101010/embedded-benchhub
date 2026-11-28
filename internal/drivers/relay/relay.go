// Package relay drives USB relay boards, which switch a board's power
// supply. A Board is the hardware; a Switch is one relay of it wired into
// a supply line.
package relay

import (
	"fmt"
	"sync"
)

// Board is a relay board with numbered relays, starting at 1.
type Board interface {
	// Set energises or releases a relay.
	Set(channel int, energized bool) error
	// Get reads a relay back. ok is false for boards that cannot tell.
	Get(channel int) (energized, ok bool, err error)
	// String names the board for people, for example "COM7".
	String() string
}

// Power states of a Switch.
const (
	On      = "on"
	Off     = "off"
	Unknown = "unknown"
)

// Switch is one relay seen as a power switch.
type Switch struct {
	Board   Board
	Channel int
	// NormallyClosed says the supply runs through the relay's
	// normally-closed contact: the board has power while the relay is
	// released, so it stays on when benchhub is not running.
	NormallyClosed bool

	mu      sync.Mutex
	state   string
	lastErr string
}

// Set turns the power on or off.
func (s *Switch) Set(on bool) error {
	err := s.Board.Set(s.Channel, on != s.NormallyClosed)
	s.mu.Lock()
	defer s.mu.Unlock()
	if err != nil {
		// The command may or may not have reached the relay.
		s.state = Unknown
		s.lastErr = err.Error()
		return err
	}
	s.lastErr = ""
	s.state = Off
	if on {
		s.state = On
	}
	return nil
}

// State returns on, off or unknown. A board that can be read is asked;
// otherwise it is what Set did last, and unknown before the first Set.
func (s *Switch) State() (string, error) {
	energized, ok, err := s.Board.Get(s.Channel)
	if err != nil {
		return Unknown, err
	}
	if ok {
		if energized != s.NormallyClosed {
			return On, nil
		}
		return Off, nil
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.state == "" {
		return Unknown, nil
	}
	return s.state, nil
}

// LastError is the error of the last Set, or empty when it worked.
func (s *Switch) LastError() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.lastErr
}

// Where names the relay for people, for example "COM7, relay 1".
func (s *Switch) Where() string {
	return fmt.Sprintf("%s, relay %d", s.Board, s.Channel)
}
