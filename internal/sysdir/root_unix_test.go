//go:build !windows

package sysdir

import "os"

func isRoot() bool { return os.Geteuid() == 0 }
