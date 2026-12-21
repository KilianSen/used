//go:build linux

package sense

import (
	"encoding/binary"
	"os"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/jezek/xgb"
	"github.com/jezek/xgb/xproto"
	"golang.org/x/sys/unix"
)

// xwindows asks an X11 window manager which window is in front.
type xwindows struct {
	conn *xgb.Conn
	root xproto.Window
	host string

	active, pid, state, fullscreen, machine xproto.Atom
}

func newXWindows(conn *xgb.Conn, root xproto.Window) (*xwindows, bool) {
	w := &xwindows{conn: conn, root: root}
	w.host, _ = os.Hostname()
	for name, to := range map[string]*xproto.Atom{
		"_NET_ACTIVE_WINDOW":       &w.active,
		"_NET_WM_PID":              &w.pid,
		"_NET_WM_STATE":            &w.state,
		"_NET_WM_STATE_FULLSCREEN": &w.fullscreen,
		"WM_CLIENT_MACHINE":        &w.machine,
	} {
		r, err := xproto.InternAtom(conn, false, uint16(len(name)), name).Reply()
		if err != nil || r == nil {
			return nil, false
		}
		*to = r.Atom
	}
	return w, true
}

func (w *xwindows) get(win xproto.Window, prop xproto.Atom) xproto.GetPropertyCookie {
	return xproto.GetProperty(w.conn, false, win, prop, xproto.GetPropertyTypeAny, 0, 64)
}

func propBytes(c xproto.GetPropertyCookie) []byte {
	if r, err := c.Reply(); err == nil && r != nil {
		return r.Value
	}
	return nil // also when the window has just closed
}

// card32s splits a property; X sends it little-endian, as xgb asks for.
func card32s(b []byte) []uint32 {
	var out []uint32
	for ; len(b) >= 4; b = b[4:] {
		out = append(out, binary.LittleEndian.Uint32(b))
	}
	return out
}

// front is the process of the window in front (0 = none or not known), and
// whether it fills the screen.
func (w *xwindows) front() (pid int, full bool) {
	active := card32s(propBytes(w.get(w.root, w.active)))
	if len(active) == 0 || active[0] == 0 {
		return 0, false
	}
	win := xproto.Window(active[0])
	// Asked for together: one round trip.
	cPID, cState, cMachine := w.get(win, w.pid), w.get(win, w.state), w.get(win, w.machine)
	pids, states, machine := card32s(propBytes(cPID)), card32s(propBytes(cState)), string(propBytes(cMachine))
	if !sameHost(machine, w.host) {
		return 0, false // its PID means nothing here
	}
	if len(pids) > 0 && ownProcess(int(pids[0])) {
		pid = int(pids[0])
	}
	return pid, slices.Contains(states, uint32(w.fullscreen))
}

// sameHost compares names with or without their domain; "" = not told.
func sameHost(a, b string) bool {
	a, _, _ = strings.Cut(strings.TrimRight(a, "\x00"), ".")
	b, _, _ = strings.Cut(b, ".")
	return a == "" || strings.EqualFold(a, b)
}

// ownProcess: a sandboxed app (Flatpak) gives its PID inside the sandbox,
// which out here is most often a system process.
func ownProcess(pid int) bool {
	var st unix.Stat_t
	return pid > 0 && unix.Stat("/proc/"+strconv.Itoa(pid), &st) == nil && int(st.Uid) == os.Getuid()
}

func (p *linuxProbe) foregroundEvidence(now time.Time) []Evidence {
	if p.windows == nil {
		return nil
	}
	pid, full := p.windows.front()
	out := p.front.observe(pid, now, &p.in, cpuSeconds)
	if full {
		out = append(out, Evidence{Kind: KindFullscreen, PID: pid, Detail: "fullscreen"})
	}
	return out
}
