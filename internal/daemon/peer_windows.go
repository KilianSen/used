package daemon

import (
	"net"

	"golang.org/x/sys/windows"
)

// peerOf: the system daemon's named pipe tells us the client PID; from its
// token we learn whether it's SYSTEM or an elevated administrator. AF_UNIX
// (the per-user daemon) has no peer credentials on Windows.
func peerOf(c net.Conn) Peer {
	p := Peer{UID: -1}
	f, ok := c.(interface{ Fd() uintptr })
	if !ok {
		return p
	}
	var pid uint32
	if windows.GetNamedPipeClientProcessId(windows.Handle(f.Fd()), &pid) != nil {
		return p
	}
	p.PID = int(pid)
	p.Admin = processIsAdmin(pid)
	return p
}

func processIsAdmin(pid uint32) bool {
	h, err := windows.OpenProcess(windows.PROCESS_QUERY_LIMITED_INFORMATION, false, pid)
	if err != nil {
		return false
	}
	defer windows.CloseHandle(h)
	var tok windows.Token
	if windows.OpenProcessToken(h, windows.TOKEN_QUERY, &tok) != nil {
		return false
	}
	defer tok.Close()
	if tok.IsElevated() {
		return true
	}
	u, err := tok.GetTokenUser()
	return err == nil && u.User.Sid.IsWellKnown(windows.WinLocalSystemSid)
}
