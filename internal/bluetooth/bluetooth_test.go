package bluetooth

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/lyx10101010/embedded-benchhub/internal/drivers/ble"
	"github.com/lyx10101010/embedded-benchhub/internal/fakedev"
	"github.com/lyx10101010/embedded-benchhub/internal/target"
)

var (
	agent  = target.Actor{Kind: target.KindAgent, ID: "a9e47a9e47a9e47a9e47a9e47a9e47a9", Name: "agent"}
	other  = target.Actor{Kind: target.KindAgent, ID: "07e407e407e407e407e407e407e407e4", Name: "other-agent"}
	person = target.Actor{Kind: target.KindHuman, Name: "local"}
	viewer = target.Actor{Kind: target.KindAgent, ID: "3a7c43a7c43a7c43a7c43a7c43a7c43a", Name: "viewer"}
)

const (
	sensorAddr = "C0:00:00:00:00:01"
	watchAddr  = "C0:00:00:00:00:02"
)

func newHub(t *testing.T, peers ...*fakedev.Peripheral) *Hub {
	t.Helper()
	h := New(fakedev.NewRadio(peers...))
	t.Cleanup(h.Close)
	return h
}

func TestConnectToAnyDeviceInRange(t *testing.T) {
	sensor := fakedev.NewPeripheral("SimSensor", sensorAddr)
	watch := fakedev.NewPeripheral("Watch", watchAddr)
	h := newHub(t, sensor, watch)
	ctx := context.Background()

	found, err := h.Scan(ctx, agent, time.Second, "", "")
	if err != nil || len(found) != 2 {
		t.Fatalf("scan: %v %v", found, err)
	}
	if found, _ := h.Scan(ctx, agent, time.Second, "sens", ""); len(found) != 1 || found[0].Address != sensorAddr {
		t.Fatalf("scan by name: %v", found)
	}
	if found, _ := h.Scan(ctx, agent, time.Second, "", "6E400001-B5A3-F393-E0A9-E50E24DCCA9E"); len(found) != 2 {
		t.Fatalf("scan by service: %v", found)
	}
	if found, _ := h.Scan(ctx, agent, time.Second, "", "180d"); len(found) != 0 {
		t.Fatalf("scan by a service nobody advertises: %v", found)
	}
	if _, err := h.Scan(ctx, agent, time.Second, "", "heart"); err == nil {
		t.Fatal("a bad service UUID was accepted")
	}

	// Lower case and dashes are fine.
	svcs, err := h.Connect(ctx, agent, "c0-00-00-00-00-02")
	if err != nil || len(svcs) != 3 || !watch.Connected() {
		t.Fatalf("connect: %v %v", svcs, err)
	}
	conns := h.Connections()
	if len(conns) != 1 || conns[0].Address != watchAddr || conns[0].Name != "Watch" || conns[0].Owner != agent {
		t.Fatalf("connections: %+v", conns)
	}
	if b, err := h.Read(ctx, agent, watchAddr, "", "2a00"); err != nil || string(b) != "Watch" {
		t.Fatalf("read: %q %v", b, err)
	}
	if err := h.Subscribe(ctx, agent, watchAddr, "", fakedev.BLEUARTTX, true); err != nil {
		t.Fatal(err)
	}
	if err := h.Write(ctx, agent, watchAddr, "", fakedev.BLEUARTRX, []byte("hi"), false); err != nil {
		t.Fatal(err)
	}
	page, err := h.Notifications(ctx, agent, watchAddr, 0, 2*time.Second, 0)
	if err != nil || len(page.Items) != 1 || page.Items[0].Text != "echo: hi" {
		t.Fatalf("notifications: %+v %v", page, err)
	}
	if err := h.Disconnect(agent, watchAddr); err != nil || watch.Connected() {
		t.Fatalf("disconnect: %v", err)
	}
	if len(h.Connections()) != 0 {
		t.Fatal("still listed after disconnecting")
	}
	// What arrived stays readable.
	if page, _ := h.Notifications(ctx, viewer, watchAddr, 0, 0, 0); len(page.Items) != 1 {
		t.Fatalf("notifications after disconnecting: %+v", page)
	}
	_, err = h.Read(ctx, agent, watchAddr, "", "2a00")
	if !errors.Is(err, ErrNotConnected) || !strings.Contains(err.Error(), "disconnected by agent:agent") {
		t.Fatalf("read after disconnecting: %v", err)
	}
}

// Only the owner changes a connection; a person may end it; anyone may
// look.
func TestOnlyTheOwnerUsesAConnection(t *testing.T) {
	sensor := fakedev.NewPeripheral("SimSensor", sensorAddr)
	h := newHub(t, sensor)
	ctx := context.Background()

	if _, err := h.Connect(ctx, agent, sensorAddr); err != nil {
		t.Fatal(err)
	}
	// Connecting again is fine for the owner.
	if _, err := h.Connect(ctx, agent, sensorAddr); err != nil {
		t.Fatalf("owner connecting again: %v", err)
	}

	var inUse *InUseError
	if _, err := h.Connect(ctx, other, sensorAddr); !errors.As(err, &inUse) || inUse.Owner != agent {
		t.Fatalf("another agent connected: %v", err)
	}
	if err := h.Write(ctx, other, sensorAddr, "", fakedev.BLEUARTRX, []byte("x"), false); !errors.As(err, &inUse) {
		t.Fatalf("another agent wrote: %v", err)
	}
	if err := h.Subscribe(ctx, other, sensorAddr, "", fakedev.BLEUARTTX, true); !errors.As(err, &inUse) {
		t.Fatalf("another agent subscribed: %v", err)
	}
	if err := h.Disconnect(other, sensorAddr); !errors.As(err, &inUse) {
		t.Fatalf("another agent disconnected: %v", err)
	}
	if err := h.Write(ctx, person, sensorAddr, "", fakedev.BLEUARTRX, []byte("x"), false); !errors.As(err, &inUse) {
		t.Fatalf("a person wrote on the agent's connection: %v", err)
	}
	if len(sensor.Writes()) != 0 {
		t.Fatalf("writes reached the device: %v", sensor.Writes())
	}

	// Reading is open to all.
	for _, a := range []target.Actor{other, viewer, person} {
		if _, err := h.Read(ctx, a, sensorAddr, "", "2a19"); err != nil {
			t.Fatalf("%s read: %v", a, err)
		}
		if _, err := h.Status(a, sensorAddr); err != nil {
			t.Fatalf("%s status: %v", a, err)
		}
	}

	// A person ends it.
	if err := h.Disconnect(person, sensorAddr); err != nil || sensor.Connected() {
		t.Fatalf("person disconnected: %v", err)
	}
	st, err := h.Status(agent, sensorAddr)
	if err != nil || st.Connected || !strings.Contains(st.Ended, "human:local") {
		t.Fatalf("status: %+v %v", st, err)
	}
	// Now someone else may have it.
	if _, err := h.Connect(ctx, other, sensorAddr); err != nil {
		t.Fatal(err)
	}
}

func TestBadAddresses(t *testing.T) {
	h := newHub(t, fakedev.NewPeripheral("SimSensor", sensorAddr))
	ctx := context.Background()
	if _, err := h.Connect(ctx, agent, "the sensor"); err == nil || !strings.Contains(err.Error(), "bad Bluetooth address") {
		t.Fatalf("bad address: %v", err)
	}
	if _, err := h.Read(ctx, agent, sensorAddr, "", "2a19"); !errors.Is(err, ErrNotConnected) {
		t.Fatalf("read before connecting: %v", err)
	}
	if _, err := h.Connect(ctx, agent, "C0:00:00:00:00:99"); err == nil || !strings.Contains(err.Error(), "was not heard") {
		t.Fatalf("absent device: %v", err)
	}
	if err := h.Disconnect(agent, sensorAddr); err != nil {
		t.Fatalf("disconnecting what is not connected: %v", err)
	}
}

func TestAtMostFourConnections(t *testing.T) {
	var peers []*fakedev.Peripheral
	for i := 1; i <= MaxConnections+1; i++ {
		peers = append(peers, fakedev.NewPeripheral(fmt.Sprintf("Dev%d", i), fmt.Sprintf("C0:00:00:00:01:%02X", i)))
	}
	h := newHub(t, peers...)
	ctx := context.Background()
	for _, p := range peers[:MaxConnections] {
		if _, err := h.Connect(ctx, agent, p.Address); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := h.Connect(ctx, agent, peers[MaxConnections].Address); !errors.Is(err, ErrTooMany) {
		t.Fatalf("fifth connection: %v", err)
	}
	if err := h.Disconnect(agent, peers[0].Address); err != nil {
		t.Fatal(err)
	}
	if _, err := h.Connect(ctx, agent, peers[MaxConnections].Address); err != nil {
		t.Fatalf("after disconnecting one: %v", err)
	}
}

func TestUnusedConnectionsAreClosed(t *testing.T) {
	sensor := fakedev.NewPeripheral("SimSensor", sensorAddr)
	h := newHub(t, sensor)
	var mu sync.Mutex
	now := time.Now()
	h.now = func() time.Time { mu.Lock(); defer mu.Unlock(); return now }
	advance := func(d time.Duration) { mu.Lock(); now = now.Add(d); mu.Unlock() }
	ctx := context.Background()

	if _, err := h.Connect(ctx, agent, sensorAddr); err != nil {
		t.Fatal(err)
	}
	advance(IdleClose - time.Minute)
	// Others reading do not keep it open; the owner's calls do.
	if _, err := h.Read(ctx, other, sensorAddr, "", "2a19"); err != nil {
		t.Fatal(err)
	}
	h.closeIdle()
	if !sensor.Connected() {
		t.Fatal("closed early")
	}
	if _, err := h.Read(ctx, agent, sensorAddr, "", "2a19"); err != nil {
		t.Fatal(err)
	}
	advance(IdleClose - time.Second)
	h.closeIdle()
	if !sensor.Connected() {
		t.Fatal("closed although the owner used it")
	}
	advance(2 * time.Second)
	h.closeIdle()
	if sensor.Connected() {
		t.Fatal("not closed after IdleClose unused")
	}
	_, err := h.Read(ctx, agent, sensorAddr, "", "2a19")
	if !errors.Is(err, ErrNotConnected) || !strings.Contains(err.Error(), "unused") {
		t.Fatalf("the owner is not told why: %v", err)
	}
	if !activity(h, "after 10m0s unused") {
		t.Fatal("the activity log does not say so")
	}
}

func TestTheDeviceEndsTheConnection(t *testing.T) {
	sensor := fakedev.NewPeripheral("SimSensor", sensorAddr)
	h := newHub(t, sensor)
	if _, err := h.Connect(context.Background(), agent, sensorAddr); err != nil {
		t.Fatal(err)
	}
	sensor.Drop()
	deadline := time.Now().Add(2 * time.Second)
	for len(h.Connections()) > 0 && time.Now().Before(deadline) {
		time.Sleep(5 * time.Millisecond)
	}
	if len(h.Connections()) != 0 {
		t.Fatal("still connected after the device ended it")
	}
	st, err := h.Status(agent, sensorAddr)
	if err != nil || st.Ended != "the device ended the connection" {
		t.Fatalf("status: %+v %v", st, err)
	}
	for !activity(h, "C0:00:00:00:00:01 ended the connection") {
		if time.Now().After(deadline) {
			t.Fatal("not in the activity log")
		}
		time.Sleep(5 * time.Millisecond)
	}
	// It can be connected again.
	if _, err := h.Connect(context.Background(), agent, sensorAddr); err != nil {
		t.Fatal(err)
	}
}

// On Windows an operation on a board that has just reset fails before the
// adapter reports the connection ended. The caller must learn that the
// device ended it, not get the adapter's error.
func TestAnOperationFailsAsTheDeviceEndsTheConnection(t *testing.T) {
	sensor := fakedev.NewPeripheral("SimSensor", sensorAddr)
	h := newHub(t, sensor)
	ctx := context.Background()
	ops := map[string]func() error{
		"read": func() error { _, err := h.Read(ctx, agent, sensorAddr, "", fakedev.BLEBatteryLevel); return err },
		"write": func() error {
			return h.Write(ctx, agent, sensorAddr, "", fakedev.BLEUARTRX, []byte("hi"), false)
		},
		"subscribe": func() error { return h.Subscribe(ctx, agent, sensorAddr, "", fakedev.BLEUARTTX, true) },
	}
	for name, op := range ops {
		if _, err := h.Connect(ctx, agent, sensorAddr); err != nil {
			t.Fatal(err)
		}
		sensor.DropLate(300 * time.Millisecond)
		err := op()
		var nc *NotConnectedError
		if !errors.As(err, &nc) || !strings.Contains(err.Error(), "the device ended the connection") {
			t.Errorf("%s as the device went: %v", name, err)
		}
		deadline := time.Now().Add(2 * time.Second)
		for len(h.Connections()) > 0 && time.Now().Before(deadline) {
			time.Sleep(5 * time.Millisecond)
		}
	}
	// A failure while the connection stays is passed on as it is, at once.
	if _, err := h.Connect(ctx, agent, sensorAddr); err != nil {
		t.Fatal(err)
	}
	start := time.Now()
	if _, err := h.Read(ctx, agent, sensorAddr, "", fakedev.BLEUARTTX); err == nil || errors.Is(err, ErrNotConnected) {
		t.Errorf("reading a notify-only characteristic: %v", err)
	}
	if d := time.Since(start); d > 100*time.Millisecond {
		t.Errorf("an ordinary failure took %v", d)
	}
}

// A device that stops answering, as one halted under a debugger, must not
// hold a call until the adapter gives the link up half a minute later.
func TestADeviceThatStopsAnswering(t *testing.T) {
	sensor := fakedev.NewPeripheral("SimSensor", sensorAddr)
	h := newHub(t, sensor)
	h.opWait = 200 * time.Millisecond
	ctx := context.Background()
	if _, err := h.Connect(ctx, agent, sensorAddr); err != nil {
		t.Fatal(err)
	}
	sensor.SetStalled(true)
	start := time.Now()
	err := h.Write(ctx, agent, sensorAddr, "", fakedev.BLEUARTRX, []byte("hi"), false)
	var de *DeviceError
	if !errors.As(err, &de) || !strings.Contains(err.Error(), "gave no answer within 200ms: is it halted, busy or gone?") {
		t.Fatalf("write to a device that does not answer: %v", err)
	}
	if d := time.Since(start); d > 200*time.Millisecond+linkLoss+time.Second {
		t.Fatalf("the write waited %v", d)
	}
	if _, err := h.Read(ctx, agent, sensorAddr, "", fakedev.BLEBatteryLevel); !errors.As(err, &de) {
		t.Fatalf("read: %v", err)
	}
	sensor.SetStalled(false)
	if _, err := h.Read(ctx, agent, sensorAddr, "", fakedev.BLEBatteryLevel); err != nil {
		t.Fatalf("read once it answers again: %v", err)
	}

	// A board that reset gives no answer either, until the adapter learns
	// the link is gone: that is what the caller should hear.
	sensor.SetStalled(true)
	time.AfterFunc(300*time.Millisecond, sensor.Drop)
	_, err = h.Read(ctx, agent, sensorAddr, "", fakedev.BLEBatteryLevel)
	var nc *NotConnectedError
	if !errors.As(err, &nc) || !strings.Contains(err.Error(), "the device ended the connection") {
		t.Fatalf("read as the silent device's link ends: %v", err)
	}
}

// idle collects a burst of notifications in one call.
func TestNotificationsCollectABurst(t *testing.T) {
	sensor := fakedev.NewPeripheral("SimSensor", sensorAddr)
	h := newHub(t, sensor)
	ctx := context.Background()
	if _, err := h.Connect(ctx, agent, sensorAddr); err != nil {
		t.Fatal(err)
	}
	if err := h.Subscribe(ctx, agent, sensorAddr, "", "2a19", true); err != nil {
		t.Fatal(err)
	}
	go func() {
		for i := 0; i < 5; i++ {
			sensor.SetBattery(byte(90 + i))
			time.Sleep(20 * time.Millisecond)
		}
	}()
	page, err := h.Notifications(ctx, agent, sensorAddr, 0, 2*time.Second, 300*time.Millisecond)
	if err != nil || len(page.Items) != 5 || page.Next != 5 {
		t.Fatalf("burst: %+v %v", page, err)
	}
	// Without idle the first one ends the call.
	go func() {
		time.Sleep(20 * time.Millisecond)
		sensor.SetBattery(80)
		sensor.SetBattery(81)
	}()
	page, err = h.Notifications(ctx, agent, sensorAddr, page.Next, 2*time.Second, 0)
	if err != nil || len(page.Items) == 0 {
		t.Fatalf("one: %+v %v", page, err)
	}
	// Nothing new and no waiting returns at once.
	start := time.Now()
	page, _ = h.Notifications(ctx, agent, sensorAddr, 100, 0, time.Second)
	if len(page.Items) != 0 || time.Since(start) > 100*time.Millisecond {
		t.Fatalf("no wait: %+v after %s", page, time.Since(start))
	}
}

func TestClosingTheHubEndsConnections(t *testing.T) {
	sensor := fakedev.NewPeripheral("SimSensor", sensorAddr)
	h := New(fakedev.NewRadio(sensor))
	if _, err := h.Connect(context.Background(), agent, sensorAddr); err != nil {
		t.Fatal(err)
	}
	h.Close()
	if sensor.Connected() {
		t.Fatal("still connected")
	}
	if _, err := h.Connect(context.Background(), agent, sensorAddr); err == nil {
		t.Fatal("connected after closing")
	}
}

func activity(h *Hub, text string) bool {
	events, _ := h.Events().Since(0)
	for _, e := range events {
		if strings.Contains(e.Detail, text) {
			return true
		}
	}
	return false
}

// A removed agent's connections close: nobody could use them as it any
// more. Others', and those of an agent of another hub with the same ID,
// stay.
func TestConnectionsOfAGoneUserClose(t *testing.T) {
	sensor := fakedev.NewPeripheral("SimSensor", sensorAddr)
	watch := fakedev.NewPeripheral("Watch", watchAddr)
	h := newHub(t, sensor, watch)
	ctx := context.Background()
	remoteAgent := agent
	remoteAgent.OriginID, remoteAgent.Origin = "b2b2b2b2b2b2b2b2b2b2b2b2b2b2b2b2", "lab-b"
	if _, err := h.Connect(ctx, agent, sensorAddr); err != nil {
		t.Fatal(err)
	}
	if _, err := h.Connect(ctx, remoteAgent, watchAddr); err != nil {
		t.Fatal(err)
	}
	h.CloseOwnedBy(other, "the user was removed")
	if !sensor.Connected() || !watch.Connected() {
		t.Fatal("another user's removal closed a connection")
	}
	h.CloseOwnedBy(agent, "the agent was removed")
	if sensor.Connected() {
		t.Fatal("the removed agent's connection is still open")
	}
	if !watch.Connected() {
		t.Fatal("the connection of an agent of another hub with that ID closed")
	}
	if n := len(h.Connections()); n != 1 {
		t.Fatalf("%d connections left", n)
	}
}

// slowRadio is a radio whose Connect waits until release is closed.
type slowRadio struct {
	ble.Adapter
	dialing chan struct{} // closed when a Connect has started
	release chan struct{}
}

func (r *slowRadio) Connect(ctx context.Context, address string) (ble.Conn, error) {
	close(r.dialing)
	<-r.release
	return r.Adapter.Connect(ctx, address)
}

// A connection its user was still making when the user was removed or
// renamed is closed as soon as it is made: otherwise it would be owned
// by a name nobody can use. Another user's connection being made stays.
func TestConnectionBeingMadeForAGoneUserCloses(t *testing.T) {
	for _, who := range []target.Actor{agent, other} {
		t.Run(who.Name, func(t *testing.T) {
			sensor := fakedev.NewPeripheral("SimSensor", sensorAddr)
			radio := &slowRadio{Adapter: fakedev.NewRadio(sensor), dialing: make(chan struct{}), release: make(chan struct{})}
			h := New(radio)
			t.Cleanup(h.Close)
			done := make(chan error, 1)
			go func() {
				_, err := h.Connect(context.Background(), who, sensorAddr)
				done <- err
			}()
			<-radio.dialing
			h.CloseOwnedBy(agent, "the user was removed")
			close(radio.release)
			err := <-done
			if who == agent {
				if err == nil || !strings.Contains(err.Error(), "the user was removed") {
					t.Fatalf("connect of the removed user: %v", err)
				}
				if sensor.Connected() || len(h.Connections()) != 0 {
					t.Fatalf("the removed user's connection is open: %v", h.Connections())
				}
				return
			}
			if err != nil || !sensor.Connected() {
				t.Fatalf("another user's connect: %v, connected %v", err, sensor.Connected())
			}
		})
	}
}

// lateRadio is a radio whose connections tell the hub's watcher, the first
// to ask, only on release that they ended: the hub is busy, and the watcher
// has not run yet.
type lateRadio struct {
	ble.Adapter
	release chan struct{}
	conns   []*lateConn
}

func (r *lateRadio) Connect(ctx context.Context, address string) (ble.Conn, error) {
	c, err := r.Adapter.Connect(ctx, address)
	if err != nil {
		return nil, err
	}
	lc := &lateConn{Conn: c, release: r.release}
	r.conns = append(r.conns, lc)
	return lc, nil
}

type lateConn struct {
	ble.Conn
	release chan struct{}
	asked   atomic.Int32
	closed  atomic.Int32
}

func (c *lateConn) Done() <-chan struct{} {
	if c.asked.Add(1) == 1 {
		return c.release
	}
	return c.Conn.Done()
}

func (c *lateConn) Close() error {
	c.closed.Add(1)
	return c.Conn.Close()
}

// A caller may use the device again right after its connection ended,
// before the hub's watcher has run. It must get a new connection, not the
// services of the one that is gone.
func TestConnectingAgainRightAfterTheDeviceEndedTheConnection(t *testing.T) {
	sensor := fakedev.NewPeripheral("SimSensor", sensorAddr)
	radio := &lateRadio{Adapter: fakedev.NewRadio(sensor), release: make(chan struct{})}
	h := New(radio)
	t.Cleanup(h.Close)
	ctx := context.Background()
	connect := func() *lateConn {
		t.Helper()
		if _, err := h.Connect(ctx, agent, sensorAddr); err != nil {
			t.Fatal(err)
		}
		if !sensor.Connected() {
			t.Fatal("Connect returned the connection that had ended")
		}
		c := radio.conns[len(radio.conns)-1]
		for deadline := time.Now().Add(2 * time.Second); c.asked.Load() == 0; time.Sleep(time.Millisecond) {
			if time.Now().After(deadline) {
				t.Fatal("nobody watches the connection")
			}
		}
		return c
	}

	first := connect()
	sensor.Drop()
	second := connect()
	if first == second || first.closed.Load() != 1 {
		t.Errorf("the old connection was closed %d times", first.closed.Load())
	}

	// The same after an operation that found the device gone.
	sensor.Drop()
	_, err := h.Read(ctx, agent, sensorAddr, "", fakedev.BLEBatteryLevel)
	var nc *NotConnectedError
	if !errors.As(err, &nc) || !strings.Contains(err.Error(), "the device ended the connection") {
		t.Errorf("read after the end: %v", err)
	}
	if n := len(h.Connections()); n != 0 {
		t.Errorf("%d connections after the end", n)
	}
	connect()

	// Then the watchers run. Each end is logged once and each connection
	// closed once, whoever noticed.
	close(radio.release)
	for deadline := time.Now().Add(2 * time.Second); len(h.Connections()) > 0 && time.Now().Before(deadline); {
		time.Sleep(time.Millisecond)
	}
	time.Sleep(50 * time.Millisecond)
	for i, c := range radio.conns {
		if n := c.closed.Load(); n != 1 {
			t.Errorf("connection %d was closed %d times", i+1, n)
		}
	}
	ends := 0
	events, _ := h.Events().Since(0)
	for _, e := range events {
		if strings.Contains(e.Detail, "ended the connection") {
			ends++
		}
	}
	if ends != 3 {
		t.Errorf("the end of 3 connections was logged %d times: %v", ends, events)
	}
}
