package auth

import (
	"errors"
	"sync"
	"time"

	"github.com/lyx10101010/embedded-benchhub/internal/config"
	"github.com/lyx10101010/embedded-benchhub/internal/target"
)

// ErrBadClaim refuses who a request from another hub says it is for: an
// origin that is no hub ID or name, a kind that is neither human nor
// agent, or an owner's or agent's name or agent ID that no hub could
// have.
var ErrBadClaim = errors.New("this hub does not accept that caller from another hub")

// Remote returns the principal of the owner (kind "human") or an agent
// (kind "agent", with its ID) of the hub originID, called origin, that
// arrived here over the mesh. Which hub a request comes from is what
// the links' handshakes prove; the rest is as that hub says. Nothing of
// another hub is ever this hub's owner: OriginID is always set.
func (a *Auth) Remote(kind, agentID, name, originID, origin string) (Principal, error) {
	if id, err := config.ParseHubID(originID); err != nil || id != originID {
		return Principal{}, ErrBadClaim
	}
	if config.CheckHubName(origin) != nil {
		return Principal{}, ErrBadClaim
	}
	act := target.Actor{Kind: target.Kind(kind), Name: name, OriginID: originID, Origin: origin}
	switch act.Kind {
	case target.KindHuman:
		if agentID != "" || name == "" || config.CheckOwnerName(name) != nil {
			return Principal{}, ErrBadClaim
		}
	case target.KindAgent:
		if config.CheckAgentID(agentID) != nil || config.CheckAgentName(name) != nil {
			return Principal{}, ErrBadClaim
		}
		act.ID = agentID
	default:
		return Principal{}, ErrBadClaim
	}
	// The epoch of a remote principal is the count of gone agents when
	// it was built: one built before its agent is gone is not current.
	a.mu.RLock()
	defer a.mu.RUnlock()
	return Principal{Actor: act, epoch: a.goneSeq}, nil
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
