package main

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"time"
)

// detachedEnv marks the copy that detach started, so it doesn't start another.
const detachedEnv = "USED_DETACHED"

// errDetached: a detached copy runs now; this process has nothing left to do.
var errDetached = errors.New("detached")

// detach starts this command again without the terminal, so the shell gets
// its prompt back and closing the terminal doesn't end it. In the copy it
// returns nil and the command goes on. A copy that fails within detachWait
// (no tray host, a bad config) is reported here, where someone can see it.
func detach(what string) error {
	if os.Getenv(detachedEnv) == "1" {
		background()
		return nil
	}
	exe, err := os.Executable()
	if err != nil {
		return err
	}
	cmd := exec.CommandContext(context.Background(), exe, os.Args[1:]...) //nolint:gosec // ourselves, with our own arguments
	cmd.Env = append(os.Environ(), detachedEnv+"=1")
	cmd.SysProcAttr = detachedAttr()
	if err := cmd.Start(); err != nil {
		return fmt.Errorf("start %s in the background: %w", what, err)
	}
	done := make(chan error, 1)
	go func() { done <- cmd.Wait() }()
	select {
	case err := <-done:
		if err == nil {
			err = errors.New("it quit")
		}
		return fmt.Errorf("%s stopped right away (%w); run it without --background to see why", what, err)
	case <-time.After(detachWait):
		fmt.Printf("%s runs in the background (pid %d)\n", what, cmd.Process.Pid)
		return errDetached
	}
}

const detachWait = 2 * time.Second
