//go:build linux

package sense

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"time"
)

// evdev watches /dev/input/event* for physical key, button and pointer
// events. Virtual devices (uinput, i.e. software-injected input) and
// sensors that stream constantly (accelerometers) are skipped. Devices come
// and go (Bluetooth, USB re-enumeration after resume, KVM switches), so the
// directory is rescanned every few seconds.

const (
	evdevEventSize = 24 // struct input_event on 64-bit: timeval(16) + type(2) + code(2) + value(4)
	evdevRescan    = 5 * time.Second
)

type evdev struct {
	last atomic.Int64 // unix nanos of the last event
	mu   sync.Mutex
	open map[string]bool
}

func startEvdev() (*evdev, error) {
	e := &evdev{open: map[string]bool{}}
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

func skipDevice(name string) bool {
	sys := "/sys/class/input/" + name + "/device"
	// Virtual devices are software (uinput), except uhid: real Bluetooth
	// keyboards and mice, handled by BlueZ.
	if real, err := filepath.EvalSymlinks(sys); err != nil ||
		strings.Contains(real, "/devices/virtual/") && !strings.Contains(real, "/devices/virtual/misc/uhid/") {
		return true
	}
	label, _ := os.ReadFile(sys + "/name")
	return strings.Contains(strings.ToLower(string(label)), "accel")
}

func (e *evdev) watch(path string, f *os.File) {
	defer func() {
		f.Close()
		e.mu.Lock()
		delete(e.open, path) // gone (unplugged); a rescan reopens it if it returns
		e.mu.Unlock()
	}()
	buf := make([]byte, evdevEventSize*64)
	for {
		n, err := f.Read(buf)
		if err != nil {
			return
		}
		for off := 0; off+evdevEventSize <= n; off += evdevEventSize {
			switch buf[off+16] { // event type (low byte, little-endian)
			case 1, 2, 3: // EV_KEY, EV_REL, EV_ABS
				e.last.Store(time.Now().UnixNano())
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
