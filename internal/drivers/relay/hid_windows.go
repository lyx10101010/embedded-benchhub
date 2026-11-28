package relay

import (
	"fmt"
	"strings"
	"unsafe"

	"golang.org/x/sys/windows"
)

var (
	hidDLL            = windows.NewLazySystemDLL("hid.dll")
	procHidGetFeature = hidDLL.NewProc("HidD_GetFeature")
	procHidSetFeature = hidDLL.NewProc("HidD_SetFeature")
	// hidInterface is GUID_DEVINTERFACE_HID.
	hidInterface = windows.GUID{Data1: 0x4D1E55B2, Data2: 0xF16F, Data3: 0x11CF, Data4: [8]byte{0x88, 0xCB, 0x00, 0x11, 0x11, 0x00, 0x00, 0x30}}
)

type hidHandle struct{ h windows.Handle }

func (d hidHandle) call(p *windows.LazyProc, buf []byte) error {
	if len(buf) != 9 {
		return fmt.Errorf("report buffer of %d bytes", len(buf))
	}
	if ok, _, err := p.Call(uintptr(d.h), uintptr(unsafe.Pointer(&buf[0])), uintptr(len(buf))); ok == 0 {
		return err
	}
	return nil
}

func (d hidHandle) GetFeature(buf []byte) error { return d.call(procHidGetFeature, buf) }
func (d hidHandle) SetFeature(buf []byte) error { return d.call(procHidSetFeature, buf) }
func (d hidHandle) Close() error                { return windows.CloseHandle(d.h) }

// openHID opens every HID relay board. Windows names each HID device
// interface with its vendor and product ID in the path.
func openHID() ([]hidDevice, error) {
	paths, err := windows.CM_Get_Device_Interface_List("", &hidInterface, windows.CM_GET_DEVICE_INTERFACE_LIST_PRESENT)
	if err != nil {
		return nil, fmt.Errorf("cannot list USB HID devices: %w", err)
	}
	want := fmt.Sprintf("vid_%04x&pid_%04x", hidVendor, hidProduct)
	var out []hidDevice
	for _, p := range paths {
		if !strings.Contains(strings.ToLower(p), want) {
			continue
		}
		name, err := windows.UTF16PtrFromString(p)
		if err != nil {
			continue
		}
		h, err := windows.CreateFile(name, windows.GENERIC_READ|windows.GENERIC_WRITE,
			windows.FILE_SHARE_READ|windows.FILE_SHARE_WRITE, nil, windows.OPEN_EXISTING, 0, 0)
		if err != nil {
			return out, fmt.Errorf("USB HID relay: %w", err)
		}
		out = append(out, hidHandle{h})
	}
	return out, nil
}
