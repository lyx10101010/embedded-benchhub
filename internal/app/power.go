package app

import (
	"context"
	"fmt"
	"strings"

	"github.com/lyx10101010/embedded-benchhub/internal/config"
	"github.com/lyx10101010/embedded-benchhub/internal/drivers/relay"
	"github.com/lyx10101010/embedded-benchhub/internal/target"
)

func newRelayBoard(pc config.Power) relay.Board {
	if pc.Driver == config.PowerHID {
		return &relay.HID{Serial: pc.Serial}
	}
	return &relay.LCUS{Port: pc.Port}
}

// relaySwitch returns the switch for pc. Devices that name the same relay
// share one switch: two profiles of one board (say, its serial console and
// its SSH shell) then agree on whether the power is on, and the state of a
// relay that cannot be read back survives an edit of the device.
func (a *App) relaySwitch(pc config.Power) *relay.Switch {
	if pc.Channel == 0 {
		pc.Channel = 1
	}
	key := fmt.Sprintf("%s|%s|%s|%d|%s", pc.Driver, normalizePort(pc.Port), strings.ToLower(pc.Serial), pc.Channel, pc.Contact)
	a.mu.Lock()
	defer a.mu.Unlock()
	if sw := a.switches[key]; sw != nil {
		return sw
	}
	sw := &relay.Switch{Board: newRelayBoard(pc), Channel: pc.Channel, NormallyClosed: pc.Contact != config.ContactNO}
	a.switches[key] = sw
	return sw
}

// relayPower adapts a relay switch to target.Power.
type relayPower struct {
	sw     *relay.Switch
	driver string
}

func (r relayPower) Status() target.PowerStatus {
	st := target.PowerStatus{Driver: r.driver, Where: r.sw.Where(), LastError: r.sw.LastError()}
	state, err := r.sw.State()
	st.State = state
	if err != nil && st.LastError == "" {
		st.LastError = err.Error()
	}
	return st
}

func (r relayPower) Set(_ context.Context, on bool) error { return r.sw.Set(on) }
