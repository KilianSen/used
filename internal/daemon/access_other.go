//go:build !windows

package daemon

import "os"

func restrictToAdmins(path string) error { return os.Chmod(path, 0o600) }
