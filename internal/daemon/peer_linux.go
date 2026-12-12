package daemon

import "golang.org/x/sys/unix"

func peerFD(fd int) (pid, uid int) {
	cred, err := unix.GetsockoptUcred(fd, unix.SOL_SOCKET, unix.SO_PEERCRED)
	if err != nil {
		return 0, -1
	}
	return int(cred.Pid), int(cred.Uid)
}
