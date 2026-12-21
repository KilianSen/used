package power

import (
	"context"
	"errors"
	"os/exec"
	"strconv"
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

// RanAfter reports whether the journal has entries from between last and the
// boot, with some margin: then the machine outlived the daemon.
func RanAfter(last, boot time.Time) bool {
	from, to := last.Add(2*time.Minute), boot.Add(-time.Minute)
	if !from.Before(to) {
		return false
	}
	journalctl, err := tool("journalctl")
	if err != nil {
		return true // can't tell: assume the worst
	}
	at := func(t time.Time) string { return "@" + strconv.FormatInt(t.Unix(), 10) }
	out, err := run(journalctl, "-q", "-n1", "-o", "cat", "--since", at(from), "--until", at(to))
	var none *exec.ExitError // some versions exit 1 without entries
	if err != nil && !errors.As(err, &none) {
		return true
	}
	return len(out) > 0
}

// WokeFrom can't tell hibernation from suspend here.
func WokeFrom(time.Time) Sleep { return Suspended }
