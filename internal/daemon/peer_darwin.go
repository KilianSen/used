package daemon

import "golang.org/x/sys/unix"

func peerFD(fd int) (pid, uid int) {
	pid, _ = unix.GetsockoptInt(fd, unix.SOL_LOCAL, unix.LOCAL_PEERPID)
	cred, err := unix.GetsockoptXucred(fd, unix.SOL_LOCAL, unix.LOCAL_PEERCRED)
	if err != nil {
		return pid, -1
	}
	return pid, int(cred.Uid)
}
