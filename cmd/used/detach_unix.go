//go:build !windows

package main

import "syscall"

// A session of its own: no controlling terminal, so no hangup when it closes.
func detachedAttr() *syscall.SysProcAttr { return &syscall.SysProcAttr{Setsid: true} }
