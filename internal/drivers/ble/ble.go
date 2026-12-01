// Package ble uses the bench PC's Bluetooth adapter as a Bluetooth LE
// central: it scans for advertising boards, connects to one and reads,
// writes and subscribes to its GATT characteristics.
//
// Pairing is not supported, so characteristics that need an encrypted link
// cannot be used.
package ble

import (
	"context"
	"encoding/hex"
	"errors"
	"fmt"
	"strings"
	"time"
)

// Characteristic properties.
const (
	PropRead            = "read"
	PropWrite           = "write"
	PropWriteNoResponse = "write_without_response"
	PropNotify          = "notify"
	PropIndicate        = "indicate"
)

// Scan time limits.
const (
	DefaultScan = 5 * time.Second
	MaxScan     = 30 * time.Second
)

// ConnectTimeout bounds one connection attempt.
const ConnectTimeout = 15 * time.Second

// ErrUnsupported means this build has no Bluetooth support for its system.
var ErrUnsupported = errors.New("Bluetooth is supported on Windows and Linux only")

// DeviceError is an operation that went out to the device and failed on
// the way or there, as opposed to one refused before it was sent (no such
// characteristic). A device that has just gone away fails this way, often
// before the adapter reports the connection ended.
type DeviceError struct{ Err error }

func (e *DeviceError) Error() string { return e.Err.Error() }

func (e *DeviceError) Unwrap() error { return e.Err }

// Data is a value from an advertisement with the ID it belongs to.
type Data struct {
	// ID is a company identifier such as "0x004c" for manufacturer data,
	// or a service UUID for service data.
	ID  string `json:"id"`
	Hex string `json:"hex"`
}

// Advert is what one nearby device advertised during a scan.
type Advert struct {
	Address string `json:"address"`
	Name    string `json:"name,omitempty"`
	// RSSI is the signal strength in dBm of the last advertisement heard.
	RSSI             int      `json:"rssi"`
	Services         []string `json:"services,omitempty"`
	ManufacturerData []Data   `json:"manufacturer_data,omitempty"`
	ServiceData      []Data   `json:"service_data,omitempty"`
}

// Characteristic is one characteristic of a service.
type Characteristic struct {
	UUID string
	// Properties is nil when the system does not tell them.
	Properties []string
}

// Service is one GATT service.
type Service struct {
	UUID            string
	Characteristics []Characteristic
}

// Conn is an open connection to a peripheral. A characteristic is named by
// its UUID, and by its service's when that is not enough; service may be
// empty. UUIDs may be given short ("2a19") or in full.
type Conn interface {
	Services() []Service
	Read(ctx context.Context, service, characteristic string) ([]byte, error)
	Write(ctx context.Context, service, characteristic string, data []byte, noResponse bool) error
	// Subscribe turns notifications on, calling got for each, or off when
	// got is nil.
	Subscribe(ctx context.Context, service, characteristic string, got func([]byte)) error
	// Done is closed when the connection ends, by either side.
	Done() <-chan struct{}
	Close() error
}

// Adapter is a Bluetooth adapter in the central role.
type Adapter interface {
	// Scan listens for d and returns each advertising device once.
	Scan(ctx context.Context, d time.Duration) ([]Advert, error)
	// Connect connects to the device with the given address and
	// discovers its services.
	Connect(ctx context.Context, address string) (Conn, error)
}

// baseSuffix ends every UUID made from a 16- or 32-bit one.
const baseSuffix = "-0000-1000-8000-00805f9b34fb"

// UUID returns s in the form used everywhere here: four hex digits for a
// 16-bit Bluetooth UUID ("2a19"), else the full lower-case form. It accepts
// "2a19", "0x2A19" and the full form.
func UUID(s string) (string, error) {
	u := strings.ToLower(strings.TrimSpace(s))
	u = strings.TrimPrefix(u, "0x")
	bad := fmt.Errorf("bad UUID %q: use a short one like 2a19 or a full one like 6e400001-b5a3-f393-e0a9-e50e24dcca9e", s)
	switch len(u) {
	case 4, 8:
		if _, err := hex.DecodeString(u); err != nil {
			return "", bad
		}
		if len(u) == 8 {
			u += baseSuffix
		}
	case 36:
		if u[8] != '-' || u[13] != '-' || u[18] != '-' || u[23] != '-' {
			return "", bad
		}
		if _, err := hex.DecodeString(strings.ReplaceAll(u, "-", "")); err != nil {
			return "", bad
		}
	default:
		return "", bad
	}
	if len(u) == 36 && strings.HasPrefix(u, "0000") && strings.HasSuffix(u, baseSuffix) {
		u = u[4:8]
	}
	return u, nil
}

// Address returns a device address in the form "C0:11:22:33:44:55". It
// accepts lower case and "-" between the bytes.
func Address(s string) (string, error) {
	a := strings.ToUpper(strings.ReplaceAll(strings.TrimSpace(s), "-", ":"))
	parts := strings.Split(a, ":")
	if len(parts) != 6 {
		return "", fmt.Errorf("bad Bluetooth address %q: use the form C0:11:22:33:44:55", s)
	}
	for _, p := range parts {
		if len(p) != 2 {
			return "", fmt.Errorf("bad Bluetooth address %q: use the form C0:11:22:33:44:55", s)
		}
		if _, err := hex.DecodeString(p); err != nil {
			return "", fmt.Errorf("bad Bluetooth address %q: use the form C0:11:22:33:44:55", s)
		}
	}
	return a, nil
}

// Find returns the indexes of a characteristic in services. An empty
// service searches all of them, and fails when two have the
// characteristic.
func Find(services []Service, service, characteristic string) (si, ci int, err error) {
	want, err := UUID(characteristic)
	if err != nil {
		return 0, 0, err
	}
	in := ""
	if strings.TrimSpace(service) != "" {
		if in, err = UUID(service); err != nil {
			return 0, 0, err
		}
	}
	found := 0
	var all []string
	for i, s := range services {
		if in != "" && s.UUID != in {
			continue
		}
		for j, c := range s.Characteristics {
			all = append(all, c.UUID)
			if c.UUID == want {
				if found == 0 {
					si, ci = i, j
				}
				found++
			}
		}
	}
	switch {
	case found == 1:
		return si, ci, nil
	case found > 1:
		return 0, 0, fmt.Errorf("characteristic %s is in %d services: name the service too", want, found)
	case in != "" && all == nil:
		return 0, 0, fmt.Errorf("the board has no service %s", in)
	default:
		return 0, 0, fmt.Errorf("the board has no characteristic %s (it has: %s)", want, strings.Join(all, ", "))
	}
}

// Allows says whether a characteristic's properties allow prop. Unknown
// properties allow everything: the board then answers itself.
func (c Characteristic) Allows(prop string) bool {
	if c.Properties == nil {
		return true
	}
	for _, p := range c.Properties {
		if p == prop {
			return true
		}
	}
	return false
}
