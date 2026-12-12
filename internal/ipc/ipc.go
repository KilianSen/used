// Package ipc opens the daemon's local API endpoint: a unix socket, or on
// Windows for the system daemon a named pipe (\\.\pipe\…).
package ipc

import (
	"context"
	"errors"
	"fmt"
	"net"
	"os"
	"path/filepath"
	"strings"
)

// IsPipe reports whether path names a Windows named pipe.
func IsPipe(path string) bool { return strings.HasPrefix(path, `\\.\pipe\`) }

// Listen opens the endpoint, refusing to steal it from a running daemon.
// shared makes it reachable by every local user (the system daemon);
// otherwise only the owner can connect.
func Listen(path string, shared bool) (net.Listener, error) {
	if IsPipe(path) {
		return listenPipe(path)
	}
	if len(path) > 103 { // sun_path limit on macOS (Linux: 107)
		return nil, fmt.Errorf("socket path too long (%d bytes, max 103): %s", len(path), path)
	}
	if c, err := net.Dial("unix", path); err == nil {
		c.Close()
		return nil, fmt.Errorf("another used daemon is already listening on %s", path)
	}
	if shared {
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			return nil, err
		}
	}
	if err := os.Remove(path); err != nil && !errors.Is(err, os.ErrNotExist) {
		return nil, err
	}
	ln, err := net.Listen("unix", path)
	if err != nil {
		return nil, err
	}
	mode := os.FileMode(0o600)
	if shared {
		mode = 0o666 // access control per request: see DESIGN.md §6.6
	}
	_ = os.Chmod(path, mode)
	return ln, nil
}

// Dial connects to an endpoint opened by Listen.
func Dial(ctx context.Context, path string) (net.Conn, error) {
	if IsPipe(path) {
		return dialPipe(ctx, path)
	}
	var d net.Dialer
	return d.DialContext(ctx, "unix", path)
}

// Cleanup removes a socket file after the listener closed.
func Cleanup(path string) {
	if !IsPipe(path) {
		_ = os.Remove(path)
	}
}
