//go:build linux

package sense

import (
	"time"

	"github.com/godbus/dbus/v5"
)

// The system probe runs as root from boot. Hardware input comes from raw
// evdev for every device (login screen included); the console session comes
// from logind's seat0. Without an input device it reports no input source.

type linuxSystemProbe struct {
	raw    *evdev
	system *dbus.Conn
	in     rhythm
	around surroundings
}

func newSystemProbe(Options) (Probe, error) {
	p := &linuxSystemProbe{}
	p.raw, _ = startEvdev(&p.in)   // keeps rescanning for devices even if none yet
	p.system, _ = dbus.SystemBus() // shared; reconnects if dbus restarts
	p.around = newSurroundings(p.system)
	return p, nil
}

func (p *linuxSystemProbe) Read() (Reading, error) {
	r := Reading{At: time.Now(), Source: SourceNone}
	s, class := p.seatSession()
	r.NoSession = !s.found || class == "greeter"
	r.Locked, r.Remote = s.locked, s.remote
	// Only hardware input counts here. Without an input device to watch we
	// report no source rather than logind's IdleHint: a desktop that never
	// sets it (or an auto-logon before it does) would read as someone typing.
	// Session agents still report input from inside their sessions.
	p.raw.read(&r)
	r.Evidence = logindInhibitors(p.system)
	p.around.read(p.system, &r)
	return r, nil
}

func (p *linuxSystemProbe) Close() error { return nil } // the shared bus stays open

// seatSession is the session in the foreground on seat0, and its class
// ("user", "greeter", …).
func (p *linuxSystemProbe) seatSession() (session, string) {
	if p.system == nil {
		return session{}, ""
	}
	v, err := p.system.Object("org.freedesktop.login1", "/org/freedesktop/login1/seat/seat0").
		GetProperty("org.freedesktop.login1.Seat.ActiveSession")
	if err != nil {
		return session{}, ""
	}
	active, ok := v.Value().([]any)
	if !ok || len(active) != 2 {
		return session{}, ""
	}
	path, _ := active[1].(dbus.ObjectPath)
	if path == "" || path == "/" {
		return session{}, ""
	}
	props, ok := sessionProps(p.system, path)
	if !ok {
		return session{}, ""
	}
	class, _ := props["Class"].Value().(string)
	return sessionFrom(props), class
}
