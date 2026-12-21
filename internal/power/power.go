// Package power tells when the machine was off or asleep: how long it has
// slept since boot, when it booted, whether it is shutting down right now
// and, on Windows, whether it came back from hibernation or Fast Startup.
package power

import (
	"context"
	"errors"
	"regexp"
	"strconv"
	"time"
)

// ErrShutdown is the cancel cause of a context that ended because the
// machine is shutting down (the Windows service manager says so).
var ErrShutdown = errors.New("the machine is shutting down")

// ShuttingDown reports whether ctx ended, or this process is being stopped,
// because the machine is going down. false when it can't tell.
func ShuttingDown(ctx context.Context) bool {
	return errors.Is(context.Cause(ctx), ErrShutdown) || shuttingDown()
}

// Sleep is what kind of sleep the machine came back from.
type Sleep int

const (
	Suspended   Sleep = iota // suspend, or the platform can't tell
	Hibernated               // hibernated, contents on disk
	FastStartup              // Windows: "shut down" with Fast Startup, really a hibernated session 0
)

// lastShutdown reads the newest line of `last shutdown` (macOS), which has
// no year: the latest such date not after now.
func lastShutdown(out string, now time.Time) (time.Time, bool) {
	m := lastLine.FindStringSubmatch(out)
	if m == nil {
		return time.Time{}, false
	}
	// With the year, so that Feb 29 parses.
	for y := now.Year(); y > now.Year()-2; y-- {
		t, err := time.ParseInLocation("2006 Jan 2 15:04", strconv.Itoa(y)+" "+m[1]+" "+m[2]+" "+m[3], now.Location())
		if err == nil && !t.After(now) {
			return t, true
		}
	}
	return time.Time{}, false
}

var lastLine = regexp.MustCompile(`(?m)^shutdown\s.*?\b([A-Z][a-z]{2})\s+(\d{1,2})\s+(\d{2}:\d{2})`)
