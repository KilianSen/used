//go:build linux

package sense

import (
	"time"

	"github.com/godbus/dbus/v5"
)

// The system probe runs as root from boot. Hardware input comes from raw
// evdev for every device (login screen included); the console session comes
// from logind's seat0. Without readable input devices it falls back to that
// session's IdleHint.

type linuxSystemProbe struct {
	raw    *evdev
	system *dbus.Conn
}

func newSystemProbe(Options) (Probe, error) {
	p := &linuxSystemProbe{}
	p.raw, _ = startEvdev()
	p.system, _ = dbus.ConnectSystemBus()
	return p, nil
}

func (p *linuxSystemProbe) Read() (Reading, error) {
	r := Reading{At: time.Now(), Source: SourceNone}
	s, class := p.seatSession()
	r.NoSession = !s.found || class == "greeter"
	r.Locked, r.Remote = s.locked, s.remote
	switch {
	case p.raw != nil:
		if p.raw.seen() {
			r.Idle, r.Source = p.raw.idle(), SourceHID
		}
	case s.found:
		r.Source = SourceLogind
		if s.idleHint && s.idleSince > 0 {
			r.Idle = time.Since(time.UnixMicro(int64(s.idleSince)))
		}
	}
	r.Evidence = logindInhibitors(p.system)
	return r, nil
}

func (p *linuxSystemProbe) Close() error {
	if p.system != nil {
		p.system.Close()
	}
	return nil
}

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
