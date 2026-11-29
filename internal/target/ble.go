package target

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
)

// BLE link states.
const (
	BLEConnected    = "connected"
	BLEDisconnected = "disconnected"
)

// MaxBLENotifications is how many received notifications a target keeps.
const MaxBLENotifications = 1000

// MaxBLEWrite is the longest value one write may carry: the longest
// attribute value Bluetooth allows.
const MaxBLEWrite = 512

// BLECharacteristic is one characteristic of a service.
type BLECharacteristic struct {
	UUID string `json:"uuid"`
	// Properties are what the board allows: read, write,
	// write_without_response, notify, indicate. Empty when the bench's
	// system does not tell.
	Properties []string `json:"properties,omitempty"`
}

// BLEService is one GATT service of the board.
type BLEService struct {
	UUID            string              `json:"uuid"`
	Characteristics []BLECharacteristic `json:"characteristics"`
}

// BLEConn is an open connection to the board's Bluetooth LE side. A
// characteristic is named by its UUID, and by its service's when two
// services have the same characteristic; service may be empty.
type BLEConn interface {
	Services() []BLEService
	Read(ctx context.Context, service, characteristic string) ([]byte, error)
	Write(ctx context.Context, service, characteristic string, data []byte, noResponse bool) error
	// Subscribe turns the notifications of a characteristic on, calling
	// got for each one, or off when got is nil.
	Subscribe(ctx context.Context, service, characteristic string, got func([]byte)) error
	// Done is closed when the connection ends, by either side.
	Done() <-chan struct{}
	Close() error
}

// BLEPeer is the board as a Bluetooth LE peripheral. The bench's adapter
// implements it (see internal/drivers/ble).
type BLEPeer interface {
	// Where names the peripheral for people: its advertised name, its
	// address or both.
	Where() string
	Connect(ctx context.Context) (BLEConn, error)
}

// BLEStatus is a snapshot of the Bluetooth LE link to the board.
type BLEStatus struct {
	Peer  string `json:"peer"`
	State string `json:"state"`
	// Subscribed lists the characteristics whose notifications are on.
	Subscribed []string `json:"subscribed,omitempty"`
	// Next is the since value that returns only notifications received
	// from now on.
	Next      int64  `json:"next"`
	LastError string `json:"last_error,omitempty"`
}

// BLENotification is one notification the board sent.
type BLENotification struct {
	Seq            int64     `json:"seq"`
	Time           time.Time `json:"time"`
	Characteristic string    `json:"characteristic"`
	Hex            string    `json:"hex"`
	// Text is the value as text, when it is printable.
	Text string `json:"text,omitempty"`
}

// BLENotifications is a page of received notifications.
type BLENotifications struct {
	Items []BLENotification `json:"items"`
	// Next is the since value for the following call.
	Next int64 `json:"next"`
	// Lost counts notifications asked for but already dropped: the board
	// sent more than MaxBLENotifications since.
	Lost int64 `json:"lost,omitempty"`
}

// Errors of the Bluetooth LE link.
var (
	// ErrNoBLE means the target has no Bluetooth LE peripheral set up.
	ErrNoBLE = errors.New("this device has no Bluetooth set up")
	// ErrBLENotConnected means no connection to the board is open.
	ErrBLENotConnected = errors.New("no Bluetooth connection to this device is open; call ble_connect first")
)

// bleLink is a target's Bluetooth LE state.
type bleLink struct {
	peer BLEPeer

	mu        sync.Mutex
	conn      BLEConn
	connectMu sync.Mutex // one connection attempt at a time
	subs      map[string]bool
	log       []BLENotification
	next      int64 // sequence number of the next notification
	lastErr   string
	wake      chan struct{} // closed and replaced when a notification arrives
}

// SetBLE gives the target a Bluetooth LE peripheral.
func (t *Target) SetBLE(p BLEPeer) {
	t.mu.Lock()
	defer t.mu.Unlock()
	t.ble = &bleLink{peer: p, subs: map[string]bool{}, wake: make(chan struct{})}
}

func (t *Target) bleOf() (*bleLink, error) {
	t.mu.Lock()
	defer t.mu.Unlock()
	if t.ble == nil {
		return nil, ErrNoBLE
	}
	return t.ble, nil
}

func (l *bleLink) status() BLEStatus {
	l.mu.Lock()
	defer l.mu.Unlock()
	st := BLEStatus{Peer: l.peer.Where(), State: BLEDisconnected, Next: l.next, LastError: l.lastErr}
	if l.conn != nil {
		st.State = BLEConnected
	}
	for c := range l.subs {
		st.Subscribed = append(st.Subscribed, c)
	}
	sort.Strings(st.Subscribed)
	return st
}

func (l *bleLink) open() (BLEConn, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.conn == nil {
		return nil, ErrBLENotConnected
	}
	return l.conn, nil
}

// drop forgets c if it is the open connection and says whether it was.
func (l *bleLink) drop(c BLEConn, why string) bool {
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.conn == nil || l.conn != c {
		return false
	}
	l.conn = nil
	l.subs = map[string]bool{}
	l.lastErr = why
	return true
}

func (l *bleLink) add(characteristic string, value []byte) {
	n := BLENotification{Time: time.Now(), Characteristic: characteristic, Hex: hex.EncodeToString(value), Text: printable(value)}
	l.mu.Lock()
	defer l.mu.Unlock()
	n.Seq = l.next
	l.next++
	l.log = append(l.log, n)
	if len(l.log) > MaxBLENotifications {
		l.log = append(l.log[:0:0], l.log[len(l.log)-MaxBLENotifications:]...)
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

// BLEStatus returns the state of the Bluetooth LE link. Anyone may read it.
func (t *Target) BLEStatus() (BLEStatus, error) {
	l, err := t.bleOf()
	if err != nil {
		return BLEStatus{}, err
	}
	return l.status(), nil
}

// bleSession checks control like a console write: agents must hold
// control, people take it on the fly when the target is free.
func (t *Target) bleSession(ctx context.Context, a Actor) (*bleLink, context.Context, context.CancelFunc, error) {
	l, err := t.bleOf()
	if err != nil {
		return nil, nil, nil, err
	}
	if err := t.live(); err != nil {
		return nil, nil, nil, err
	}
	sctx, done, err := t.Session(ctx, a, a.Role == RoleHuman)
	if err != nil {
		return nil, nil, nil, err
	}
	t.touch(a)
	return l, sctx, done, nil
}

func (t *Target) bleEvent(a *Actor, format string, args ...any) {
	t.events.Add(Event{Kind: "ble", Actor: a, Detail: fmt.Sprintf(format, args...)})
}

// BLEConnect connects to the board over Bluetooth LE and returns its
// services. When a connection is already open it returns that one's.
func (t *Target) BLEConnect(ctx context.Context, a Actor) ([]BLEService, error) {
	l, sctx, done, err := t.bleSession(ctx, a)
	if err != nil {
		return nil, err
	}
	defer done()
	l.connectMu.Lock()
	defer l.connectMu.Unlock()
	if c, err := l.open(); err == nil {
		return c.Services(), nil
	}
	c, err := l.peer.Connect(sctx)
	if err != nil {
		l.mu.Lock()
		l.lastErr = err.Error()
		l.mu.Unlock()
		t.bleEvent(&a, "connecting over Bluetooth to %s failed: %v", l.peer.Where(), err)
		return nil, err
	}
	t.mu.Lock()
	closed := t.closed
	t.mu.Unlock()
	if closed {
		_ = c.Close()
		return nil, ErrRemoved
	}
	l.mu.Lock()
	l.conn, l.lastErr = c, ""
	l.mu.Unlock()
	t.bleEvent(&a, "connected over Bluetooth to %s", l.peer.Where())
	go func() {
		<-c.Done()
		// Not ours any more when this side closed it first.
		if l.drop(c, "the board ended the Bluetooth connection") {
			// Give back what the adapter still holds for it.
			_ = c.Close()
			t.bleEvent(nil, "the board ended the Bluetooth connection")
		}
	}()
	return c.Services(), nil
}

// BLEDisconnect closes the Bluetooth LE connection to the board.
func (t *Target) BLEDisconnect(ctx context.Context, a Actor) error {
	l, _, done, err := t.bleSession(ctx, a)
	if err != nil {
		return err
	}
	defer done()
	c, err := l.open()
	if err != nil {
		return nil
	}
	l.drop(c, "")
	err = c.Close()
	t.bleEvent(&a, "disconnected Bluetooth")
	return err
}

// bleClose ends the connection without asking who: the device is going
// away.
func (t *Target) bleClose() {
	l, err := t.bleOf()
	if err != nil {
		return
	}
	if c, err := l.open(); err == nil {
		l.drop(c, "")
		_ = c.Close()
	}
}

// BLEServices lists the services of the connected board. Anyone may read
// them.
func (t *Target) BLEServices() ([]BLEService, error) {
	l, err := t.bleOf()
	if err != nil {
		return nil, err
	}
	c, err := l.open()
	if err != nil {
		return nil, err
	}
	return c.Services(), nil
}

// BLERead reads a characteristic. It needs no control: reading does not
// change the board.
func (t *Target) BLERead(ctx context.Context, service, characteristic string) ([]byte, error) {
	l, err := t.bleOf()
	if err != nil {
		return nil, err
	}
	c, err := l.open()
	if err != nil {
		return nil, err
	}
	return c.Read(ctx, service, characteristic)
}

// BLEWrite writes a characteristic.
func (t *Target) BLEWrite(ctx context.Context, a Actor, service, characteristic string, data []byte, noResponse bool) error {
	if len(data) > MaxBLEWrite {
		return fmt.Errorf("a characteristic value is at most %d bytes; this is %d", MaxBLEWrite, len(data))
	}
	l, sctx, done, err := t.bleSession(ctx, a)
	if err != nil {
		return err
	}
	defer done()
	c, err := l.open()
	if err != nil {
		return err
	}
	if err := c.Write(sctx, service, characteristic, data, noResponse); err != nil {
		t.bleEvent(&a, "writing Bluetooth characteristic %s failed: %v", characteristic, err)
		return err
	}
	t.bleEvent(&a, "wrote %d bytes to Bluetooth characteristic %s", len(data), characteristic)
	return nil
}

// BLESubscribe turns the notifications of a characteristic on or off.
// Received notifications are kept for BLENotifications.
func (t *Target) BLESubscribe(ctx context.Context, a Actor, service, characteristic string, on bool) error {
	l, sctx, done, err := t.bleSession(ctx, a)
	if err != nil {
		return err
	}
	defer done()
	c, err := l.open()
	if err != nil {
		return err
	}
	name := strings.ToLower(strings.TrimSpace(characteristic))
	l.mu.Lock()
	had := l.subs[name]
	l.mu.Unlock()
	if had == on {
		return nil
	}
	var got func([]byte)
	if on {
		got = func(b []byte) { l.add(name, b) }
	}
	if err := c.Subscribe(sctx, service, characteristic, got); err != nil {
		return err
	}
	l.mu.Lock()
	// The connection may have ended meanwhile; drop cleared the list.
	if l.conn == c {
		if on {
			l.subs[name] = true
		} else {
			delete(l.subs, name)
		}
	}
	l.mu.Unlock()
	word := "on"
	if !on {
		word = "off"
	}
	t.bleEvent(&a, "turned notifications of Bluetooth characteristic %s %s", name, word)
	return nil
}

// BLENotifications returns the notifications received with a sequence
// number of since or later. When there are none it waits up to wait for
// the first. Anyone may read them; they stay after the connection ends.
func (t *Target) BLENotifications(ctx context.Context, since int64, wait time.Duration) (BLENotifications, error) {
	l, err := t.bleOf()
	if err != nil {
		return BLENotifications{}, err
	}
	if since < 0 {
		since = 0
	}
	deadline := time.NewTimer(wait)
	defer deadline.Stop()
	for {
		l.mu.Lock()
		out := BLENotifications{Items: []BLENotification{}, Next: l.next}
		first := l.next - int64(len(l.log))
		if since < first {
			out.Lost = first - since
			since = first
		}
		if since < l.next {
			out.Items = append(out.Items, l.log[since-first:]...)
		}
		wake := l.wake
		l.mu.Unlock()
		if len(out.Items) > 0 || out.Lost > 0 || wait <= 0 {
			return out, nil
		}
		select {
		case <-wake:
		case <-deadline.C:
			return out, nil
		case <-ctx.Done():
			return out, ctx.Err()
		case <-t.done:
			return out, ErrRemoved
		}
	}
}
