package relay

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"unsafe"

	"golang.org/x/sys/unix"
)

// The hidraw feature-report requests, HIDIOCSFEATURE(9) and
// HIDIOCGFEATURE(9): read-write direction, type 'H', numbers 6 and 7.
const (
	hidiocSFeature9 = 3<<30 | 9<<16 | 'H'<<8 | 0x06
	hidiocGFeature9 = 3<<30 | 9<<16 | 'H'<<8 | 0x07
)

type hidraw struct{ f *os.File }

func (h hidraw) ioctl(req uintptr, buf []byte) error {
	if len(buf) != 9 {
		return fmt.Errorf("report buffer of %d bytes", len(buf))
	}
	if _, _, errno := unix.Syscall(unix.SYS_IOCTL, h.f.Fd(), req, uintptr(unsafe.Pointer(&buf[0]))); errno != 0 {
		return errno
	}
	return nil
}

func (h hidraw) GetFeature(buf []byte) error { return h.ioctl(hidiocGFeature9, buf) }
func (h hidraw) SetFeature(buf []byte) error { return h.ioctl(hidiocSFeature9, buf) }
func (h hidraw) Close() error                { return h.f.Close() }

// openHID opens every HID relay board. The kernel lists HID devices under
// /sys/class/hidraw with their bus, vendor and product in "uevent".
func openHID() ([]hidDevice, error) {
	nodes, _ := filepath.Glob("/sys/class/hidraw/hidraw*")
	want := fmt.Sprintf(":%08X:%08X", hidVendor, hidProduct)
	var out []hidDevice
	for _, n := range nodes {
		ue, err := os.ReadFile(filepath.Join(n, "device", "uevent"))
		if err != nil {
			continue
		}
		match := false
		for _, line := range strings.Split(string(ue), "\n") {
			if id, ok := strings.CutPrefix(line, "HID_ID="); ok && strings.HasSuffix(strings.ToUpper(strings.TrimSpace(id)), want) {
				match = true
			}
		}
		if !match {
			continue
		}
		dev := "/dev/" + filepath.Base(n)
		f, err := os.OpenFile(dev, os.O_RDWR, 0)
		if err != nil {
			if os.IsPermission(err) {
				return out, fmt.Errorf("no permission to use the USB HID relay at %s; add a udev rule that gives your user access (see docs/power.md)", dev)
			}
			return out, fmt.Errorf("USB HID relay at %s: %w", dev, err)
		}
		out = append(out, hidraw{f})
	}
	return out, nil
}
