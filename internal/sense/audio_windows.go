package sense

import (
	"runtime"
	"sync/atomic"
	"syscall"
	"time"
	"unsafe"

	"golang.org/x/sys/windows"
)

// Windows audio and microphone use, per process, from the WASAPI sessions of
// every active device. A session counts while sound really goes through it:
// many apps keep a silent stream open.

var (
	ole32             = windows.NewLazySystemDLL("ole32.dll")
	pCoCreateInstance = ole32.NewProc("CoCreateInstance")
)

var (
	clsidDeviceEnumerator = guid("{BCDE0395-E52F-467C-8E3D-C4579291692E}")
	iidDeviceEnumerator   = guid("{A95664D2-9614-4F35-A746-DE8DB63617E6}")
	iidSessionManager2    = guid("{77AA99A0-1BD6-484F-8BC7-2C654C9A9B6F}")
	iidSessionControl2    = guid("{BFB7FF88-7239-4FC9-8FA2-07C950BE9C6D}")
	iidMeter              = guid("{C02216F6-8C67-4B5B-9D00-D008E73E0064}")
)

func guid(s string) *windows.GUID {
	g, err := windows.GUIDFromString(s)
	if err != nil {
		panic(err)
	}
	return &g
}

// com is a COM interface pointer.
type com struct{ vtbl *[24]uintptr }

// call invokes method i. It returns the HRESULT; 0 is S_OK. Pointers must be
// converted right in the argument list: the directive then keeps them on the
// heap, where they don't move while Windows writes to them.
//
//go:uintptrescapes
func (c *com) call(i int, args ...uintptr) uint32 {
	r, _, _ := syscall.SyscallN(c.vtbl[i], append([]uintptr{uintptr(unsafe.Pointer(c))}, args...)...)
	return uint32(r)
}

func (c *com) release() { c.call(2) }

// out calls a method whose last argument returns an interface. The pointers
// in args belong to package variables, which don't move.
func (c *com) out(i int, args ...uintptr) *com {
	var o *com
	var hr uint32
	switch len(args) {
	case 0:
		hr = c.call(i, uintptr(unsafe.Pointer(&o)))
	case 1:
		hr = c.call(i, args[0], uintptr(unsafe.Pointer(&o)))
	case 2:
		hr = c.call(i, args[0], args[1], uintptr(unsafe.Pointer(&o))) //nolint:gosec // the switch checks the length
	default:
		hr = c.call(i, args[0], args[1], args[2], uintptr(unsafe.Pointer(&o))) //nolint:gosec // the switch checks the length
	}
	if int32(hr) < 0 {
		return nil
	}
	return o
}

func (c *com) query(iid *windows.GUID) *com { return c.out(0, uintptr(unsafe.Pointer(iid))) }

const (
	eRender, eCapture   = 0, 1
	deviceActive        = 1
	clsctxAll           = 0x17
	audioSessionActive  = 1
	audible             = 0.0005 // peak, 0 to 1
	mediaEvery          = 3 * time.Second
	coinitMultithreaded = 0
)

// media polls audio, microphone and camera use on its own thread: a stuck
// audio driver must not stop detection.
type media struct{ latest atomic.Pointer[mediaState] }

type mediaState struct {
	at time.Time
	ev []Evidence
}

func (m *media) run(done <-chan struct{}) {
	runtime.LockOSThread() // COM is set up per thread
	if err := windows.CoInitializeEx(0, coinitMultithreaded); err != nil {
		return
	}
	tick := time.NewTicker(mediaEvery)
	defer tick.Stop()
	for {
		m.latest.Store(&mediaState{time.Now(), append(audioSessions(), cameras()...)})
		select {
		case <-done:
			windows.CoUninitialize()
			return
		case <-tick.C:
		}
	}
}

func (m *media) evidence(now time.Time) []Evidence {
	s := m.latest.Load()
	if s == nil || now.Sub(s.at) > 5*mediaEvery {
		return nil
	}
	return s.ev
}

func audioSessions() []Evidence {
	var enum *com
	if hr, _, _ := pCoCreateInstance.Call(uintptr(unsafe.Pointer(clsidDeviceEnumerator)), 0, clsctxAll,
		uintptr(unsafe.Pointer(iidDeviceEnumerator)), uintptr(unsafe.Pointer(&enum))); int32(hr) < 0 || enum == nil {
		return nil
	}
	defer enum.release()
	var out []Evidence
	for _, flow := range []uintptr{eRender, eCapture} {
		devices := enum.out(3, flow, deviceActive) // EnumAudioEndpoints
		if devices == nil {
			continue
		}
		for i := range devices.count() {
			if dev := devices.out(4, uintptr(i)); dev != nil { // Item
				out = append(out, deviceSessions(dev, flow == eCapture)...)
				dev.release()
			}
		}
		devices.release()
	}
	return out
}

// count is GetCount, method 3 of both collections used here.
func (c *com) count() uint32 {
	var n uint32
	if c.call(3, uintptr(unsafe.Pointer(&n))) != 0 {
		return 0
	}
	return n
}

func deviceSessions(dev *com, capture bool) []Evidence {
	mgr := dev.out(3, uintptr(unsafe.Pointer(iidSessionManager2)), clsctxAll, 0) // Activate
	if mgr == nil {
		return nil
	}
	defer mgr.release()
	list := mgr.out(5) // GetSessionEnumerator
	if list == nil {
		return nil
	}
	defer list.release()
	var out []Evidence
	for i := range list.count() {
		s := list.out(4, uintptr(i)) // GetSession
		if s == nil {
			continue
		}
		if pid, ok := sessionInUse(s, capture); ok {
			ev := Evidence{Kind: KindAudio, PID: pid}
			if capture {
				ev = Evidence{Kind: KindCamera, PID: pid, Detail: "microphone"}
			}
			out = append(out, ev)
		}
		s.release()
	}
	return out
}

func sessionInUse(s *com, capture bool) (pid int, ok bool) {
	var state uint32
	if s.call(3, uintptr(unsafe.Pointer(&state))) != 0 || state != audioSessionActive { // GetState
		return 0, false
	}
	c2 := s.query(iidSessionControl2)
	if c2 == nil {
		return 0, false
	}
	defer c2.release()
	if c2.call(15) == 0 { // IsSystemSoundsSession: dings, not a person
		return 0, false
	}
	var p uint32
	if int32(c2.call(14, uintptr(unsafe.Pointer(&p)))) < 0 || p == 0 { // GetProcessId
		return 0, false
	}
	if capture {
		return int(p), true // muted or quiet, a call is a call
	}
	meter := s.query(iidMeter)
	if meter == nil {
		return int(p), true
	}
	defer meter.release()
	var peak float32
	return int(p), meter.call(3, uintptr(unsafe.Pointer(&peak))) != 0 || peak >= audible // GetPeakValue
}
