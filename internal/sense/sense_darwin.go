//go:build darwin

package sense

import (
	"time"

	"github.com/KilianSen/used/internal/macos"
)

// macOS: everything goes through CoreGraphics / IOKit / CoreFoundation via
// purego, so the binary stays cgo-free and needs no permission prompts.

const (
	cgHIDSystemState = 1          // kCGEventSourceStateHIDSystemState: hardware events only
	cgAnyInputEvent  = 0xFFFFFFFF // kCGAnyInputEventType

	cgOnScreenOnly   = 1 << 0 // kCGWindowListOptionOnScreenOnly
	cgExcludeDesktop = 1 << 4 // kCGWindowListExcludeDesktopElements
	cgNormalWindow   = 0      // the layer of ordinary windows; menus, Dock, … are on others
	cgNoWindow       = 0      // kCGNullWindowID
	cgNoDisplay      = 0      // kCGNullDirectDisplay
)

// Assertion types that mean "someone is looking at the screen".
// UserIsActive is deliberately absent: any app can declare it.
var displayAssertions = map[string]bool{
	"PreventUserIdleDisplaySleep": true,
	"NoDisplaySleepAssertion":     true,
}

type darwinProbe struct {
	secondsSince   func(state int32, event uint32) float64
	sessionDict    func() uintptr
	counter        func(state int32, event uint32) uint32
	copyAssertions func(out *uintptr) int32
	mainDisplay    func() uint32
	displayAsleep  func(display uint32) int32
	displayOnline  func(display uint32) int32
	windows        func(options, relativeTo uint32) uintptr
	audio          *coreAudio
	registry       *registry
	devices, radio arrivals

	in    rhythm
	input inputCounters
	front foreground
	ssh   terminals

	keyLocked, keyOnConsole, keyType, keyName, keyLayer, keyOwner uintptr
}

func newProbe(Options) (Probe, error) {
	if err := macos.Load(); err != nil {
		return nil, err
	}
	reg := newRegistry()
	p := &darwinProbe{audio: newCoreAudio(), registry: reg,
		devices: arrivals{kind: KindDevice, list: reg.usbDevices}, radio: arrivals{kind: KindBluetooth, list: reg.bluetoothDevices}}
	macos.Func(&p.secondsSince, macos.CoreGraphics, "CGEventSourceSecondsSinceLastEventType")
	macos.Func(&p.counter, macos.CoreGraphics, "CGEventSourceCounterForEventType")
	macos.Func(&p.mainDisplay, macos.CoreGraphics, "CGMainDisplayID")
	macos.Func(&p.displayAsleep, macos.CoreGraphics, "CGDisplayIsAsleep")
	macos.Func(&p.displayOnline, macos.CoreGraphics, "CGDisplayIsOnline")
	macos.Func(&p.windows, macos.CoreGraphics, "CGWindowListCopyWindowInfo")
	macos.Func(&p.sessionDict, macos.CoreGraphics, "CGSessionCopyCurrentDictionary")
	macos.Func(&p.copyAssertions, macos.IOKit, "IOPMCopyAssertionsByProcess")

	p.keyLocked = macos.Str("CGSSessionScreenIsLocked")
	p.keyOnConsole = macos.Str("kCGSSessionOnConsoleKey")
	p.keyType = macos.Str("AssertType")
	p.keyName = macos.Str("AssertName")
	p.keyLayer = macos.Str("kCGWindowLayer")
	p.keyOwner = macos.Str("kCGWindowOwnerPID")
	return p, nil
}

func (p *darwinProbe) Read() (Reading, error) {
	defer macos.Pool()()
	now := time.Now()
	r := Reading{
		At:     now,
		Idle:   time.Duration(p.secondsSince(cgHIDSystemState, cgAnyInputEvent) * float64(time.Second)),
		Source: SourceHID,
		Locked: p.locked(),
	}
	// After the idle time: whatever that saw, the counters have too.
	r.Input = p.input.poll(p.counts(), now.Add(-r.Idle), time.Now(), &p.in)
	r.Display, r.Lid = p.display(), p.registry.lid()
	r.Terminal, r.Shell = p.ssh.read(now)
	r.Evidence = append(p.assertions(), p.audio.evidence()...)
	if !r.Locked {
		r.Evidence = append(r.Evidence, p.front.observe(p.frontPID(), now, &p.in, cpuSeconds)...)
	}
	r.Evidence = append(append(r.Evidence, p.devices.evidence(now)...), p.radio.evidence(now)...)
	return r, nil
}

func (p *darwinProbe) counts() (c [len(cgEvents)]uint32) {
	for i, e := range cgEvents {
		c[i] = p.counter(cgHIDSystemState, e.event)
	}
	return c
}

func (p *darwinProbe) display() string {
	d := p.mainDisplay()
	if d == cgNoDisplay || p.displayOnline(d) == 0 {
		return ""
	}
	return onOff(p.displayAsleep(d) == 0)
}

// frontPID is the owner of the frontmost ordinary window, 0 if there is none.
// Owner and layer need no permission; window names would.
func (p *darwinProbe) frontPID() int {
	list := p.windows(cgOnScreenOnly|cgExcludeDesktop, cgNoWindow)
	if list == 0 {
		return 0
	}
	defer macos.Release(list)
	for i := range macos.Len(list) { // front to back
		w := macos.At(list, i)
		if layer := macos.Get(w, p.keyLayer); layer != 0 && macos.Int(layer) == cgNormalWindow {
			return int(macos.Int(macos.Get(w, p.keyOwner)))
		}
	}
	return 0
}

func (p *darwinProbe) Close() error { return nil }

// locked is true when the screen is locked or this session is not the one on
// the console (fast user switching). No window-server session → not locked.
func (p *darwinProbe) locked() bool {
	d := p.sessionDict()
	if d == 0 {
		return false
	}
	defer macos.Release(d)
	if macos.Bool(macos.Get(d, p.keyLocked)) {
		return true
	}
	onConsole := macos.Get(d, p.keyOnConsole)
	return onConsole != 0 && !macos.Bool(onConsole)
}

// assertions lists processes holding a display-sleep assertion (video
// playback, presentations, calls), keyed by PID.
func (p *darwinProbe) assertions() []Evidence {
	var byPID uintptr
	if p.copyAssertions(&byPID) != 0 || byPID == 0 {
		return nil
	}
	defer macos.Release(byPID)

	var out []Evidence
	macos.Each(byPID, func(k, list uintptr) {
		for i := range macos.Len(list) {
			a := macos.At(list, i)
			if displayAssertions[macos.String(macos.Get(a, p.keyType))] {
				out = append(out, Evidence{Kind: KindAssertion, PID: int(macos.Int(k)), Detail: macos.String(macos.Get(a, p.keyName))})
			}
		}
	})
	return out
}
