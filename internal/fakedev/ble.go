package fakedev

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"sync"
	"time"

	"github.com/lyx10101010/embedded-benchhub/internal/drivers/ble"
)

// UUIDs of the simulated Bluetooth LE board: a battery level, and a serial
// port service whose RX characteristic is written and whose TX one
// notifies.
const (
	BLEBatteryService = "180f"
	BLEBatteryLevel   = "2a19"
	BLEUARTService    = "6e400001-b5a3-f393-e0a9-e50e24dcca9e"
	BLEUARTRX         = "6e400002-b5a3-f393-e0a9-e50e24dcca9e"
	BLEUARTTX         = "6e400003-b5a3-f393-e0a9-e50e24dcca9e"
	BLEDeviceName     = "2a00"
)

// Radio is a simulated Bluetooth adapter and the peripherals in its range.
// It implements ble.Adapter.
type Radio struct {
	mu    sync.Mutex
	peers []*Peripheral
}

// NewRadio returns an adapter that hears the given peripherals.
func NewRadio(peers ...*Peripheral) *Radio { return &Radio{peers: peers} }

// Scan returns what the advertising peripherals send. It does not wait
// for d: nothing new arrives in a simulation.
func (r *Radio) Scan(ctx context.Context, _ time.Duration) ([]ble.Advert, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	out := []ble.Advert{}
	for _, p := range r.peers {
		if adv, ok := p.advert(); ok {
			out = append(out, adv)
		}
	}
	return out, nil
}

// Connect connects to an advertising peripheral.
func (r *Radio) Connect(_ context.Context, address string) (ble.Conn, error) {
	addr, err := ble.Address(address)
	if err != nil {
		return nil, err
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	for _, p := range r.peers {
		if p.Address == addr {
			return p.accept()
		}
	}
	return nil, fmt.Errorf("connecting to %s: no answer; is the board advertising and in range?", addr)
}

// Peripheral is a simulated Bluetooth LE board. Text written to its UART RX
// characteristic comes back on TX as "echo: <text>".
type Peripheral struct {
	// Address and Name are what it advertises.
	Address string
	Name    string
	// RSSI is the signal strength it is heard with.
	RSSI int

	mu      sync.Mutex
	silent  bool
	stalled bool
	conn    *bleConn
	level   byte
	writes  []string
}

// NewPeripheral returns an advertising board.
func NewPeripheral(name, address string) *Peripheral {
	return &Peripheral{Name: name, Address: address, RSSI: -48, level: 100}
}

// SetAdvertising turns the board's advertising on or off. A board that
// does not advertise cannot be connected to.
func (p *Peripheral) SetAdvertising(on bool) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.silent = !on
}

func (p *Peripheral) advert() (ble.Advert, bool) {
	p.mu.Lock()
	defer p.mu.Unlock()
	// A connected peripheral stops advertising, as most boards do.
	if p.silent || p.conn != nil {
		return ble.Advert{}, false
	}
	return ble.Advert{Address: p.Address, Name: p.Name, RSSI: p.RSSI, Services: []string{BLEUARTService},
		ManufacturerData: []ble.Data{{ID: "0xffff", Hex: "0102"}}}, true
}

func (p *Peripheral) accept() (ble.Conn, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.silent || p.conn != nil {
		return nil, fmt.Errorf("connecting to %s: no answer; is the board advertising and in range?", p.Address)
	}
	p.conn = &bleConn{p: p, done: make(chan struct{}), subs: map[string]func([]byte){}}
	return p.conn, nil
}

// Connected says whether a central is connected.
func (p *Peripheral) Connected() bool {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.conn != nil
}

// Drop ends the connection from the board's side, as a reset does.
func (p *Peripheral) Drop() {
	p.mu.Lock()
	c := p.conn
	p.mu.Unlock()
	if c != nil {
		c.end()
	}
}

// SetStalled makes the board stop answering, as one halted under a
// debugger: operations wait until their context ends.
func (p *Peripheral) SetStalled(on bool) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.stalled = on
}

// stall waits while the board does not answer.
func (c *bleConn) stall(ctx context.Context) error {
	for {
		c.p.mu.Lock()
		stalled := c.p.stalled
		c.p.mu.Unlock()
		if !stalled {
			return nil
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(10 * time.Millisecond):
		}
	}
}

// DropLate ends the connection from the board's side the way Windows
// reports a reset: operations on it fail at once, and word that it ended
// comes d later.
func (p *Peripheral) DropLate(d time.Duration) {
	p.mu.Lock()
	c := p.conn
	p.mu.Unlock()
	if c == nil {
		return
	}
	c.mu.Lock()
	c.lost = true
	c.mu.Unlock()
	time.AfterFunc(d, c.end)
}

// Notify sends a notification for a characteristic; it reports whether
// the central had subscribed.
func (p *Peripheral) Notify(characteristic string, value []byte) bool {
	p.mu.Lock()
	c := p.conn
	p.mu.Unlock()
	if c == nil {
		return false
	}
	c.mu.Lock()
	got := c.subs[characteristic]
	c.mu.Unlock()
	if got == nil {
		return false
	}
	got(bytes.Clone(value))
	return true
}

// SetBattery changes the battery level and notifies it.
func (p *Peripheral) SetBattery(percent byte) {
	p.mu.Lock()
	p.level = percent
	p.mu.Unlock()
	p.Notify(BLEBatteryLevel, []byte{percent})
}

// Writes returns what was written to the board, as "uuid=text".
func (p *Peripheral) Writes() []string {
	p.mu.Lock()
	defer p.mu.Unlock()
	return append([]string(nil), p.writes...)
}

// bleConn is the central's side of a connection to a Peripheral.
type bleConn struct {
	p    *Peripheral
	done chan struct{}
	once sync.Once

	mu   sync.Mutex
	subs map[string]func([]byte)
	lost bool // the board is gone, but the end is not reported yet
}

func (c *bleConn) end() {
	c.once.Do(func() {
		c.p.mu.Lock()
		if c.p.conn == c {
			c.p.conn = nil
		}
		c.p.mu.Unlock()
		close(c.done)
	})
}

func (c *bleConn) Services() []ble.Service {
	return []ble.Service{
		{UUID: "1800", Characteristics: []ble.Characteristic{{UUID: BLEDeviceName, Properties: []string{ble.PropRead}}}},
		{UUID: BLEBatteryService, Characteristics: []ble.Characteristic{{UUID: BLEBatteryLevel, Properties: []string{ble.PropRead, ble.PropNotify}}}},
		{UUID: BLEUARTService, Characteristics: []ble.Characteristic{
			{UUID: BLEUARTRX, Properties: []string{ble.PropWrite, ble.PropWriteNoResponse}},
			{UUID: BLEUARTTX, Properties: []string{ble.PropNotify}},
		}},
	}
}

func (c *bleConn) find(service, characteristic, need string) (string, error) {
	select {
	case <-c.done:
		return "", errors.New("the Bluetooth connection has ended")
	default:
	}
	c.mu.Lock()
	lost := c.lost
	c.mu.Unlock()
	if lost {
		return "", &ble.DeviceError{Err: errors.New("async operation failed with status 3: the operation was cancelled")}
	}
	svcs := c.Services()
	si, ci, err := ble.Find(svcs, service, characteristic)
	if err != nil {
		return "", err
	}
	ch := svcs[si].Characteristics[ci]
	if !ch.Allows(need) {
		return "", fmt.Errorf("characteristic %s does not allow %s (it allows: %v)", ch.UUID, need, ch.Properties)
	}
	return ch.UUID, nil
}

func (c *bleConn) Read(ctx context.Context, service, characteristic string) ([]byte, error) {
	if err := c.stall(ctx); err != nil {
		return nil, err
	}
	u, err := c.find(service, characteristic, ble.PropRead)
	if err != nil {
		return nil, err
	}
	c.p.mu.Lock()
	defer c.p.mu.Unlock()
	if u == BLEDeviceName {
		return []byte(c.p.Name), nil
	}
	return []byte{c.p.level}, nil
}

func (c *bleConn) Write(ctx context.Context, service, characteristic string, data []byte, noResponse bool) error {
	if err := c.stall(ctx); err != nil {
		return err
	}
	need := ble.PropWrite
	if noResponse {
		need = ble.PropWriteNoResponse
	}
	u, err := c.find(service, characteristic, need)
	if err != nil {
		return err
	}
	c.p.mu.Lock()
	c.p.writes = append(c.p.writes, u+"="+string(data))
	c.p.mu.Unlock()
	// The board answers on its own time, not inside the write.
	go func() {
		time.Sleep(10 * time.Millisecond)
		c.p.Notify(BLEUARTTX, append([]byte("echo: "), data...))
	}()
	return nil
}

func (c *bleConn) Subscribe(ctx context.Context, service, characteristic string, got func([]byte)) error {
	if err := c.stall(ctx); err != nil {
		return err
	}
	u, err := c.find(service, characteristic, ble.PropNotify)
	if err != nil {
		return err
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if got == nil {
		delete(c.subs, u)
	} else {
		c.subs[u] = got
	}
	return nil
}

func (c *bleConn) Done() <-chan struct{} { return c.done }

func (c *bleConn) Close() error {
	c.end()
	return nil
}
