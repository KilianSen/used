package osession

import (
	"sync"

	"golang.org/x/sys/unix"

	"github.com/KilianSen/used/internal/macos"
)

// macOS: the session on the console. Fast-user-switched sessions in the
// background aren't tracked; their agents are refused.

var (
	consoleUser func(store uintptr, uid, gid *uint32) uintptr
	bindOnce    sync.Once
)

func console() (Info, bool) {
	if macos.Load() != nil {
		return Info{}, false
	}
	bindOnce.Do(func() { // called from concurrent HTTP handlers
		macos.Func(&consoleUser, macos.SystemConfiguration, "SCDynamicStoreCopyConsoleUser")
	})
	var uid, gid uint32
	name := consoleUser(0, &uid, &gid)
	if name == 0 {
		return Info{}, false
	}
	defer macos.Release(name)
	u := macos.String(name)
	if u == "" || u == "loginwindow" {
		return Info{}, false
	}
	return Info{ID: "console", User: u, UID: int(uid), Console: true}, true
}

func list() []Info {
	if s, ok := console(); ok {
		return []Info{s}
	}
	return nil
}

// idOfPID: a process belongs to the console session if it runs as the
// console user.
func idOfPID(pid int) (string, bool) {
	s, ok := console()
	if !ok {
		return "", false
	}
	uid, ok := pidUID(pid)
	if !ok || uid != s.UID {
		return "", false
	}
	return s.ID, true
}

func pidUID(pid int) (int, bool) {
	k, err := unix.SysctlKinfoProc("kern.proc.pid", pid)
	if err != nil || k.Proc.P_pid != int32(pid) {
		return 0, false
	}
	return int(k.Eproc.Ucred.Uid), true
}
