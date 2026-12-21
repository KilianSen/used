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
	"runtime"
	"strings"
	"time"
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
	if c, err := (&net.Dialer{Timeout: 5 * time.Second}).DialContext(context.Background(), "unix", path); err == nil {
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
	ln, err := (&net.ListenConfig{}).Listen(context.Background(), "unix", path)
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

// DialSystem connects to the system daemon and checks that root/SYSTEM is
// serving it, so a user who opened the endpoint first can't pose as the
// daemon (and receive the API token clients send).
func DialSystem(ctx context.Context, path string) (net.Conn, error) {
	c, err := Dial(ctx, path)
	if err != nil {
		return nil, err
	}
	if os.Getenv("USED_SYSTEM_SOCKET") == "" { // a test endpoint run by a user
		if srv := ServerOf(c); !srv.System {
			c.Close()
			return nil, fmt.Errorf("%s is served by process %d, which isn't root/SYSTEM: not using it", path, srv.PID)
		}
	}
	return c, nil
}

// DialUser connects to a per-user daemon and, on unix, checks it runs as
// this user: its socket may live in a shared directory like /tmp.
func DialUser(ctx context.Context, path string) (net.Conn, error) {
	c, err := Dial(ctx, path)
	if err != nil {
		return nil, err
	}
	if runtime.GOOS != "windows" { // Windows: the socket is in the user's own temp dir
		if srv := ServerOf(c); srv.UID != os.Getuid() {
			c.Close()
			return nil, fmt.Errorf("%s is served by uid %d, not by you: not using it", path, srv.UID)
		}
	}
	return c, nil
}

// Cleanup removes a socket file after the listener closed.
func Cleanup(path string) {
	if !IsPipe(path) {
		_ = os.Remove(path)
	}
}
