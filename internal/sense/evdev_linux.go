//go:build linux

package sense

import (
	"encoding/binary"
	"errors"
	"iter"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"
	"unsafe"

	"golang.org/x/sys/unix"
)

// evdev watches /dev/input/event* for physical key, button and pointer
// events. Virtual devices (uinput, i.e. software-injected input) and
// sensors that stream constantly (accelerometers, the gyro in a game
// controller) are skipped. Devices come and go (Bluetooth, USB
// re-enumeration after resume, KVM switches), so the directory is rescanned
// every few seconds.

const (
	evdevEventSize = int(unsafe.Sizeof(unix.Timeval{})) + 8 // struct input_event: timeval + type(2) + code(2) + value(4)
	evdevRescan    = 5 * time.Second
)

// From linux/input-event-codes.h.
const (
	evKey, evRel, evAbs = 1, 2, 3

	btnMouse, btnMouseEnd = 0x110, 0x117
	btnTouch, btnTouchEnd = 0x140, 0x14f // finger or pen on the surface, pen buttons

	relHWheel, relDial, relWheel = 0x06, 0x07, 0x08

	inputPropAccelerometer = 6
	absCount               = 0x40
)

type evdev struct {
	last atomic.Int64 // unix nanos of the last event
	in   *rhythm
	mu   sync.Mutex
	open map[string]bool
}

func startEvdev(in *rhythm) (*evdev, error) {
	e := &evdev{in: in, open: map[string]bool{}}
	e.scan()
	go func() {
		for range time.Tick(evdevRescan) {
			e.scan()
		}
	}()
	if e.devices() == 0 {
		return e, errors.New("no readable input devices yet (is the user in the `input` group?)")
	}
	return e, nil
}

// scan opens devices that appeared since the last scan.
func (e *evdev) scan() {
	paths, _ := filepath.Glob("/dev/input/event*")
	for _, path := range paths {
		e.mu.Lock()
		known := e.open[path]
		e.mu.Unlock()
		if known || skipDevice(filepath.Base(path)) {
			continue
		}
		f, err := os.Open(path)
		if err != nil {
			continue
		}
		e.mu.Lock()
		e.open[path] = true
		e.mu.Unlock()
		go e.watch(path, f)
	}
}

func sysInput(name string) string { return "/sys/class/input/" + name + "/device" }

func skipDevice(name string) bool {
	sys := sysInput(name)
	// Virtual devices are software (uinput), except uhid: real Bluetooth
	// keyboards and mice, handled by BlueZ.
	if real, err := filepath.EvalSymlinks(sys); err != nil ||
		strings.Contains(real, "/devices/virtual/") && !strings.Contains(real, "/devices/virtual/misc/uhid/") {
		return true
	}
	return isSensor(readString(sys+"/name"), readString(sys+"/properties"))
}

func isSensor(name, properties string) bool {
	name = strings.ToLower(name)
	return strings.Contains(name, "accel") || strings.Contains(name, "motion sensors") ||
		hasBit(properties, inputPropAccelerometer)
}

// readString reads a small file; "" if it can't.
func readString(path string) string {
	b, _ := os.ReadFile(path)
	return strings.TrimSpace(string(b))
}

// hasBit reads a bitmap as sysfs prints it: hex words of one C long each,
// the highest first, leading zero words left out.
func hasBit(bitmap string, bit int) bool {
	words := strings.Fields(bitmap)
	i := len(words) - 1 - bit/strconv.IntSize
	if i < 0 {
		return false
	}
	w, err := strconv.ParseUint(words[i], 16, 64)
	return err == nil && w>>(bit%strconv.IntSize)&1 == 1
}

func isControllerButton(code int) bool {
	return code >= 0x120 && code <= 0x13f || // joystick, gamepad
		code >= 0x220 && code <= 0x223 || // d-pad
		code >= 0x2c0 && code <= 0x2e7 // extra buttons
}

func isController(keys string) bool {
	for code := 0x120; code <= 0x2e7; code++ {
		if isControllerButton(code) && hasBit(keys, code) {
			return true
		}
	}
	return false
}

type inputEvent struct {
	typ, code uint16
	value     int32
}

func decodeEvents(buf []byte) iter.Seq[inputEvent] {
	return func(yield func(inputEvent) bool) {
		for ; len(buf) >= evdevEventSize; buf = buf[evdevEventSize:] {
			b := buf[evdevEventSize-8:]
			if !yield(inputEvent{
				typ:   binary.NativeEndian.Uint16(b),
				code:  binary.NativeEndian.Uint16(b[2:]),
				value: int32(binary.NativeEndian.Uint32(b[4:])),
			}) {
				return
			}
		}
	}
}

// inputDevice sorts the events of one device.
type inputDevice struct {
	controller bool
	pad        pad
	spans      map[int]int64 // range of each axis; controllers only
	touched    bool          // a touch was counted in this report
}

// event says whether ev is input, and of which kind. n is 0 for input that
// isn't a new press: a release, or a touch that was already counted.
func (d *inputDevice) event(ev inputEvent) (k inputKind, n int, ok bool) {
	code := int(ev.code)
	switch ev.typ {
	case 0: // EV_SYN: end of a report
		d.touched = false
	case evKey:
		if ev.value == 2 { // autorepeat: a book on the keyboard
			return 0, 0, false
		}
		n = int(ev.value)
		switch {
		case isControllerButton(code):
			return inputController, n, true
		case code >= btnMouse && code <= btnMouseEnd:
			return inputClick, n, true
		case code >= btnTouch && code <= btnTouchEnd:
			if d.touched { // one contact sets several of these
				n = 0
			}
			d.touched = d.touched || n > 0
			return inputClick, n, true
		}
		return inputKey, n, true
	case evRel:
		switch code {
		case relWheel, relHWheel, relDial:
			return inputClick, 1, true
		}
		// The high-resolution wheel comes on top of the plain one, so it
		// goes with the movement.
		return inputMotion, 1, true
	case evAbs:
		if !d.controller {
			return inputMotion, 1, true
		}
		span, known := d.spans[code]
		return inputController, 1, known && d.pad.axis(code, int64(ev.value), span)
	}
	return 0, 0, false
}

func newInputDevice(name string, f *os.File) *inputDevice {
	caps := sysInput(name) + "/capabilities/"
	d := &inputDevice{controller: isController(readString(caps + "key"))}
	if !d.controller {
		return d
	}
	d.spans = map[int]int64{}
	axes := readString(caps + "abs")
	for code := range absCount {
		if !hasBit(axes, code) {
			continue
		}
		if value, span, ok := absInfo(f, code); ok {
			d.spans[code] = span
			d.pad.axis(code, value, span) // where it rests now
		}
	}
	return d
}

// absInfo asks for an axis's position and range (EVIOCGABS).
func absInfo(f *os.File, code int) (value, span int64, ok bool) {
	var info struct{ Value, Min, Max, Fuzz, Flat, Resolution int32 }
	req := 2<<30 | unsafe.Sizeof(info)<<16 | 'E'<<8 | uintptr(0x40+code) // _IOR('E', 0x40+code, info)
	c, err := f.SyscallConn()
	if err != nil {
		return 0, 0, false
	}
	var errno unix.Errno
	err = c.Control(func(fd uintptr) {
		_, _, errno = unix.Syscall(unix.SYS_IOCTL, fd, req, uintptr(unsafe.Pointer(&info)))
	})
	return int64(info.Value), int64(info.Max) - int64(info.Min), err == nil && errno == 0
}

func (e *evdev) watch(path string, f *os.File) {
	defer func() {
		f.Close()
		e.mu.Lock()
		delete(e.open, path) // gone (unplugged); a rescan reopens it if it returns
		e.mu.Unlock()
	}()
	d := newInputDevice(filepath.Base(path), f)
	buf := make([]byte, evdevEventSize*64)
	for {
		n, err := f.Read(buf)
		if err != nil {
			return
		}
		now := time.Now()
		for ev := range decodeEvents(buf[:n]) {
			if k, count, ok := d.event(ev); ok {
				e.in.add(k, count, now)
				e.last.Store(now.UnixNano())
			}
		}
	}
}

func (e *evdev) devices() int {
	e.mu.Lock()
	defer e.mu.Unlock()
	return len(e.open)
}

// usable: we watch at least one device, so silence means nobody is typing.
func (e *evdev) usable() bool { return e != nil && e.devices() > 0 }

func (e *evdev) seen() bool          { return e.last.Load() != 0 }
func (e *evdev) idle() time.Duration { return time.Since(time.Unix(0, e.last.Load())) }

// read fills in idle time and rhythm. Both or neither: with idle time from
// elsewhere, "no keys pressed" would cast doubt on input evdev can't see.
func (e *evdev) read(r *Reading) bool {
	if !e.usable() || !e.seen() {
		return false
	}
	r.Idle, r.Source, r.Input = e.idle(), SourceHID, e.in.last(r.At)
	return true
}
