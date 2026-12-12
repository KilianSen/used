//go:build linux || darwin

package ipc

import "net"

// PeerOf asks the kernel who is on the other end of a unix socket. The PID
// is as seen from our PID namespace, so a caller inside a container
// resolves to its host PID.
func PeerOf(c net.Conn) Peer {
	p := Peer{UID: -1}
	uc, ok := c.(*net.UnixConn)
	if !ok {
		return p
	}
	raw, err := uc.SyscallConn()
	if err != nil {
		return p
	}
	_ = raw.Control(func(fd uintptr) { p.PID, p.UID = peerFD(int(fd)) })
	p.Admin = p.UID == 0
	p.System = p.UID == 0
	return p
}

// ServerOf (client side): on unix sockets the same call tells us who serves.
func ServerOf(c net.Conn) Peer { return PeerOf(c) }
