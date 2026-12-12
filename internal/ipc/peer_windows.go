package ipc

import (
	"net"

	"golang.org/x/sys/windows"
)

// PeerOf (server side): the named pipe tells us the client's PID; from its
// token we learn whether it's SYSTEM or an elevated administrator. AF_UNIX
// (the per-user daemon) has no peer credentials on Windows.
func PeerOf(c net.Conn) Peer {
	return pipePeer(c, windows.GetNamedPipeClientProcessId)
}

// ServerOf (client side): who is serving the pipe we connected to.
func ServerOf(c net.Conn) Peer {
	return pipePeer(c, windows.GetNamedPipeServerProcessId)
}

func pipePeer(c net.Conn, get func(windows.Handle, *uint32) error) Peer {
	p := Peer{UID: -1}
	f, ok := c.(interface{ Fd() uintptr })
	if !ok {
		return p
	}
	var pid uint32
	if get(windows.Handle(f.Fd()), &pid) != nil {
		return p
	}
	p.PID = int(pid)
	p.Admin, p.System = processRights(pid)
	return p
}

func processRights(pid uint32) (admin, system bool) {
	h, err := windows.OpenProcess(windows.PROCESS_QUERY_LIMITED_INFORMATION, false, pid)
	if err != nil {
		return false, false
	}
	defer windows.CloseHandle(h)
	var tok windows.Token
	if windows.OpenProcessToken(h, windows.TOKEN_QUERY, &tok) != nil {
		return false, false
	}
	defer tok.Close()
	u, err := tok.GetTokenUser()
	system = err == nil && u.User.Sid.IsWellKnown(windows.WinLocalSystemSid)
	return system || tok.IsElevated(), system
}
