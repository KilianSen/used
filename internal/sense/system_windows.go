//go:build windows

package sense

import (
	"time"
	"unsafe"

	"golang.org/x/sys/windows"
	"golang.org/x/sys/windows/registry"
)

// The system probe runs in the service (session 0), which can't hook or read
// another session's input: Windows only gives us the sessions, who is logged
// on, when they logged on and whether they're locked (WTSSessionInfoEx; its
// LastInputTime is always 0 for console sessions). So without an agent the
// only input we can see is a logon or an unlock:
//
//   - an unlock always counts (someone typed a password or used Hello);
//   - a logon counts per presence.logon_is_input: "auto" counts it unless
//     AutoAdminLogon is on and the logon came within autoLogonGrace of boot.

var (
	wtsapi32          = windows.NewLazySystemDLL("wtsapi32.dll")
	pWTSQuerySession  = wtsapi32.NewProc("WTSQuerySessionInformationW")
	pConsoleSessionID = kernel32.NewProc("WTSGetActiveConsoleSessionId")
	pGetTickCount64   = kernel32.NewProc("GetTickCount64")
)

const (
	wtsSessionInfoEx = 25
	wtsActive        = 0
	wtsSessionLock   = 0 // WTSINFOEX_LEVEL1.SessionFlags (Windows 8+)
	autoLogonGrace   = 5 * time.Minute
	winlogonKey      = `SOFTWARE\Microsoft\Windows NT\CurrentVersion\Winlogon`
)

// wtsInfoEx is WTSINFOEXW with a WTSINFOEX_LEVEL1_W.
type wtsInfoEx struct {
	Level          uint32
	_              uint32
	SessionID      uint32
	SessionState   int32
	SessionFlags   int32
	WinStation     [33]uint16
	UserName       [21]uint16
	Domain         [18]uint16
	_              [4]byte
	LogonTime      int64 // FILETIME
	ConnectTime    int64
	DisconnectTime int64
	LastInputTime  int64
	CurrentTime    int64
	_              [6]uint32 // byte/frame counters
}

type winSession struct {
	id     uint32
	logon  time.Time
	locked bool
	remote bool
}

type winSystemProbe struct {
	logonMode string
	autoLogon bool
	boot      time.Time
	sessions  func() (winSession, bool) // primarySession; replaced in tests
	now       func() time.Time

	known     bool // cur holds the session seen on the last read
	cur       winSession
	lastInput time.Time
	lastRead  time.Time
}

// resumeGap: a gap this long between reads (every second) means we were
// hibernated or asleep. With Fast Startup a "shutdown" hibernates session 0,
// so the service never restarts: the wake-up is the boot that counts for
// the auto-logon rule.
const resumeGap = 30 * time.Second

func newSystemProbe(o Options) (Probe, error) {
	ticks, _, _ := pGetTickCount64.Call()
	p := &winSystemProbe{
		logonMode: o.LogonIsInput,
		autoLogon: autoAdminLogon(),
		boot:      time.Now().Add(-time.Duration(ticks) * time.Millisecond),
		sessions:  primarySession,
		now:       time.Now,
	}
	return p, nil
}

func (p *winSystemProbe) Read() (Reading, error) {
	now := p.now()
	if !p.lastRead.IsZero() && now.Sub(p.lastRead) > resumeGap {
		p.boot = now
	}
	p.lastRead = now
	r := Reading{At: now, Source: SourceNone}
	s, ok := p.sessions()
	switch {
	case !ok:
		r.NoSession, p.known = true, false
		return r, nil
	case !p.known || s.id != p.cur.id || !s.logon.Equal(p.cur.logon):
		if p.logonCounts(s.logon) && s.logon.After(p.lastInput) {
			p.lastInput = s.logon
		}
	case p.cur.locked && !s.locked:
		p.lastInput = now // unlocked: a human was at the keyboard
	}
	p.known, p.cur = true, s
	r.Locked, r.Remote = s.locked, s.remote
	if !p.lastInput.IsZero() {
		r.Source, r.Idle = SourceSession, now.Sub(p.lastInput)
	}
	return r, nil
}

func (p *winSystemProbe) Close() error { return nil }

func (p *winSystemProbe) logonCounts(at time.Time) bool {
	switch p.logonMode {
	case "always":
		return true
	case "never":
		return false
	}
	return !(p.autoLogon && at.Sub(p.boot) < autoLogonGrace)
}

// primarySession is the console session if someone is logged on there,
// else the first active remote session with a user.
func primarySession() (winSession, bool) {
	var list *windows.WTS_SESSION_INFO
	var n uint32
	if windows.WTSEnumerateSessions(0, 0, 1, &list, &n) != nil {
		return winSession{}, false
	}
	defer windows.WTSFreeMemory(uintptr(unsafe.Pointer(list)))
	console, _, _ := pConsoleSessionID.Call()

	var remote *winSession
	for _, e := range unsafe.Slice(list, n) {
		if e.State != wtsActive {
			continue
		}
		info, ok := sessionInfo(e.SessionID)
		if !ok || info.UserName[0] == 0 {
			continue
		}
		s := winSession{id: e.SessionID, logon: filetime(info.LogonTime), locked: info.SessionFlags == wtsSessionLock}
		if uintptr(e.SessionID) == console {
			return s, true
		}
		if remote == nil {
			s.remote = true
			remote = &s
		}
	}
	if remote != nil {
		return *remote, true
	}
	return winSession{}, false
}

func sessionInfo(id uint32) (wtsInfoEx, bool) {
	var buf *wtsInfoEx
	var size uint32
	r, _, _ := pWTSQuerySession.Call(0, uintptr(id), wtsSessionInfoEx, uintptr(unsafe.Pointer(&buf)), uintptr(unsafe.Pointer(&size)))
	if r == 0 || buf == nil {
		return wtsInfoEx{}, false
	}
	defer windows.WTSFreeMemory(uintptr(unsafe.Pointer(buf)))
	if size < uint32(unsafe.Sizeof(wtsInfoEx{})) {
		return wtsInfoEx{}, false
	}
	return *buf, true
}

func filetime(v int64) time.Time {
	if v == 0 {
		return time.Time{}
	}
	ft := windows.Filetime{LowDateTime: uint32(v), HighDateTime: uint32(v >> 32)}
	return time.Unix(0, ft.Nanoseconds())
}

func autoAdminLogon() bool {
	k, err := registry.OpenKey(registry.LOCAL_MACHINE, winlogonKey, registry.QUERY_VALUE)
	if err != nil {
		return false
	}
	defer k.Close()
	v, _, err := k.GetStringValue("AutoAdminLogon")
	return err == nil && v == "1"
}
