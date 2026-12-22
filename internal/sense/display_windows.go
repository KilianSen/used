package sense

import (
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"unsafe"

	"golang.org/x/sys/windows"
)

// Windows reports the state of the display and the lid when we subscribe,
// and then every change.

var (
	powrprof               = windows.NewLazySystemDLL("powrprof.dll")
	cfgmgr32               = windows.NewLazySystemDLL("cfgmgr32.dll")
	pPowerRegister         = powrprof.NewProc("PowerSettingRegisterNotification")
	pGetDeviceIDList       = cfgmgr32.NewProc("CM_Get_Device_ID_ListW")
	pGetDeviceIDListSize   = cfgmgr32.NewProc("CM_Get_Device_ID_List_SizeW")
	pLocateDevNode         = cfgmgr32.NewProc("CM_Locate_DevNodeW")
	pGetDevNodeProperty    = cfgmgr32.NewProc("CM_Get_DevNode_PropertyW")
	guidConsoleDisplay     = guid("{6FE69556-704A-47A0-8F24-C28D936FDA47}")
	guidLid                = guid("{BA3E0F4D-B817-4094-A2D1-D56379E6A0F3}")
	powerOnce              sync.Once
	displayState, lidState atomic.Int32 // the reported value + 1; 0 = not known
)

type powerSetting struct {
	Setting windows.GUID
	Length  uint32
	Data    uint32
}

type powerSubscribe struct{ Callback, Context uintptr }

func watchPower() {
	powerOnce.Do(func() { // the subscription lasts as long as the process
		if pPowerRegister.Find() != nil {
			return
		}
		sub := &powerSubscribe{Callback: windows.NewCallback(func(_, _ uintptr, s *powerSetting) uintptr {
			if s != nil && s.Length >= 4 {
				switch s.Setting {
				case *guidConsoleDisplay:
					displayState.Store(int32(s.Data) + 1)
				case *guidLid:
					lidState.Store(int32(s.Data) + 1)
				}
			}
			return 0
		})}
		for _, g := range []*windows.GUID{guidConsoleDisplay, guidLid} {
			const deviceNotifyCallback = 2
			var h uintptr
			pPowerRegister.Call(uintptr(unsafe.Pointer(g)), deviceNotifyCallback, uintptr(unsafe.Pointer(sub)), uintptr(unsafe.Pointer(&h)))
		}
	})
}

func display() string {
	if s := displayState.Load(); s != 0 {
		return onOff(s != 1) // 0 off, 1 on, 2 dimmed
	}
	return ""
}

func lid() string {
	if s := lidState.Load(); s != 0 {
		return openClosed(s != 1)
	}
	return ""
}

// usbDevices lists the USB devices plugged in now.
func usbDevices() ([]string, bool) {
	ids, ok := deviceIDs("USB")
	return slices.DeleteFunc(ids, func(id string) bool {
		return strings.Contains(id, "&MI_") // functions of a device already listed
	}), ok
}

// bluetoothDevices lists the paired devices connected now. Windows keeps
// paired ones "present" all the time; a property says if they're connected.
func bluetoothDevices() ([]string, bool) {
	classic, ok1 := deviceIDs("BTHENUM")
	le, ok2 := deviceIDs("BTHLE")
	return slices.DeleteFunc(append(classic, le...), func(id string) bool {
		return !strings.Contains(id, `\DEV_`) || !connected(id) // the rest are services of a device
	}), ok1 || ok2
}

type devPropKey struct {
	Fmtid windows.GUID
	ID    uint32
}

var devpkeyIsConnected = &devPropKey{*guid("{83DA6326-97A6-4088-9453-A1923F573B29}"), 15}

func connected(id string) bool {
	name, err := windows.UTF16PtrFromString(id)
	if err != nil {
		return false
	}
	var node, typ uint32
	if r, _, _ := pLocateDevNode.Call(uintptr(unsafe.Pointer(&node)), uintptr(unsafe.Pointer(name)), 0); r != 0 {
		return false
	}
	const devpropBoolean = 0x11
	var v [4]byte
	n := uint32(len(v))
	r, _, _ := pGetDevNodeProperty.Call(uintptr(node), uintptr(unsafe.Pointer(devpkeyIsConnected)),
		uintptr(unsafe.Pointer(&typ)), uintptr(unsafe.Pointer(&v[0])), uintptr(unsafe.Pointer(&n)), 0)
	return r == 0 && typ == devpropBoolean && v[0] != 0
}

// deviceIDs lists the present devices of one bus.
func deviceIDs(bus string) ([]string, bool) {
	const enumerator, present = 0x1, 0x100
	filter, _ := windows.UTF16PtrFromString(bus)
	var n uint32
	if r, _, _ := pGetDeviceIDListSize.Call(uintptr(unsafe.Pointer(&n)), uintptr(unsafe.Pointer(filter)), enumerator|present); r != 0 || n == 0 {
		return nil, false
	}
	buf := make([]uint16, n+256) // one more may turn up in between
	if r, _, _ := pGetDeviceIDList.Call(uintptr(unsafe.Pointer(filter)), uintptr(unsafe.Pointer(&buf[0])), uintptr(len(buf)), enumerator|present); r != 0 {
		return nil, false
	}
	var out []string
	for len(buf) > 0 && buf[0] != 0 { // strings one after another, then an empty one
		end := slices.Index(buf, 0)
		if end < 0 {
			break
		}
		out = append(out, windows.UTF16ToString(buf[:end]))
		buf = buf[end+1:]
	}
	return out, true
}
