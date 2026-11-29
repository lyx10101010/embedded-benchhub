package target

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"strings"
	"sync"
	"testing"
	"time"
)

// fakePeer is a board with one readable, writable, notifying
// characteristic.
type fakePeer struct {
	mu       sync.Mutex
	fail     error
	connects int
	conn     *fakeBLEConn
}

func (p *fakePeer) Where() string { return "Sim (C0:00:00:00:00:01)" }

func (p *fakePeer) Connect(context.Context) (BLEConn, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.fail != nil {
		return nil, p.fail
	}
	p.connects++
	p.conn = &fakeBLEConn{done: make(chan struct{}), value: []byte("v1")}
	return p.conn, nil
}

func (p *fakePeer) current() *fakeBLEConn {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.conn
}

type fakeBLEConn struct {
	mu     sync.Mutex
	done   chan struct{}
	value  []byte
	got    func([]byte)
	writes []string
	once   sync.Once
}

func (c *fakeBLEConn) Services() []BLEService {
	return []BLEService{{UUID: "180f", Characteristics: []BLECharacteristic{{UUID: "2a19", Properties: []string{"read", "write", "notify"}}}}}
}

func (c *fakeBLEConn) Read(context.Context, string, string) ([]byte, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	return bytes.Clone(c.value), nil
}

func (c *fakeBLEConn) Write(_ context.Context, _, ch string, data []byte, noResponse bool) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.value = bytes.Clone(data)
	c.writes = append(c.writes, fmt.Sprintf("%s=%s,%v", ch, data, noResponse))
	return nil
}

func (c *fakeBLEConn) Subscribe(_ context.Context, _, _ string, got func([]byte)) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.got = got
	return nil
}

func (c *fakeBLEConn) Done() <-chan struct{} { return c.done }

func (c *fakeBLEConn) Close() error {
	c.once.Do(func() { close(c.done) })
	return nil
}

// notify sends a notification as the board would; it reports whether
// anyone was subscribed.
func (c *fakeBLEConn) notify(b []byte) bool {
	c.mu.Lock()
	got := c.got
	c.mu.Unlock()
	if got != nil {
		got(b)
	}
	return got != nil
}

func (c *fakeBLEConn) did() string {
	c.mu.Lock()
	defer c.mu.Unlock()
	return strings.Join(c.writes, ";")
}

func TestBLENeedsControl(t *testing.T) {
	tg, _, _ := newTarget(t)
	ctx := context.Background()
	if _, err := tg.BLEConnect(ctx, alice); !errors.Is(err, ErrNoBLE) {
		t.Fatalf("without Bluetooth: %v", err)
	}
	if _, err := tg.BLEStatus(); !errors.Is(err, ErrNoBLE) {
		t.Fatalf("status without Bluetooth: %v", err)
	}
	if st := tg.Status(); st.BLE != nil {
		t.Fatalf("target status shows Bluetooth: %+v", st.BLE)
	}
	p := &fakePeer{}
	tg.SetBLE(p)

	if _, err := tg.BLEConnect(ctx, viewer); !errors.Is(err, ErrReadOnly) {
		t.Fatalf("viewer connect: %v", err)
	}
	if _, err := tg.BLEConnect(ctx, claude); !errors.Is(err, ErrNotHolder) {
		t.Fatalf("agent connect without control: %v", err)
	}
	if p.connects != 0 {
		t.Fatal("a refused connect reached the adapter")
	}
	// Before a connection, everything says so.
	if _, err := tg.BLERead(ctx, "", "2a19"); !errors.Is(err, ErrBLENotConnected) {
		t.Fatalf("read before connect: %v", err)
	}
	if _, err := tg.BLEServices(); !errors.Is(err, ErrBLENotConnected) {
		t.Fatalf("services before connect: %v", err)
	}

	if _, err := tg.Acquire(claude); err != nil {
		t.Fatal(err)
	}
	if err := tg.BLEWrite(ctx, claude, "", "2a19", []byte("x"), false); !errors.Is(err, ErrBLENotConnected) {
		t.Fatalf("write before connect: %v", err)
	}
	svcs, err := tg.BLEConnect(ctx, claude)
	if err != nil || len(svcs) != 1 || svcs[0].Characteristics[0].UUID != "2a19" {
		t.Fatalf("connect: %+v, %v", svcs, err)
	}
	// A second connect reuses the open connection.
	if _, err := tg.BLEConnect(ctx, claude); err != nil || p.connects != 1 {
		t.Fatalf("second connect: %v, %d connections", err, p.connects)
	}
	if st := tg.Status(); st.BLE == nil || st.BLE.State != BLEConnected {
		t.Fatalf("target status: %+v", st.BLE)
	}
	conn := p.current()

	// While the agent holds the board, nobody else changes it.
	var held *HeldError
	if err := tg.BLEWrite(ctx, alice, "", "2a19", []byte("x"), false); !errors.As(err, &held) {
		t.Fatalf("a person while the agent holds the board: %v", err)
	}
	if err := tg.BLESubscribe(ctx, alice, "", "2a19", true); !errors.As(err, &held) {
		t.Fatalf("subscribe by another: %v", err)
	}
	if err := tg.BLEDisconnect(ctx, alice); !errors.As(err, &held) {
		t.Fatalf("disconnect by another: %v", err)
	}
	if err := tg.BLEWrite(ctx, viewer, "", "2a19", []byte("x"), false); !errors.Is(err, ErrReadOnly) {
		t.Fatalf("viewer write: %v", err)
	}
	if err := tg.BLESubscribe(ctx, viewer, "", "2a19", true); !errors.Is(err, ErrReadOnly) {
		t.Fatalf("viewer subscribe: %v", err)
	}
	if got := conn.did(); got != "" {
		t.Fatalf("refused writes reached the board: %s", got)
	}
	// Anyone may look.
	if b, err := tg.BLERead(ctx, "", "2a19"); err != nil || string(b) != "v1" {
		t.Fatalf("read: %q, %v", b, err)
	}

	if err := tg.BLEWrite(ctx, claude, "", "2a19", bytes.Repeat([]byte{1}, MaxBLEWrite+1), false); err == nil {
		t.Fatal("an oversized write was accepted")
	}
	if err := tg.BLEWrite(ctx, claude, "", "2a19", []byte("v2"), true); err != nil {
		t.Fatal(err)
	}
	if got := conn.did(); got != "2a19=v2,true" {
		t.Fatalf("the board saw %q", got)
	}

	// Losing control stops the writes but keeps the connection.
	tg.Release(claude)
	if err := tg.BLEWrite(ctx, claude, "", "2a19", []byte("v3"), false); !errors.Is(err, ErrNotHolder) {
		t.Fatalf("write after release: %v", err)
	}
	if st, _ := tg.BLEStatus(); st.State != BLEConnected {
		t.Fatalf("released control closed the connection: %+v", st)
	}
	// A person takes control by acting, as with the console.
	if err := tg.BLEDisconnect(ctx, alice); err != nil {
		t.Fatal(err)
	}
	if st, _ := tg.BLEStatus(); st.State != BLEDisconnected || st.LastError != "" {
		t.Fatalf("after disconnect: %+v", st)
	}
	select {
	case <-conn.Done():
	default:
		t.Fatal("the connection was not closed")
	}
	if events := eventText(tg); !strings.Contains(events, "connected over Bluetooth to Sim") || !strings.Contains(events, "wrote 2 bytes") || !strings.Contains(events, "disconnected Bluetooth") {
		t.Fatalf("timeline: %s", events)
	}
}

func eventText(tg *Target) string {
	var sb strings.Builder
	events, _ := tg.Events().Since(0)
	for _, e := range events {
		sb.WriteString(e.Kind + ": " + e.Detail + "\n")
	}
	return sb.String()
}

func TestBLENotifications(t *testing.T) {
	tg, _, _ := newTarget(t)
	p := &fakePeer{}
	tg.SetBLE(p)
	ctx := context.Background()
	if _, err := tg.Acquire(claude); err != nil {
		t.Fatal(err)
	}
	if _, err := tg.BLEConnect(ctx, claude); err != nil {
		t.Fatal(err)
	}
	conn := p.current()
	if conn.notify([]byte("early")) {
		t.Fatal("notifications are on before subscribing")
	}
	if err := tg.BLESubscribe(ctx, claude, "", "2A19", true); err != nil {
		t.Fatal(err)
	}
	if st, _ := tg.BLEStatus(); len(st.Subscribed) != 1 || st.Subscribed[0] != "2a19" {
		t.Fatalf("subscribed: %+v", st)
	}

	// Nothing yet: a short wait returns empty.
	start := time.Now()
	page, err := tg.BLENotifications(ctx, 0, 50*time.Millisecond)
	if err != nil || len(page.Items) != 0 || page.Next != 0 || time.Since(start) < 40*time.Millisecond {
		t.Fatalf("empty page: %+v, %v after %s", page, err, time.Since(start))
	}
	// A waiting reader gets the notification when it arrives.
	go func() {
		time.Sleep(30 * time.Millisecond)
		conn.notify([]byte("temp=21"))
	}()
	page, err = tg.BLENotifications(ctx, 0, 2*time.Second)
	if err != nil || len(page.Items) != 1 || page.Items[0].Text != "temp=21" || page.Items[0].Characteristic != "2a19" || page.Next != 1 {
		t.Fatalf("first notification: %+v, %v", page, err)
	}
	conn.notify([]byte{0x00, 0xff})
	page, _ = tg.BLENotifications(ctx, page.Next, 0)
	if len(page.Items) != 1 || page.Items[0].Hex != "00ff" || page.Items[0].Text != "" || page.Next != 2 {
		t.Fatalf("second notification: %+v", page)
	}

	// The oldest are dropped, and a reader that fell behind is told.
	for i := 0; i < MaxBLENotifications+5; i++ {
		conn.notify([]byte{byte(i)})
	}
	page, _ = tg.BLENotifications(ctx, 0, 0)
	if len(page.Items) != MaxBLENotifications || page.Lost != 7 || page.Items[0].Seq != 7 {
		t.Fatalf("after overflow: %d items, lost %d, first seq %d", len(page.Items), page.Lost, page.Items[0].Seq)
	}

	if err := tg.BLESubscribe(ctx, claude, "", "2a19", false); err != nil {
		t.Fatal(err)
	}
	if conn.notify([]byte("late")) {
		t.Fatal("notifications stayed on")
	}
}

func TestBLEBoardEndsTheConnection(t *testing.T) {
	tg, _, _ := newTarget(t)
	p := &fakePeer{fail: errors.New("the board is not advertising")}
	tg.SetBLE(p)
	ctx := context.Background()
	if _, err := tg.BLEConnect(ctx, alice); err == nil {
		t.Fatal("connect to a silent board worked")
	}
	if st, _ := tg.BLEStatus(); st.State != BLEDisconnected || !strings.Contains(st.LastError, "not advertising") {
		t.Fatalf("after a failed connect: %+v", st)
	}
	p.fail = nil
	if _, err := tg.BLEConnect(ctx, alice); err != nil {
		t.Fatal(err)
	}
	if err := tg.BLESubscribe(ctx, alice, "", "2a19", true); err != nil {
		t.Fatal(err)
	}
	conn := p.current()
	conn.notify([]byte("kept"))
	// The board resets.
	_ = conn.Close()
	deadline := time.Now().Add(2 * time.Second)
	for {
		st, _ := tg.BLEStatus()
		if st.State == BLEDisconnected {
			if !strings.Contains(st.LastError, "board ended") || len(st.Subscribed) != 0 {
				t.Fatalf("after the board left: %+v", st)
			}
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("the lost connection was not noticed")
		}
		time.Sleep(5 * time.Millisecond)
	}
	if !strings.Contains(eventText(tg), "the board ended the Bluetooth connection") {
		t.Fatalf("timeline: %s", eventText(tg))
	}
	if _, err := tg.BLERead(ctx, "", "2a19"); !errors.Is(err, ErrBLENotConnected) {
		t.Fatalf("read after the board left: %v", err)
	}
	// What arrived before stays readable.
	if page, _ := tg.BLENotifications(ctx, 0, 0); len(page.Items) != 1 || page.Items[0].Text != "kept" {
		t.Fatalf("notifications after the board left: %+v", page)
	}
	// Reconnecting gives a new connection.
	if _, err := tg.BLEConnect(ctx, alice); err != nil || p.connects != 2 {
		t.Fatalf("reconnect: %v, %d connections", err, p.connects)
	}
	// Removing the device closes it.
	conn = p.current()
	tg.Close()
	select {
	case <-conn.Done():
	case <-time.After(time.Second):
		t.Fatal("removing the device left the Bluetooth connection open")
	}
}
