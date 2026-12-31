// Package bluetooth shares the bench PC's Bluetooth LE adapter between
// people and agents. Any device in range can be scanned for and connected
// to; a connection belongs to whoever opened it, as control of a console
// belongs to whoever holds it.
//
// The package knows nothing about HTTP or MCP, like internal/target.
package bluetooth

import (
	"context"
	"encoding/hex"
	"errors"
	"fmt"
	"sort"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"github.com/lyx10101010/embedded-benchhub/internal/drivers/ble"
	"github.com/lyx10101010/embedded-benchhub/internal/target"
)

// Limits.
const (
	// MaxConnections is how many devices may be connected at once.
	MaxConnections = 4
	// IdleClose is how long a connection may go unused by its owner before
	// it is closed: an agent that forgets to disconnect does not keep the
	// device from everyone else.
	IdleClose = 10 * time.Minute
	// MaxNotifications is how many received notifications a connection
	// keeps.
	MaxNotifications = 1000
	// MaxWrite is the longest value one write may carry: the longest
	// attribute value Bluetooth allows.
	MaxWrite = 512
	// MaxScan is the longest scan a caller may ask for.
	MaxScan = ble.MaxScan
	// findScan is how long a device is listened for before connecting to
	// it again, for systems that only connect to what they just heard.
	findScan = 4 * time.Second
	// keepEnded is how many ended connections are remembered, with their
	// notifications and why they ended.
	keepEnded = 16
)

// Characteristic is one characteristic of a service.
type Characteristic struct {
	UUID string `json:"uuid"`
	// Properties are what the device allows: read, write,
	// write_without_response, notify, indicate. Empty when the bench's
	// system does not tell.
	Properties []string `json:"properties,omitempty"`
}

// Service is one GATT service of a device.
type Service struct {
	UUID            string           `json:"uuid"`
	Characteristics []Characteristic `json:"characteristics"`
}

// Connection is a snapshot of a connection to one device.
type Connection struct {
	Address string `json:"address"`
	// Name is what the device advertised in the last scan, when known.
	Name      string       `json:"name,omitempty"`
	Connected bool         `json:"connected"`
	Owner     target.Actor `json:"owner"`
	Since     time.Time    `json:"since"`
	// LastUsed is the owner's last call; IdleClose after it the connection
	// is closed.
	LastUsed time.Time `json:"last_used"`
	// Subscribed lists the characteristics whose notifications are on.
	Subscribed []string `json:"subscribed,omitempty"`
	// Next is the since value that returns only notifications received
	// from now on.
	Next int64 `json:"next"`
	// Ended says why a connection that is no longer open ended.
	Ended string `json:"ended,omitempty"`
	// Services are the device's services; only Status fills them in.
	Services []Service `json:"services,omitempty"`
}

// Notification is one notification a device sent.
type Notification struct {
	Seq            int64     `json:"seq"`
	Time           time.Time `json:"time"`
	Characteristic string    `json:"characteristic"`
	Hex            string    `json:"hex"`
	// Text is the value as text, when it is printable.
	Text string `json:"text,omitempty"`
}

// Notifications is a page of received notifications.
type Notifications struct {
	Items []Notification `json:"items"`
	// Next is the since value for the following call.
	Next int64 `json:"next"`
	// Lost counts notifications asked for but already dropped: the device
	// sent more than MaxNotifications since.
	Lost int64 `json:"lost,omitempty"`
}

// Errors.
var (
	// ErrNotConnected means no connection to the device is open.
	ErrNotConnected = errors.New("no Bluetooth connection to this device is open")
	// ErrTooMany means MaxConnections devices are connected already.
	ErrTooMany = fmt.Errorf("%d Bluetooth devices are connected already; disconnect one first", MaxConnections)
	// ErrUnsupported means the bench's system has no Bluetooth support.
	ErrUnsupported = ble.ErrUnsupported
	errClosed      = errors.New("benchhub is stopping")
)

// NotConnectedError is ErrNotConnected for one device, with why its last
// connection ended.
type NotConnectedError struct {
	Address string
	Why     string
}

func (e *NotConnectedError) Error() string {
	s := fmt.Sprintf("no Bluetooth connection to %s is open", e.Address)
	if e.Why != "" {
		s += " (" + e.Why + ")"
	}
	return s + "; call ble_connect first"
}

// Unwrap makes errors.Is(err, ErrNotConnected) true.
func (e *NotConnectedError) Unwrap() error { return ErrNotConnected }

// InUseError means someone else opened the connection.
type InUseError struct {
	Address string
	Owner   target.Actor
}

func (e *InUseError) Error() string {
	return fmt.Sprintf("%s is connected by %s; only they may write, subscribe or disconnect (a person may disconnect it)", e.Address, e.Owner)
}

// Hub is the bench's Bluetooth LE adapter in the central role.
type Hub struct {
	adapter ble.Adapter
	events  *target.EventLog
	now     func() time.Time
	stop    chan struct{}

	mu         sync.Mutex
	links      map[string]*link    // by address, open and recently ended
	heard      map[string]string   // address → name from the last scans
	connecting map[string]*dialing // by address
	closed     bool
	// opWait is how long a read, write or subscription waits for the
	// device to answer.
	opWait time.Duration
}

// dialing is a connection being made: whose it will be, and why it must
// be closed as soon as it is made, when its owner went away meanwhile
// (CloseOwnedBy).
type dialing struct {
	owner target.Actor
	gone  string
}

// link is the state of one device.
type link struct {
	address string
	owner   target.Actor
	since   time.Time
	used    time.Time
	conn    ble.Conn // nil once ended
	ended   string
	endedAt time.Time
	subs    map[string]bool
	log     []Notification
	next    int64         // sequence number of the next notification
	wake    chan struct{} // closed and replaced when a notification arrives
}

// New returns a hub for adapter. Close it to end its connections.
func New(adapter ble.Adapter) *Hub {
	h := &Hub{
		adapter:    adapter,
		events:     target.NewEventLog(1000),
		now:        time.Now,
		stop:       make(chan struct{}),
		links:      map[string]*link{},
		heard:      map[string]string{},
		connecting: map[string]*dialing{},
		opWait:     OpWait,
	}
	go h.closeIdleLoop()
	return h
}

// Events is the activity log: scans, connections, writes, subscriptions
// and how connections ended. People see it on the Bluetooth page.
func (h *Hub) Events() *target.EventLog { return h.events }

func (h *Hub) event(a *target.Actor, format string, args ...any) {
	h.events.Add(target.Event{Kind: "ble", Actor: a, Detail: fmt.Sprintf(format, args...)})
}

// Close ends every connection.
func (h *Hub) Close() {
	h.mu.Lock()
	if h.closed {
		h.mu.Unlock()
		return
	}
	h.closed = true
	close(h.stop)
	var conns []ble.Conn
	for _, l := range h.links {
		if l.conn != nil {
			conns = append(conns, l.conn)
			h.endLocked(l, "benchhub stopped")
		}
	}
	h.mu.Unlock()
	for _, c := range conns {
		_ = c.Close()
	}
}

// Scan listens for d and returns what advertises nearby, strongest first.
// name keeps the devices whose name contains it, ignoring case; service
// keeps those that advertise that service UUID.
func (h *Hub) Scan(ctx context.Context, a target.Actor, d time.Duration, name, service string) ([]ble.Advert, error) {
	if service != "" {
		var err error
		if service, err = ble.UUID(service); err != nil {
			return nil, err
		}
	}
	if d <= 0 {
		d = ble.DefaultScan
	}
	if d > MaxScan {
		d = MaxScan
	}
	found, err := h.adapter.Scan(ctx, d)
	if err != nil {
		return nil, err
	}
	h.mu.Lock()
	for _, adv := range found {
		if adv.Name != "" {
			h.heard[adv.Address] = adv.Name
		}
	}
	h.mu.Unlock()
	out := make([]ble.Advert, 0, len(found))
	for _, adv := range found {
		if name != "" && !strings.Contains(strings.ToLower(adv.Name), strings.ToLower(name)) {
			continue
		}
		if service != "" && !advertises(adv, service) {
			continue
		}
		out = append(out, adv)
	}
	h.event(&a, "scanned for %s: heard %d devices", d, len(found))
	return out, nil
}

func advertises(adv ble.Advert, service string) bool {
	for _, s := range adv.Services {
		if u, err := ble.UUID(s); err == nil && u == service {
			return true
		}
	}
	return false
}

// Connect connects to the device at address and returns its services. The
// connection is a's. When a already has it open, its services are
// returned again.
func (h *Hub) Connect(ctx context.Context, a target.Actor, address string) ([]Service, error) {
	addr, err := ble.Address(address)
	if err != nil {
		return nil, err
	}
	h.noticeEnd(addr)
	h.mu.Lock()
	if h.closed {
		h.mu.Unlock()
		return nil, errClosed
	}
	if l := h.links[addr]; l != nil && l.conn != nil {
		defer h.mu.Unlock()
		if !l.owner.Same(a) {
			return nil, &InUseError{Address: addr, Owner: l.owner}
		}
		l.used = h.now()
		return services(l.conn), nil
	}
	if h.connecting[addr] != nil {
		h.mu.Unlock()
		return nil, fmt.Errorf("someone is connecting to %s right now; try again in a moment", addr)
	}
	if h.openLocked()+len(h.connecting) >= MaxConnections {
		h.mu.Unlock()
		return nil, ErrTooMany
	}
	d := &dialing{owner: a}
	h.connecting[addr] = d
	h.mu.Unlock()

	c, err := h.dial(ctx, addr)

	h.mu.Lock()
	delete(h.connecting, addr)
	if err == nil && h.closed {
		h.mu.Unlock()
		_ = c.Close()
		return nil, errClosed
	}
	if err == nil && d.gone != "" {
		// Nobody could use or close it under a's name.
		h.mu.Unlock()
		_ = c.Close()
		h.event(nil, "closed the new connection of %s to %s: %s", a, h.label(addr), d.gone)
		return nil, fmt.Errorf("the connection to %s was closed as soon as it was made: %s", addr, d.gone)
	}
	if err != nil {
		h.mu.Unlock()
		h.event(&a, "connecting to %s failed: %v", h.label(addr), err)
		return nil, err
	}
	now := h.now()
	l := h.links[addr]
	if l == nil {
		l = &link{address: addr, wake: make(chan struct{})}
		h.links[addr] = l
	}
	l.owner, l.since, l.used, l.conn, l.ended = a, now, now, c, ""
	l.subs = map[string]bool{}
	h.mu.Unlock()
	h.event(&a, "connected to %s", h.label(addr))
	go h.watch(l, c)
	return services(c), nil
}

// dial connects, scanning first when the system did not know the device:
// some only connect to a device they have just heard.
func (h *Hub) dial(ctx context.Context, addr string) (ble.Conn, error) {
	c, err := h.adapter.Connect(ctx, addr)
	if err == nil || errors.Is(err, ble.ErrUnsupported) || ctx.Err() != nil {
		return c, err
	}
	found, serr := h.adapter.Scan(ctx, findScan)
	if serr != nil {
		return nil, fmt.Errorf("%w; and %v", err, serr)
	}
	for _, adv := range found {
		if adv.Address == addr {
			return h.adapter.Connect(ctx, addr)
		}
	}
	return nil, fmt.Errorf("%v; %s was not heard in a %s scan of %d advertising devices: is it advertising and in range?", err, addr, findScan, len(found))
}

// deviceEnded is why a connection ended that nobody here closed.
const deviceEnded = "the device ended the connection"

// watch notices the device ending the connection.
func (h *Hub) watch(l *link, c ble.Conn) {
	<-c.Done()
	h.lost(l, c)
}

// noticeEnd ends the connection to addr when the device has ended it and
// watch has not run yet. A caller who learned of the end may connect again
// at once, and must not get the connection that is gone.
func (h *Hub) noticeEnd(addr string) {
	h.mu.Lock()
	l := h.links[addr]
	if l == nil || l.conn == nil {
		h.mu.Unlock()
		return
	}
	c := l.conn
	h.mu.Unlock()
	select {
	case <-c.Done():
		h.lost(l, c)
	default:
	}
}

// lost records that the device ended connection c of l. The first to
// notice does it; for the others there is nothing left to do.
func (h *Hub) lost(l *link, c ble.Conn) {
	h.mu.Lock()
	ours := l.conn == c
	if ours {
		h.endLocked(l, deviceEnded)
	}
	h.mu.Unlock()
	if ours {
		// Give back what the adapter still holds for it.
		_ = c.Close()
		h.event(nil, "%s ended the connection", h.label(l.address))
	}
}

// endLocked marks l ended and forgets the oldest ended links.
func (h *Hub) endLocked(l *link, why string) {
	l.conn, l.ended, l.endedAt = nil, why, h.now()
	l.subs = map[string]bool{}
	var ended []*link
	for _, x := range h.links {
		if x.conn == nil {
			ended = append(ended, x)
		}
	}
	if len(ended) <= keepEnded {
		return
	}
	sort.Slice(ended, func(i, j int) bool { return ended[i].endedAt.Before(ended[j].endedAt) })
	for _, x := range ended[:len(ended)-keepEnded] {
		delete(h.links, x.address)
	}
}

func (h *Hub) openLocked() int {
	n := 0
	for _, l := range h.links {
		if l.conn != nil {
			n++
		}
	}
	return n
}

// label names a device for the activity log: its address, and its name
// when a scan heard one.
func (h *Hub) label(addr string) string {
	h.mu.Lock()
	name := h.heard[addr]
	h.mu.Unlock()
	if name == "" {
		return addr
	}
	return fmt.Sprintf("%s (%s)", name, addr)
}

// Disconnect closes the connection to address. Its owner and people may.
func (h *Hub) Disconnect(a target.Actor, address string) error {
	addr, err := ble.Address(address)
	if err != nil {
		return err
	}
	h.mu.Lock()
	l := h.links[addr]
	if l == nil || l.conn == nil {
		h.mu.Unlock()
		return nil
	}
	if !l.owner.Same(a) && a.Kind != target.KindHuman {
		h.mu.Unlock()
		return &InUseError{Address: addr, Owner: l.owner}
	}
	c := l.conn
	why := "disconnected by " + a.String()
	h.endLocked(l, why)
	h.mu.Unlock()
	err = c.Close()
	h.event(&a, "disconnected from %s", h.label(addr))
	return err
}

// CloseOwnedBy closes the connections that a holds, because a is gone:
// an agent that was removed, and nobody could use the connections as it
// any more. why ends the log line. A connection a is still
// making is closed as soon as it is made.
func (h *Hub) CloseOwnedBy(a target.Actor, why string) {
	type owned struct {
		addr string
		conn ble.Conn
	}
	var gone []owned
	h.mu.Lock()
	for _, l := range h.links {
		if l.conn != nil && l.owner.Same(a) {
			gone = append(gone, owned{l.address, l.conn})
			h.endLocked(l, why)
		}
	}
	for _, d := range h.connecting {
		if d.owner.Same(a) {
			d.gone = why
		}
	}
	h.mu.Unlock()
	for _, c := range gone {
		_ = c.conn.Close()
		h.event(nil, "closed the connection of %s to %s: %s", a, h.label(c.addr), why)
	}
}

// Connections lists the open connections.
func (h *Hub) Connections() []Connection {
	h.mu.Lock()
	defer h.mu.Unlock()
	out := []Connection{}
	for _, l := range h.links {
		if l.conn != nil {
			out = append(out, h.snapshotLocked(l))
		}
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Since.Before(out[j].Since) })
	return out
}

func (h *Hub) snapshotLocked(l *link) Connection {
	c := Connection{Address: l.address, Name: h.heard[l.address], Connected: l.conn != nil, Owner: l.owner,
		Since: l.since, LastUsed: l.used, Next: l.next, Ended: l.ended}
	for s := range l.subs {
		c.Subscribed = append(c.Subscribed, s)
	}
	sort.Strings(c.Subscribed)
	return c
}

// Status returns the connection to address with the device's services.
// Anyone may read it; an ended connection says why it ended.
func (h *Hub) Status(a target.Actor, address string) (Connection, error) {
	h.mu.Lock()
	defer h.mu.Unlock()
	l, err := h.linkLocked(address)
	if err != nil {
		return Connection{}, err
	}
	h.touchLocked(l, a)
	c := h.snapshotLocked(l)
	if l.conn != nil {
		c.Services = services(l.conn)
	}
	return c, nil
}

// linkLocked finds the open or ended connection to address.
func (h *Hub) linkLocked(address string) (*link, error) {
	addr, err := ble.Address(address)
	if err != nil {
		return nil, err
	}
	l := h.links[addr]
	if l == nil {
		return nil, &NotConnectedError{Address: addr}
	}
	return l, nil
}

// touchLocked counts a call of the owner as use.
func (h *Hub) touchLocked(l *link, a target.Actor) {
	if l.conn != nil && l.owner.Same(a) {
		l.used = h.now()
	}
}

// open returns the open connection to address, counting the call as use
// when a owns it. mine requires a to own it.
func (h *Hub) open(a target.Actor, address string, mine bool) (*link, ble.Conn, error) {
	if addr, err := ble.Address(address); err == nil {
		h.noticeEnd(addr)
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	l, err := h.linkLocked(address)
	if err != nil {
		return nil, nil, err
	}
	if l.conn == nil {
		return nil, nil, &NotConnectedError{Address: l.address, Why: l.ended}
	}
	if mine && !l.owner.Same(a) {
		return nil, nil, &InUseError{Address: l.address, Owner: l.owner}
	}
	h.touchLocked(l, a)
	return l, l.conn, nil
}

// DeviceError is an operation that reached out to the device and failed
// there or on the way; see ble.DeviceError.
type DeviceError = ble.DeviceError

// OpWait is how long a read, write or subscription waits for the device.
// Without it, a device that stops answering (halted under a debugger, hung
// firmware) holds the call until the adapter gives the link up, half a
// minute later.
const OpWait = 10 * time.Second

// linkLoss is how long a failed operation waits to learn whether the
// connection ended under it. On Windows the operation on a device that has
// just reset fails first, and the adapter reports the end a moment later.
const linkLoss = 1500 * time.Millisecond

// failed is the error of an operation on connection c of l. When the
// device went away during it, the caller learns that instead of the
// adapter's words for the failed operation.
func (h *Hub) failed(ctx, op context.Context, l *link, c ble.Conn, err error) error {
	if err == nil || ctx.Err() != nil {
		return err
	}
	silent := errors.Is(op.Err(), context.DeadlineExceeded)
	var de *ble.DeviceError
	if !silent && !errors.As(err, &de) {
		return err
	}
	// A device that reset fails the operation, or does not answer at all,
	// until the adapter learns the link is gone.
	t := time.NewTimer(linkLoss)
	defer t.Stop()
	select {
	case <-c.Done():
		h.lost(l, c)
		return &NotConnectedError{Address: l.address, Why: deviceEnded}
	case <-t.C:
	case <-ctx.Done():
	}
	if silent {
		return &ble.DeviceError{Err: fmt.Errorf("%s gave no answer within %s: is it halted, busy or gone?", h.label(l.address), h.opWait)}
	}
	return err
}

// Read reads a characteristic. Anyone may: reading does not change the
// device.
func (h *Hub) Read(ctx context.Context, a target.Actor, address, service, characteristic string) ([]byte, error) {
	l, c, err := h.open(a, address, false)
	if err != nil {
		return nil, err
	}
	op, cancel := context.WithTimeout(ctx, h.opWait)
	defer cancel()
	b, err := c.Read(op, service, characteristic)
	return b, h.failed(ctx, op, l, c, err)
}

// Write writes a characteristic. Only the connection's owner may.
func (h *Hub) Write(ctx context.Context, a target.Actor, address, service, characteristic string, data []byte, noResponse bool) error {
	if len(data) > MaxWrite {
		return fmt.Errorf("a characteristic value is at most %d bytes; this is %d", MaxWrite, len(data))
	}
	l, c, err := h.open(a, address, true)
	if err != nil {
		return err
	}
	op, cancel := context.WithTimeout(ctx, h.opWait)
	defer cancel()
	if err := c.Write(op, service, characteristic, data, noResponse); err != nil {
		err = h.failed(ctx, op, l, c, err)
		h.event(&a, "writing characteristic %s of %s failed: %v", characteristic, h.label(l.address), err)
		return err
	}
	h.event(&a, "wrote %d bytes to characteristic %s of %s", len(data), characteristic, h.label(l.address))
	return nil
}

// Subscribe turns the notifications of a characteristic on or off. Only
// the connection's owner may. What arrives is kept for Notifications.
func (h *Hub) Subscribe(ctx context.Context, a target.Actor, address, service, characteristic string, on bool) error {
	l, c, err := h.open(a, address, true)
	if err != nil {
		return err
	}
	name, err := ble.UUID(characteristic)
	if err != nil {
		return err
	}
	h.mu.Lock()
	had := l.subs[name]
	h.mu.Unlock()
	if had == on {
		return nil
	}
	var got func([]byte)
	if on {
		got = func(b []byte) { h.add(l, c, name, b) }
	}
	op, cancel := context.WithTimeout(ctx, h.opWait)
	defer cancel()
	if err := c.Subscribe(op, service, characteristic, got); err != nil {
		return h.failed(ctx, op, l, c, err)
	}
	h.mu.Lock()
	// The connection may have ended meanwhile; ending cleared the list.
	if l.conn == c {
		if on {
			l.subs[name] = true
		} else {
			delete(l.subs, name)
		}
	}
	h.mu.Unlock()
	word := "on"
	if !on {
		word = "off"
	}
	h.event(&a, "turned notifications of characteristic %s of %s %s", name, h.label(l.address), word)
	return nil
}

func (h *Hub) add(l *link, c ble.Conn, characteristic string, value []byte) {
	n := Notification{Time: h.now(), Characteristic: characteristic, Hex: hex.EncodeToString(value), Text: printable(value)}
	h.mu.Lock()
	defer h.mu.Unlock()
	if l.conn != c {
		return
	}
	n.Seq = l.next
	l.next++
	l.log = append(l.log, n)
	if len(l.log) > MaxNotifications {
		l.log = append(l.log[:0:0], l.log[len(l.log)-MaxNotifications:]...)
	}
	close(l.wake)
	l.wake = make(chan struct{})
}

// printable returns b as text when all of it is printable, else "".
func printable(b []byte) string {
	if len(b) == 0 || !utf8.Valid(b) {
		return ""
	}
	for _, r := range string(b) {
		if r < 0x20 || r == 0x7f {
			return ""
		}
	}
	return string(b)
}

// MaxCollect bounds a Notifications call that collects a burst.
const MaxCollect = 2 * time.Minute

// Notifications returns the notifications from address with a sequence
// number of since or later. When there are none it waits up to wait for
// the first. With idle above zero it then goes on collecting until idle
// passes without a new one, to take in a burst at once, for MaxCollect at
// most. Anyone may read them, and they stay after the connection ends.
func (h *Hub) Notifications(ctx context.Context, a target.Actor, address string, since int64, wait, idle time.Duration) (Notifications, error) {
	h.mu.Lock()
	l, err := h.linkLocked(address)
	if err == nil {
		h.touchLocked(l, a)
	}
	h.mu.Unlock()
	if err != nil {
		return Notifications{}, err
	}
	if since < 0 {
		since = 0
	}
	first := time.NewTimer(wait)
	defer first.Stop()
	limit := time.NewTimer(wait + MaxCollect)
	defer limit.Stop()
	var quiet *time.Timer
	defer func() {
		if quiet != nil {
			quiet.Stop()
		}
	}()
	for {
		h.mu.Lock()
		out := Notifications{Items: []Notification{}, Next: l.next}
		kept := l.next - int64(len(l.log))
		from := since
		if from < kept {
			out.Lost = kept - from
			from = kept
		}
		if from < l.next {
			out.Items = append(out.Items, l.log[from-kept:]...)
		}
		wake := l.wake
		h.mu.Unlock()
		got := len(out.Items) > 0 || out.Lost > 0
		if (got && idle <= 0) || (!got && wait <= 0) {
			return out, nil
		}
		var quietC, firstC <-chan time.Time
		if got {
			if quiet == nil {
				quiet = time.NewTimer(idle)
			} else {
				quiet.Reset(idle)
			}
			quietC = quiet.C
		} else {
			firstC = first.C
		}
		select {
		case <-wake:
		case <-quietC:
			return out, nil
		case <-firstC:
			return out, nil
		case <-limit.C:
			return out, nil
		case <-ctx.Done():
			return out, ctx.Err()
		case <-h.stop:
			return out, errClosed
		}
	}
}

// closeIdleLoop closes connections their owners stopped using.
func (h *Hub) closeIdleLoop() {
	tick := time.NewTicker(time.Minute)
	defer tick.Stop()
	for {
		select {
		case <-tick.C:
			h.closeIdle()
		case <-h.stop:
			return
		}
	}
}

// closeIdle closes the connections unused for IdleClose.
func (h *Hub) closeIdle() {
	type idleConn struct {
		addr  string
		owner target.Actor
		conn  ble.Conn
	}
	var idle []idleConn
	h.mu.Lock()
	now := h.now()
	for _, l := range h.links {
		if l.conn != nil && now.Sub(l.used) >= IdleClose {
			idle = append(idle, idleConn{l.address, l.owner, l.conn})
			h.endLocked(l, fmt.Sprintf("closed after %s unused", IdleClose))
		}
	}
	h.mu.Unlock()
	for _, c := range idle {
		_ = c.conn.Close()
		h.event(nil, "closed the connection of %s to %s after %s unused", c.owner, h.label(c.addr), IdleClose)
	}
}

func services(c ble.Conn) []Service {
	in := c.Services()
	out := make([]Service, 0, len(in))
	for _, s := range in {
		ts := Service{UUID: s.UUID, Characteristics: []Characteristic{}}
		for _, ch := range s.Characteristics {
			ts.Characteristics = append(ts.Characteristics, Characteristic{UUID: ch.UUID, Properties: ch.Properties})
		}
		out = append(out, ts)
	}
	return out
}
