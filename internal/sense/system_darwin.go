//go:build darwin

package sense

import (
	"time"

	"github.com/KilianSen/used/internal/macos"
)

// The system probe runs as a LaunchDaemon (root, from boot), outside any GUI
// session, so CoreGraphics can't be asked. Instead:
//   - idle time from IOHIDSystem's HIDIdleTime: hardware input for the
//     whole machine, login window included;
//   - the console user from SystemConfiguration ("loginwindow" or none =
//     nobody logged in);
//   - display-sleep assertions, which are system-wide.
// The lock state isn't visible from here; the session agent will add it.

type darwinSystemProbe struct {
	assert *darwinProbe

	matching        func(name string) uintptr
	matchingService func(port uint32, match uintptr) uint32
	property        func(entry uint32, key, alloc uintptr, opts uint32) uintptr
	consoleUser     func(store uintptr, uid, gid *uint32) uintptr

	hid     uint32
	keyIdle uintptr
}

func newSystemProbe(Options) (Probe, error) {
	if err := macos.Load(); err != nil {
		return nil, err
	}
	p := &darwinSystemProbe{assert: &darwinProbe{
		keyType: macos.Str("AssertType"), keyName: macos.Str("AssertName"),
	}}
	macos.Func(&p.assert.copyAssertions, macos.IOKit, "IOPMCopyAssertionsByProcess")
	macos.Func(&p.matching, macos.IOKit, "IOServiceMatching")
	macos.Func(&p.matchingService, macos.IOKit, "IOServiceGetMatchingService")
	macos.Func(&p.property, macos.IOKit, "IORegistryEntryCreateCFProperty")
	macos.Func(&p.consoleUser, macos.SystemConfiguration, "SCDynamicStoreCopyConsoleUser")
	p.keyIdle = macos.Str("HIDIdleTime")
	p.hid = p.matchingService(0, p.matching("IOHIDSystem")) // consumes the matching dict
	return p, nil
}

func (p *darwinSystemProbe) Read() (Reading, error) {
	r := Reading{At: time.Now(), Source: SourceNone, NoSession: !p.loggedIn()}
	if p.hid != 0 {
		if v := p.property(p.hid, p.keyIdle, 0, 0); v != 0 {
			r.Idle, r.Source = time.Duration(macos.Int(v)), SourceHID // nanoseconds
			macos.Release(v)
		}
	}
	r.Evidence = p.assert.assertions()
	return r, nil
}

func (p *darwinSystemProbe) Close() error { return nil }

func (p *darwinSystemProbe) loggedIn() bool {
	var uid, gid uint32
	name := p.consoleUser(0, &uid, &gid)
	if name == 0 {
		return false
	}
	defer macos.Release(name)
	user := macos.String(name)
	return user != "" && user != "loginwindow"
}
