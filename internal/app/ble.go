package app

import (
	"context"
	"fmt"
	"strings"
	"time"

	"github.com/lyx10101010/embedded-benchhub/internal/config"
	"github.com/lyx10101010/embedded-benchhub/internal/drivers/ble"
	"github.com/lyx10101010/embedded-benchhub/internal/target"
)

// BLEAdapter returns the bench's Bluetooth adapter; tests replace it.
var BLEAdapter = ble.System

// findScan is how long a board is looked for before connecting to it.
const findScan = 4 * time.Second

// blePeer is a device's Bluetooth LE side, found by address or by the name
// it advertises.
type blePeer struct {
	cfg config.BLE
}

func (p blePeer) Where() string {
	switch {
	case p.cfg.Name != "" && p.cfg.Address != "":
		return fmt.Sprintf("%s (%s)", p.cfg.Name, p.cfg.Address)
	case p.cfg.Address != "":
		return p.cfg.Address
	default:
		return p.cfg.Name
	}
}

// matches says whether an advertisement is this device's.
func (p blePeer) matches(adv ble.Advert) bool {
	if p.cfg.Address != "" {
		return strings.EqualFold(adv.Address, p.cfg.Address)
	}
	return adv.Name == p.cfg.Name
}

func (p blePeer) Connect(ctx context.Context) (target.BLEConn, error) {
	adapter := BLEAdapter()
	if p.cfg.Address != "" {
		c, err := adapter.Connect(ctx, p.cfg.Address)
		if err == nil {
			return bleConn{c}, nil
		}
		// Some systems only connect to a device they have just heard.
		if _, serr := p.find(ctx, adapter); serr != nil {
			return nil, fmt.Errorf("%w; and %v", err, serr)
		}
		if c, err = adapter.Connect(ctx, p.cfg.Address); err != nil {
			return nil, err
		}
		return bleConn{c}, nil
	}
	adv, err := p.find(ctx, adapter)
	if err != nil {
		return nil, err
	}
	c, err := adapter.Connect(ctx, adv.Address)
	if err != nil {
		return nil, err
	}
	return bleConn{c}, nil
}

// find scans for the device and returns its advertisement. A scan returns
// the strongest first, so of two boards with one name the nearer is taken.
func (p blePeer) find(ctx context.Context, adapter ble.Adapter) (ble.Advert, error) {
	found, err := adapter.Scan(ctx, findScan)
	if err != nil {
		return ble.Advert{}, err
	}
	for _, adv := range found {
		if p.matches(adv) {
			return adv, nil
		}
	}
	return ble.Advert{}, fmt.Errorf("%s was not heard in a %s scan of %d advertising devices; is the board advertising and in range?", p.Where(), findScan, len(found))
}

// bleConn adapts a driver connection to target.BLEConn.
type bleConn struct{ ble.Conn }

func (c bleConn) Services() []target.BLEService {
	in := c.Conn.Services()
	out := make([]target.BLEService, 0, len(in))
	for _, s := range in {
		ts := target.BLEService{UUID: s.UUID, Characteristics: []target.BLECharacteristic{}}
		for _, ch := range s.Characteristics {
			ts.Characteristics = append(ts.Characteristics, target.BLECharacteristic{UUID: ch.UUID, Properties: ch.Properties})
		}
		out = append(out, ts)
	}
	return out
}

// BLEAdvert is a scan result, with the device it belongs to when it is
// one of the bench's own.
type BLEAdvert struct {
	ble.Advert
	// Target is the bench device this advertisement is set up for; only
	// such a device can be connected to.
	Target string `json:"target,omitempty"`
}

// bleScan listens for d and returns what advertises nearby, strongest
// first. name keeps the devices whose name contains it; device keeps the
// advertisement of that bench device.
func (a *App) bleScan(ctx context.Context, d time.Duration, name, device string) (any, error) {
	found, err := BLEAdapter().Scan(ctx, d)
	if err != nil {
		return nil, err
	}
	a.mu.Lock()
	targets := append([]config.Target(nil), a.cfg.Targets...)
	a.mu.Unlock()
	out := make([]BLEAdvert, 0, len(found))
	for _, adv := range found {
		item := BLEAdvert{Advert: adv}
		for _, tc := range targets {
			if tc.BLE != nil && (blePeer{cfg: *tc.BLE}).matches(adv) {
				item.Target = tc.Name
				break
			}
		}
		if device != "" && item.Target != device {
			continue
		}
		if name != "" && !strings.Contains(strings.ToLower(adv.Name), strings.ToLower(name)) {
			continue
		}
		out = append(out, item)
	}
	return out, nil
}
