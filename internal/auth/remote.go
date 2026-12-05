package auth

import (
	"errors"
	"strings"
	"sync"
	"time"

	"github.com/lyx10101010/embedded-benchhub/internal/config"
	"github.com/lyx10101010/embedded-benchhub/internal/target"
)

// ErrBadClaim refuses a user that a request from another hub says it is
// for: a name no hub may speak for, an origin that is no hub name, or a
// kind that is neither human nor agent.
var ErrBadClaim = errors.New("this hub does not accept that user from another hub")

// Remote returns the principal of a user who signed in on the hub origin
// and arrived here over the mesh. name is a user name, or local@<origin>
// for the browser on that hub's bench machine; local and benchhub are
// never accepted. kind is "human" or "agent", as the other hub claims it,
// but a user of the same name on this hub decides the kind, so another
// hub cannot pass an agent off as a person. Admin and BLE are never set:
// they are rights on the hub that granted them.
func (a *Auth) Remote(name, kind, origin string) (Principal, error) {
	if config.CheckHubName(origin) != nil {
		return Principal{}, ErrBadClaim
	}
	if hub, ok := strings.CutPrefix(name, LocalName+"@"); ok {
		if hub != origin {
			return Principal{}, ErrBadClaim
		}
	} else if config.CheckUserName(name) != nil {
		return Principal{}, ErrBadClaim
	}
	k := target.Kind(kind)
	if k != target.KindHuman && k != target.KindAgent {
		return Principal{}, ErrBadClaim
	}
	a.mu.RLock()
	if u, ok := a.userLocked(name); ok {
		k = u.Kind
	}
	a.mu.RUnlock()
	return Principal{Actor: target.Actor{Kind: k, Name: name, Origin: origin, Claimed: target.Kind(kind)}}, nil
}

// LinkTurn waits for the turn of a link handshake from the address from
// that presents itself as hub, throttled like password logins: a failed
// handshake slows down the next ones from that address. Failures are not
// counted per hub name: anyone on the network could otherwise keep
// failing as hub and hold up that hub's real reconnects. hub is only
// logged. Call done with the outcome once the handshake is checked. When
// the turn is too far away it logs a warning and fails with a
// *TooManyAttemptsError.
func (a *Auth) LinkTurn(from, hub string) (done func(LinkResult), err error) {
	retry, ok := a.throttle.waitAddr(from)
	if !ok {
		a.logger().Warn("mesh link refused: too many failed handshakes from this address",
			"hub", logName(hub), "from", from, "via", "mesh", "retry_after", retry.Round(time.Second))
		return nil, &TooManyAttemptsError{RetryAfter: retry}
	}
	var once sync.Once
	return func(r LinkResult) {
		once.Do(func() {
			if r == LinkUncounted {
				a.throttle.skipAddr(from)
				return
			}
			a.throttle.recordAddr(from, r == LinkSucceeded)
		})
	}, nil
}

// LinkResult is how a link handshake ended, for the throttle of LinkTurn.
type LinkResult int

const (
	// LinkFailed slows down the next handshakes from the address.
	LinkFailed LinkResult = iota
	// LinkSucceeded forgets the address's failures.
	LinkSucceeded
	// LinkUncounted is neither: the handshake is left out, as if it had
	// not taken a turn. A hub that asks again to link while its request
	// waits for an admin is no guesser, but it must not reset the
	// failures of others at its address either.
	LinkUncounted
)
