//go:build windows || linux

package ble

import (
	"context"
	"encoding/hex"
	"errors"
	"fmt"
	"runtime"
	"sort"
	"sync"
	"time"

	"tinygo.org/x/bluetooth"
)

// Supported says whether this system has Bluetooth LE support.
const Supported = true

// system is the PC's default Bluetooth adapter: WinRT on Windows, BlueZ
// on Linux.
type system struct {
	enableMu sync.Mutex
	enabled  bool

	scanMu sync.Mutex // the adapter runs one scan at a time

	mu    sync.Mutex
	conns map[string]*conn // by address
}

var theSystem = &system{conns: map[string]*conn{}}

// System returns the PC's default Bluetooth adapter. The adapter is not
// touched before its first use.
func System() Adapter { return theSystem }

// on turns the adapter on. It tries again after a failure, so Bluetooth
// that is switched on later works without a restart. The call that
// succeeds stays on a thread of its own for the life of the program:
// Windows ties the Bluetooth runtime to the thread that started it.
func (s *system) on() error {
	s.enableMu.Lock()
	defer s.enableMu.Unlock()
	if s.enabled {
		return nil
	}
	done := make(chan error, 1)
	go func() {
		runtime.LockOSThread()
		a := bluetooth.DefaultAdapter
		a.SetConnectionStateHandler(s.linkChanged)
		err := a.Enable()
		done <- err
		if err == nil {
			select {}
		}
	}()
	if err := <-done; err != nil {
		return fmt.Errorf("Bluetooth adapter: %w (is Bluetooth turned on?)", err)
	}
	s.enabled = true
	return nil
}

// linkChanged ends the connection whose device disconnected.
func (s *system) linkChanged(d bluetooth.Device, st bluetooth.ConnectionState) {
	if st.Connected {
		return
	}
	s.mu.Lock()
	c := s.conns[d.Address.String()]
	s.mu.Unlock()
	if c != nil {
		c.end()
	}
}

func (s *system) Scan(ctx context.Context, d time.Duration) ([]Advert, error) {
	if err := s.on(); err != nil {
		return nil, err
	}
	if d <= 0 {
		d = DefaultScan
	}
	if d > MaxScan {
		d = MaxScan
	}
	if !s.scanMu.TryLock() {
		return nil, errors.New("a Bluetooth scan is already running; try again when it is over")
	}
	defer s.scanMu.Unlock()

	var (
		mu    sync.Mutex
		found = map[string]*Advert{}
	)
	a := bluetooth.DefaultAdapter
	done := make(chan error, 1)
	go func() {
		done <- a.Scan(func(_ *bluetooth.Adapter, r bluetooth.ScanResult) {
			// The result is only valid during this call.
			mu.Lock()
			defer mu.Unlock()
			merge(found, r)
		})
	}()
	timer := time.NewTimer(d)
	defer timer.Stop()
	var scanErr error
	select {
	case scanErr = <-done:
		// Ended on its own: it could not start.
	case <-timer.C:
		_ = a.StopScan()
		scanErr = <-done
	case <-ctx.Done():
		_ = a.StopScan()
		<-done
		return nil, ctx.Err()
	}
	if scanErr != nil {
		return nil, fmt.Errorf("Bluetooth scan: %w (is Bluetooth turned on?)", scanErr)
	}
	mu.Lock()
	defer mu.Unlock()
	out := make([]Advert, 0, len(found))
	for _, adv := range found {
		out = append(out, *adv)
	}
	// Strongest first: the board on the bench is usually the nearest.
	sort.Slice(out, func(i, j int) bool {
		if out[i].RSSI != out[j].RSSI {
			return out[i].RSSI > out[j].RSSI
		}
		return out[i].Address < out[j].Address
	})
	return out, nil
}

// merge adds one scan result to what its device advertised so far: a
// device sends its name and its services in different packets.
func merge(found map[string]*Advert, r bluetooth.ScanResult) {
	addr := r.Address.String()
	adv := found[addr]
	if adv == nil {
		adv = &Advert{Address: addr}
		found[addr] = adv
	}
	adv.RSSI = int(r.RSSI)
	if n := r.LocalName(); n != "" {
		adv.Name = n
	}
	for _, u := range r.ServiceUUIDs() {
		adv.Services = addOnce(adv.Services, uuidOf(u))
	}
	for _, m := range r.ManufacturerData() {
		adv.ManufacturerData = setData(adv.ManufacturerData, fmt.Sprintf("0x%04x", m.CompanyID), m.Data)
	}
	for _, sd := range r.ServiceData() {
		adv.ServiceData = setData(adv.ServiceData, uuidOf(sd.UUID), sd.Data)
	}
}

func addOnce(list []string, s string) []string {
	for _, have := range list {
		if have == s {
			return list
		}
	}
	return append(list, s)
}

func setData(list []Data, id string, b []byte) []Data {
	d := Data{ID: id, Hex: hex.EncodeToString(b)}
	for i := range list {
		if list[i].ID == id {
			list[i] = d
			return list
		}
	}
	return append(list, d)
}

// uuidOf returns a library UUID in this package's form.
func uuidOf(u bluetooth.UUID) string {
	s, err := UUID(u.String())
	if err != nil {
		return u.String()
	}
	return s
}

func (s *system) Connect(ctx context.Context, address string) (Conn, error) {
	addr, err := Address(address)
	if err != nil {
		return nil, err
	}
	if err := s.on(); err != nil {
		return nil, err
	}
	mac, err := bluetooth.ParseMAC(addr)
	if err != nil {
		return nil, err
	}
	s.mu.Lock()
	if s.conns[addr] != nil {
		s.mu.Unlock()
		return nil, fmt.Errorf("%s is already connected", addr)
	}
	c := &conn{sys: s, addr: addr, done: make(chan struct{})}
	// Registered before connecting, so a board that leaves during service
	// discovery is noticed.
	s.conns[addr] = c
	s.mu.Unlock()

	type result struct {
		dev bluetooth.Device
		err error
	}
	res := make(chan result, 1)
	go func() {
		dev, err := bluetooth.DefaultAdapter.Connect(bluetooth.Address{MACAddress: bluetooth.MACAddress{MAC: mac}}, bluetooth.ConnectionParams{})
		if err == nil {
			err = c.discover(dev)
			if err != nil {
				_ = dev.Disconnect()
			}
		}
		res <- result{dev, err}
	}()
	ctx, cancel := context.WithTimeout(ctx, ConnectTimeout)
	defer cancel()
	select {
	case r := <-res:
		if r.err != nil {
			c.end()
			return nil, fmt.Errorf("connecting to %s: %w", addr, r.err)
		}
		c.mu.Lock()
		c.dev, c.open = r.dev, true
		c.mu.Unlock()
		select {
		case <-c.done:
			_ = c.Close()
			return nil, fmt.Errorf("connecting to %s: the board ended the connection at once", addr)
		default:
		}
		return c, nil
	case <-ctx.Done():
		// The attempt cannot be interrupted; hang up when it returns.
		go func() {
			if r := <-res; r.err == nil {
				_ = r.dev.Disconnect()
			}
			c.end()
		}()
		return nil, fmt.Errorf("connecting to %s: no answer within %s; is the board advertising and in range?", addr, ConnectTimeout)
	}
}

// conn is one connection.
type conn struct {
	sys  *system
	addr string

	mu       sync.Mutex
	dev      bluetooth.Device
	open     bool
	services []Service
	chars    [][]*bluetooth.DeviceCharacteristic // like services
	done     chan struct{}
	ended    bool
	hangup   sync.Once
}

// discover reads the board's services and characteristics.
func (c *conn) discover(dev bluetooth.Device) error {
	svcs, err := dev.DiscoverServices(nil)
	if err != nil {
		return fmt.Errorf("listing its services: %w", err)
	}
	var (
		services []Service
		chars    [][]*bluetooth.DeviceCharacteristic
	)
	for _, sv := range svcs {
		found, err := sv.DiscoverCharacteristics(nil)
		if err != nil {
			return fmt.Errorf("listing the characteristics of service %s: %w", uuidOf(sv.UUID()), err)
		}
		s := Service{UUID: uuidOf(sv.UUID())}
		var cs []*bluetooth.DeviceCharacteristic
		for i := range found {
			s.Characteristics = append(s.Characteristics, Characteristic{UUID: uuidOf(found[i].UUID()), Properties: properties(found[i])})
			cs = append(cs, &found[i])
		}
		services = append(services, s)
		chars = append(chars, cs)
	}
	c.mu.Lock()
	c.services, c.chars = services, chars
	c.mu.Unlock()
	return nil
}

// end marks the connection as over and forgets it.
func (c *conn) end() {
	c.mu.Lock()
	if c.ended {
		c.mu.Unlock()
		return
	}
	c.ended = true
	c.mu.Unlock()
	c.sys.mu.Lock()
	if c.sys.conns[c.addr] == c {
		delete(c.sys.conns, c.addr)
	}
	c.sys.mu.Unlock()
	close(c.done)
}

func (c *conn) Services() []Service {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.services
}

func (c *conn) Done() <-chan struct{} { return c.done }

// Close hangs up. It is also how the system's side of a connection the
// board ended is given back, so it always reaches the device, once.
func (c *conn) Close() error {
	c.end()
	c.mu.Lock()
	dev, open := c.dev, c.open
	c.mu.Unlock()
	if !open {
		return nil
	}
	var err error
	c.hangup.Do(func() { err = dev.Disconnect() })
	return err
}

// find returns a characteristic and what the board allows on it.
func (c *conn) find(service, characteristic string) (*bluetooth.DeviceCharacteristic, Characteristic, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.ended {
		return nil, Characteristic{}, errors.New("the Bluetooth connection has ended")
	}
	si, ci, err := Find(c.services, service, characteristic)
	if err != nil {
		return nil, Characteristic{}, err
	}
	return c.chars[si][ci], c.services[si].Characteristics[ci], nil
}

// call runs f, which cannot be interrupted, and gives up waiting for it
// when ctx ends.
func call[T any](ctx context.Context, what string, f func() (T, error)) (T, error) {
	type result struct {
		v   T
		err error
	}
	res := make(chan result, 1)
	go func() {
		v, err := f()
		res <- result{v, err}
	}()
	select {
	case r := <-res:
		if r.err != nil {
			return r.v, &DeviceError{Err: fmt.Errorf("%s: %w", what, r.err)}
		}
		return r.v, nil
	case <-ctx.Done():
		var zero T
		return zero, fmt.Errorf("%s: %w", what, ctx.Err())
	}
}

func (c *conn) Read(ctx context.Context, service, characteristic string) ([]byte, error) {
	ch, info, err := c.find(service, characteristic)
	if err != nil {
		return nil, err
	}
	if !info.Allows(PropRead) {
		return nil, fmt.Errorf("characteristic %s cannot be read (it allows: %v)", info.UUID, info.Properties)
	}
	return call(ctx, "reading "+info.UUID, func() ([]byte, error) {
		buf := make([]byte, 512)
		n, err := ch.Read(buf)
		return buf[:n], err
	})
}

func (c *conn) Write(ctx context.Context, service, characteristic string, data []byte, noResponse bool) error {
	ch, info, err := c.find(service, characteristic)
	if err != nil {
		return err
	}
	need := PropWrite
	if noResponse {
		need = PropWriteNoResponse
	}
	if !info.Allows(need) {
		return fmt.Errorf("characteristic %s does not allow %s (it allows: %v)", info.UUID, need, info.Properties)
	}
	_, err = call(ctx, "writing "+info.UUID, func() (int, error) {
		if noResponse {
			return ch.WriteWithoutResponse(data)
		}
		return ch.Write(data)
	})
	return err
}

func (c *conn) Subscribe(ctx context.Context, service, characteristic string, got func([]byte)) error {
	ch, info, err := c.find(service, characteristic)
	if err != nil {
		return err
	}
	if !info.Allows(PropNotify) && !info.Allows(PropIndicate) {
		return fmt.Errorf("characteristic %s does not notify (it allows: %v)", info.UUID, info.Properties)
	}
	var cb func([]byte)
	if got != nil {
		cb = func(b []byte) {
			// The buffer is reused after this call.
			got(append([]byte(nil), b...))
		}
	}
	_, err = call(ctx, "notifications of "+info.UUID, func() (struct{}, error) {
		return struct{}{}, ch.EnableNotifications(cb)
	})
	return err
}
