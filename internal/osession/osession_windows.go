package osession

import (
	"strconv"
	"unsafe"

	"golang.org/x/sys/windows"
)

var (
	wtsapi32         = windows.NewLazySystemDLL("wtsapi32.dll")
	pWTSQuerySession = wtsapi32.NewProc("WTSQuerySessionInformationW")
	pConsoleSession  = windows.NewLazySystemDLL("kernel32.dll").NewProc("WTSGetActiveConsoleSessionId")
)

const (
	wtsActive   = 0
	wtsUserName = 5
)

func list() []Info {
	var sessions *windows.WTS_SESSION_INFO
	var n uint32
	if windows.WTSEnumerateSessions(0, 0, 1, &sessions, &n) != nil {
		return nil
	}
	defer windows.WTSFreeMemory(uintptr(unsafe.Pointer(sessions)))
	console, _, _ := pConsoleSession.Call()
	var out []Info
	for _, s := range unsafe.Slice(sessions, n) {
		if s.State != wtsActive || s.SessionID == 0 {
			continue
		}
		user := userName(s.SessionID)
		if user == "" {
			continue // login screen
		}
		isConsole := uintptr(s.SessionID) == console
		out = append(out, Info{ID: strconv.Itoa(int(s.SessionID)), User: user, UID: -1, Console: isConsole, Remote: !isConsole})
	}
	return out
}

func userName(id uint32) string {
	var buf *uint16
	var size uint32
	r, _, _ := pWTSQuerySession.Call(0, uintptr(id), wtsUserName, uintptr(unsafe.Pointer(&buf)), uintptr(unsafe.Pointer(&size)))
	if r == 0 || buf == nil {
		return ""
	}
	defer windows.WTSFreeMemory(uintptr(unsafe.Pointer(buf)))
	return windows.UTF16PtrToString(buf)
}

func idOfPID(pid int) (string, bool) {
	var id uint32
	if windows.ProcessIdToSessionId(uint32(pid), &id) != nil || id == 0 {
		return "", false
	}
	return strconv.Itoa(int(id)), true
}
