//go:build !windows

package main

import (
	"os"
	"strings"
	"syscall"
)

// restartAgent replaces this process with the binary now installed at our
// path (`used update` renamed a new file over it; /proc/self/exe still
// names the old, deleted one).
func restartAgent() error {
	exe, err := os.Executable()
	if err != nil {
		return err
	}
	exe = strings.TrimSuffix(exe, " (deleted)")
	return syscall.Exec(exe, os.Args, append(os.Environ(), reexecEnv+"=1"))
}
