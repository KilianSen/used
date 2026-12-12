package ipc

import (
	"context"
	"fmt"
	"net"

	"github.com/Microsoft/go-winio"
)

// pipeSDDL: SYSTEM and Administrators full control; authenticated users read
// and write (status, history, `used exec` from scheduled tasks and services).
const pipeSDDL = "D:P(A;;GA;;;SY)(A;;GA;;;BA)(A;;GRGW;;;AU)"

func listenPipe(path string) (net.Listener, error) {
	if c, err := winio.DialPipe(path, nil); err == nil {
		c.Close()
		return nil, fmt.Errorf("another used daemon is already listening on %s", path)
	}
	return winio.ListenPipe(path, &winio.PipeConfig{SecurityDescriptor: pipeSDDL})
}

func dialPipe(ctx context.Context, path string) (net.Conn, error) {
	return winio.DialPipeContext(ctx, path)
}
