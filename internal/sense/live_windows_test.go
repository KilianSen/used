package sense

import (
	"encoding/json"
	"os"
	"slices"
	"strconv"
	"testing"
	"time"
)

// Everything the probe asks Windows for, against the real system.
func TestLive(t *testing.T) {
	p, err := newProbe(Options{})
	if err != nil {
		t.Fatal(err)
	}
	defer p.Close()
	var r Reading
	var slowest time.Duration
	for range 14 {
		start := time.Now()
		if r, err = p.Read(); err != nil {
			t.Fatal(err)
		}
		slowest = max(slowest, time.Since(start))
		time.Sleep(500 * time.Millisecond)
	}
	b, _ := json.Marshal(r)
	t.Logf("slowest read %v\n%s", slowest, b)
	usb, ok := usbDevices()
	t.Logf("usb: %d devices (%v)", len(usb), ok)
	bt, ok := bluetoothDevices()
	paired, _ := deviceIDs("BTHENUM")
	le, _ := deviceIDs("BTHLE")
	t.Logf("bluetooth: %d connected of %d+%d nodes (%v)", len(bt), len(paired), len(le), ok)
	for _, n := range []*pad{{}, {}} {
		x, _ := readXInput(0, n)
		j, _ := readJoystick(0, n)
		t.Logf("controllers: xinput %v, joystick %v", x, j)
	}
}

// Set USED_TEST_SOUND_PID to a process that is playing something.
func TestLiveAudio(t *testing.T) {
	want, _ := strconv.Atoi(os.Getenv("USED_TEST_SOUND_PID"))
	if want == 0 {
		t.Skip("USED_TEST_SOUND_PID not set")
	}
	var m media
	done := make(chan struct{})
	defer close(done)
	go m.run(done)
	for range 40 {
		time.Sleep(250 * time.Millisecond)
		ev := m.evidence(time.Now())
		if slices.ContainsFunc(ev, func(e Evidence) bool { return e.Kind == KindAudio && e.PID == want }) {
			t.Logf("%+v", ev)
			return
		}
	}
	t.Fatalf("process %d plays sound, but wasn't seen: %+v", want, m.evidence(time.Now()))
}
