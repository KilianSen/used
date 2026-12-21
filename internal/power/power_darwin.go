package power

import (
	"context"
	"os/exec"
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

// Slept is the total time asleep since boot.
func Slept() time.Duration {
	up := clock(unix.CLOCK_UPTIME_RAW) // stops during sleep; read first, so the result is never negative
	return clock(unix.CLOCK_MONOTONIC_RAW) - up
}

// BootTime is when the running system started, in wall-clock time.
func BootTime() time.Time {
	up := clock(unix.CLOCK_MONOTONIC_RAW)
	if up == 0 {
		return time.Time{}
	}
	return time.Now().Round(0).Add(-up)
}

// shuttingDown: launchd doesn't say why it stops us; see WentDownAt.
func shuttingDown() bool { return false }

// WentDownAt reports, after a reboot, whether the login records show a
// shutdown right around t (they have minutes only).
func WentDownAt(t time.Time) bool {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	out, err := exec.CommandContext(ctx, "/usr/bin/last", "shutdown").Output()
	if err != nil {
		return false
	}
	at, ok := lastShutdown(string(out), time.Now())
	return ok && at.Sub(t).Abs() <= 2*time.Minute
}

// RanAfter can't be told here: assume the worst.
func RanAfter(last, boot time.Time) bool { return true }

// WokeFrom can't tell hibernation from sleep here.
func WokeFrom(time.Time) Sleep { return Suspended }
