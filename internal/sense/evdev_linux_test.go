//go:build linux

package sense

import (
	"encoding/binary"
	"slices"
	"testing"
	"time"
)

func rawEvent(ev inputEvent) []byte {
	b := make([]byte, evdevEventSize)
	t := b[evdevEventSize-8:]
	binary.NativeEndian.PutUint16(t, ev.typ)
	binary.NativeEndian.PutUint16(t[2:], ev.code)
	binary.NativeEndian.PutUint32(t[4:], uint32(ev.value))
	return b
}

func TestDecodeEvents(t *testing.T) {
	want := []inputEvent{{evKey, 30, 1}, {evRel, 0, -5}, {evAbs, 0x3d, 70000}, {}}
	var buf []byte
	for _, ev := range want {
		buf = append(buf, rawEvent(ev)...)
	}
	buf = append(buf, 1, 2, 3) // half an event
	if got := slices.Collect(decodeEvents(buf)); !slices.Equal(got, want) {
		t.Errorf("got %v, want %v", got, want)
	}
}

func TestInputDeviceEvent(t *testing.T) {
	type result struct {
		k  inputKind
		n  int
		ok bool
	}
	none := result{}
	for _, tc := range []struct {
		name string
		ev   inputEvent
		want result
	}{
		{"key", inputEvent{evKey, 30, 1}, result{inputKey, 1, true}},
		{"key repeat", inputEvent{evKey, 30, 2}, none},
		{"key release", inputEvent{evKey, 30, 0}, result{inputKey, 0, true}},
		{"left button", inputEvent{evKey, 0x110, 1}, result{inputClick, 1, true}},
		{"touch", inputEvent{evKey, 0x14a, 1}, result{inputClick, 1, true}},
		{"gamepad A", inputEvent{evKey, 0x130, 1}, result{inputController, 1, true}},
		{"d-pad button", inputEvent{evKey, 0x220, 1}, result{inputController, 1, true}},
		{"movement", inputEvent{evRel, 0, 3}, result{inputMotion, 1, true}},
		{"wheel", inputEvent{evRel, relWheel, -1}, result{inputClick, 1, true}},
		{"wheel, high resolution", inputEvent{evRel, 0x0b, -120}, result{inputMotion, 1, true}},
		{"tablet position", inputEvent{evAbs, 0, 500}, result{inputMotion, 1, true}},
		{"end of report", inputEvent{}, none},
		{"scan code", inputEvent{4, 4, 0x70004}, none},
		{"lid", inputEvent{5, 0, 1}, none},
	} {
		var d inputDevice
		k, n, ok := d.event(tc.ev)
		if got := (result{k, n, ok}); got != tc.want {
			t.Errorf("%s: got %v, want %v", tc.name, got, tc.want)
		}
	}
}

func TestTouchCountsOncePerReport(t *testing.T) {
	var d inputDevice
	total := 0
	finger := []inputEvent{{evAbs, 0x39, 7}, {evKey, 0x14a, 1}, {evKey, 0x145, 1}, {}, {evKey, 0x14a, 0}, {evKey, 0x145, 0}, {}}
	for _, ev := range append(finger, finger...) {
		if k, n, _ := d.event(ev); k == inputClick {
			total += n
		}
	}
	if total != 2 {
		t.Errorf("two touches counted as %d", total)
	}
}

func TestControllerAxes(t *testing.T) {
	d := inputDevice{controller: true, spans: map[int]int64{0: 65535, 0x10: 2}}
	d.pad.axis(0, 300, 65535)
	d.pad.axis(0x10, 0, 2)
	for _, tc := range []struct {
		name  string
		code  uint16
		value int32
		want  bool
	}{
		{"drift", 0, 900, false},
		{"drift back", 0, -700, false},
		{"stick pushed", 0, 20000, true},
		{"hat left", 0x10, -1, true},
		{"hat released", 0x10, 0, true},
		{"axis of unknown range", 5, 9999, false},
	} {
		k, _, ok := d.event(inputEvent{evAbs, tc.code, tc.value})
		if ok != tc.want || k != inputController {
			t.Errorf("%s: kind %v, input %t, want %t", tc.name, k, ok, tc.want)
		}
	}
}

func TestCapabilities(t *testing.T) {
	if 32<<(^uint(0)>>63) != 64 {
		t.Skip("the bitmaps below are from a 64-bit kernel")
	}
	const (
		keyboard  = "1000000000007 ff9f207ac14057ff febeffdfffefffff fffffffffffffffe"
		mouse     = "ff0000 0 0 0 0"
		xbox      = "7cdb000000000000 0 0 0 0"
		dualsense = "7fdb000000000000 0 0 0 0"
	)
	for keys, want := range map[string]bool{keyboard: false, mouse: false, xbox: true, dualsense: true, "": false, "0": false} {
		if got := isController(keys); got != want {
			t.Errorf("isController(%q) = %t", keys, got)
		}
	}
	if !hasBit(mouse, btnMouse) || hasBit(mouse, btnMouse-1) || hasBit("junk", 0) || !hasBit("1", 0) || hasBit("1", 64) {
		t.Error("hasBit reads the wrong bit")
	}
}

func TestIsSensor(t *testing.T) {
	for _, tc := range []struct {
		name, properties string
		want             bool
	}{
		{"Sony Interactive Entertainment DualSense Wireless Controller Motion Sensors", "40", true},
		{"Wireless Controller Motion Sensors", "0", true},
		{"Some IIO thing", "40", true},
		{"ST LIS3LV02DL Accelerometer", "0", true},
		{"DualSense Wireless Controller", "0", false},
		{"SynPS/2 Synaptics TouchPad", "5", false},
	} {
		if got := isSensor(tc.name, tc.properties); got != tc.want {
			t.Errorf("isSensor(%q, %q) = %t", tc.name, tc.properties, got)
		}
	}
}

func TestEvdevReadNeedsInputSeen(t *testing.T) {
	now := time.Now()
	e := &evdev{in: &rhythm{}, open: map[string]bool{"/dev/input/event0": true}}
	r := Reading{At: now}
	if e.read(&r) || r.Input != nil {
		t.Error("claims to know the input before any came")
	}
	e.in.add(inputKey, 2, now)
	e.last.Store(now.UnixNano())
	if !e.read(&r) || r.Source != SourceHID || r.Input == nil || r.Input.Keys != 2 {
		t.Errorf("got %+v, %+v", r, r.Input)
	}
}
