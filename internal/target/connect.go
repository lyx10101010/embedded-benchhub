package target

import (
	"context"
	"errors"
	"fmt"
)

// ErrDisconnected means the device's ports are closed until someone
// connects it.
var ErrDisconnected = errors.New("the device is disconnected; connect it first")

// InUseError means another connected device uses a port this one needs.
type InUseError struct {
	// Resource names the port, for example "COM5" or "the J-Link".
	Resource string
	// Device is the device that uses it; empty when the caller may not
	// see that device.
	Device string
}

func (e *InUseError) Error() string {
	return fmt.Sprintf("%s is in use by %s; disconnect it first, or take it over", e.Resource, DeviceName(e.Device))
}

// DeviceName is "device NAME" in messages, or "another device" when name
// is empty because the reader may not see the device.
func DeviceName(name string) string {
	if name == "" {
		return "another device"
	}
	return "device " + name
}

// Connector opens and closes a target's ports. internal/app implements it.
type Connector interface {
	// Connect opens the ports. With takeOver, other devices that use the
	// same ports are disconnected first on behalf of a.
	Connect(a Actor, takeOver bool) error
	// Disconnect closes the ports.
	Disconnect()
	// Connected reports whether the ports are meant to be open.
	Connected() bool
}

// SetConnector lets the target connect and disconnect. A target without
// one is always connected.
func (t *Target) SetConnector(c Connector) {
	t.mu.Lock()
	defer t.mu.Unlock()
	t.connector = c
}

func (t *Target) connectorOf() Connector {
	t.mu.Lock()
	defer t.mu.Unlock()
	return t.connector
}

// Connected reports whether the device is connected.
func (t *Target) Connected() bool {
	c := t.connectorOf()
	return c == nil || c.Connected()
}

// live fails with ErrDisconnected when the device is disconnected.
func (t *Target) live() error {
	if !t.Connected() {
		return ErrDisconnected
	}
	return nil
}

// mayConnect checks Connect and Disconnect: a needs operate access to the
// whole board, the board and every console, since opening or closing the
// ports acts on every console's users. Agents must hold the whole board. People may act while nothing
// on the board is held by anyone else, without taking control, so an AI
// agent can use a board a person connected for it. Nobody may act while
// someone else holds any of it.
func (t *Target) mayConnect(a Actor) error {
	if t.Level(a, "") < LevelOperate && t.consoleGrant(a) == nil {
		return fmt.Errorf("%w: you may only view this device; connecting needs operate on the whole board", ErrForbidden)
	}
	if err := t.mayOperateAll(a); err != nil {
		return err
	}
	if err := t.heldByOther(a); err != nil {
		return err
	}
	if a.Kind != KindHuman && !t.Holds(a, "") {
		return notHolder("")
	}
	t.touch(a)
	return nil
}

// Connect opens the device's ports; see mayConnect for who may.
func (t *Target) Connect(ctx context.Context, a Actor, takeOver bool) error {
	if err := t.mayConnect(a); err != nil {
		return err
	}
	c := t.connectorOf()
	if c == nil || c.Connected() {
		return nil
	}
	if err := c.Connect(a, takeOver); err != nil {
		return err
	}
	t.events.Add(Event{Kind: "connection", Actor: &a, Detail: "connected"})
	return nil
}

// Disconnect closes the device's ports, with the same rules as Connect.
// History stays readable.
func (t *Target) Disconnect(ctx context.Context, a Actor) error {
	if err := t.mayConnect(a); err != nil {
		return err
	}
	end, err := t.beginDisconnect()
	if err != nil {
		return err
	}
	defer end()
	c := t.connectorOf()
	if c == nil || !c.Connected() {
		return nil
	}
	c.Disconnect()
	t.events.Add(Event{Kind: "connection", Actor: &a, Detail: "disconnected"})
	return nil
}

// Yield disconnects the device so that another device can use resource.
// a needs operate access to the whole board but no control of this
// device, and nobody else may hold any of it. A device whose chip a serial
// flash is writing does not yield its port. The timeline does not name
// the other device: some who read this one's may not see it.
func (t *Target) Yield(a Actor, resource string) error {
	if err := t.mayOperateAll(a); err != nil {
		return err
	}
	if err := t.heldByOther(a); err != nil {
		return err
	}
	end, err := t.beginDisconnect()
	if err != nil {
		return err
	}
	defer end()
	c := t.connectorOf()
	if c == nil || !c.Connected() {
		return nil
	}
	c.Disconnect()
	t.events.Add(Event{Kind: "connection", Actor: &a, Detail: fmt.Sprintf("disconnected so that %s can use %s", DeviceName(""), resource)})
	return nil
}
