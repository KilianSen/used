package power

import (
	"context"
	"os/exec"
	"strings"
	"time"

	"golang.org/x/sys/unix"
)

func clock(id int32) time.Duration {
	var ts unix.Timespec
	if unix.ClockGettime(id, &ts) != nil {
		return 0
	}
	return time.Duration(ts.Nano())
}

// Slept is the total time suspended or hibernated since boot.
func Slept() time.Duration {
	mono := clock(unix.CLOCK_MONOTONIC) // stops during sleep; read first, so the result is never negative
	return clock(unix.CLOCK_BOOTTIME) - mono
}

// BootTime is when the running system started, in wall-clock time.
func BootTime() time.Time {
	up := clock(unix.CLOCK_BOOTTIME)
	if up == 0 {
		return time.Time{}
	}
	return time.Now().Round(0).Add(-up)
}

func shuttingDown() bool {
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	// Exits non-zero for every state but "running".
	out, _ := exec.CommandContext(ctx, "systemctl", "is-system-running").Output()
	return strings.TrimSpace(string(out)) == "stopping"
}

// WentDownAt: shuttingDown knows at the time.
func WentDownAt(time.Time) bool { return false }

// WokeFrom can't tell hibernation from suspend here.
func WokeFrom(time.Time) Sleep { return Suspended }
