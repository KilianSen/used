package ipc

import (
	"context"
	"fmt"
	"net"

	"github.com/Microsoft/go-winio"
	"golang.org/x/sys/windows"
)

// pipeSDDL: SYSTEM, Administrators and the pipe's owner (OW: whoever
// created it, i.e. the daemon, which must create an instance per client)
// have full control. Authenticated users may read, write and query
// (0x12019b), but not FILE_APPEND_DATA, which on a pipe means
// FILE_CREATE_PIPE_INSTANCE: with it, any user could open extra server
// instances of the daemon's pipe and receive its clients.
const pipeSDDL = "D:P(A;;GA;;;SY)(A;;GA;;;BA)(A;;GA;;;OW)(A;;0x12019b;;;AU)"

// pipeAccess is what clients ask for: GENERIC_WRITE would include
// FILE_APPEND_DATA, which the DACL above doesn't grant users.
const pipeAccess = windows.GENERIC_READ | windows.FILE_WRITE_DATA | windows.FILE_WRITE_ATTRIBUTES

func listenPipe(path string) (net.Listener, error) {
	if c, err := dialPipe(context.Background(), path); err == nil {
		srv := ServerOf(c)
		c.Close()
		if !srv.System {
			return nil, fmt.Errorf("%s is held by process %d, which isn't SYSTEM: not starting", path, srv.PID)
		}
		return nil, fmt.Errorf("another used daemon is already listening on %s", path)
	}
	return winio.ListenPipe(path, &winio.PipeConfig{SecurityDescriptor: pipeSDDL})
}

func dialPipe(ctx context.Context, path string) (net.Conn, error) {
	return winio.DialPipeAccess(ctx, path, pipeAccess)
}
