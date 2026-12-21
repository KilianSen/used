package sense

import (
	"time"
	"unsafe"

	"golang.org/x/sys/windows"
)

// Game controllers don't show up in the input hooks or in GetLastInputInfo.
// XInput covers Xbox-style ones, the old joystick API everything else
// (PlayStation, wheels, sticks). Both work without a window in front.

var (
	xinput          = windows.NewLazySystemDLL("xinput1_4.dll")
	winmm           = windows.NewLazySystemDLL("winmm.dll")
	pXInputGetState = xinput.NewProc("XInputGetState")
	pJoyGetNumDevs  = winmm.NewProc("joyGetNumDevs")
	pJoyGetPosEx    = winmm.NewProc("joyGetPosEx")
)

type xinputState struct {
	Packet         uint32
	Buttons        uint16
	LT, RT         uint8
	LX, LY, RX, RY int16
}

type joyInfoEx struct {
	Size, Flags           uint32
	X, Y, Z, R, U, V      uint32
	Buttons, Pressed, POV uint32
	Reserved1, Reserved2  uint32
}

const (
	joyReturnAll   = 0xff
	controllerPoll = 100 * time.Millisecond // a tap is about this long
	controllerFind = 5 * time.Second        // asking for absent ones is slow
	xinputMaxUsers = 4
	fullAxis       = 65535
)

// watchControllers calls moved for every new controller input.
func watchControllers(done <-chan struct{}, moved func()) {
	type source struct {
		read  func(*pad) (ok, moved bool)
		pad   pad
		there bool
	}
	var all []*source
	if pXInputGetState.Find() == nil {
		for i := range uintptr(xinputMaxUsers) {
			all = append(all, &source{read: func(p *pad) (bool, bool) { return readXInput(i, p) }})
		}
	}
	if pJoyGetPosEx.Find() == nil {
		n, _, _ := pJoyGetNumDevs.Call()
		for i := range min(n, 16) {
			all = append(all, &source{read: func(p *pad) (bool, bool) { return readJoystick(i, p) }})
		}
	}
	var found time.Time
	for {
		wait, look := controllerFind, time.Since(found) >= controllerFind
		if look {
			found = time.Now()
		}
		for _, s := range all {
			if !s.there && !look {
				continue
			}
			ok, m := s.read(&s.pad)
			if s.there = ok; !ok {
				s.pad = pad{} // where it is when it returns isn't input
				continue
			}
			wait = controllerPoll
			if m {
				moved()
			}
		}
		select {
		case <-done:
			return
		case <-time.After(wait):
		}
	}
}

func readXInput(user uintptr, p *pad) (ok, moved bool) {
	var s xinputState
	if r, _, _ := pXInputGetState.Call(user, uintptr(unsafe.Pointer(&s))); r != 0 {
		return false, false
	}
	moved = p.button(uint32(s.Buttons))
	for i, v := range []int16{s.LX, s.LY, s.RX, s.RY} {
		moved = p.axis(i, int64(v), fullAxis) || moved
	}
	moved = p.axis(4, int64(s.LT), 255) || moved
	moved = p.axis(5, int64(s.RT), 255) || moved
	return true, moved
}

func readJoystick(id uintptr, p *pad) (ok, moved bool) {
	s := joyInfoEx{Flags: joyReturnAll}
	s.Size = uint32(unsafe.Sizeof(s))
	if r, _, _ := pJoyGetPosEx.Call(id, uintptr(unsafe.Pointer(&s))); r != 0 {
		return false, false
	}
	moved = p.button(s.Buttons)
	for i, v := range []uint32{s.X, s.Y, s.Z, s.R, s.U, s.V} {
		moved = p.axis(i, int64(v), fullAxis) || moved
	}
	return true, p.axis(6, int64(s.POV&0xffff), 8000) || moved // hundredths of a degree, 65535 = centred
}
