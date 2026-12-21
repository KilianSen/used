package power

import (
	"context"
	"errors"
	"fmt"
	"os/exec"
	"regexp"
	"strings"
	"time"
	"unicode"
)

// Action is a way to take the machine down.
type Action string

const (
	ActShutdown  Action = "shutdown"
	ActSleep     Action = "sleep"
	ActHibernate Action = "hibernate"
)

// BlockedError: something objects right now (without force). Trying again
// later may work.
type BlockedError struct{ Why string }

func (e *BlockedError) Error() string { return e.Why }

func blocked(format string, a ...any) error { return &BlockedError{fmt.Sprintf(format, a...)} }

// Can reports why this machine can't do a (nil = it can, as far as we can
// tell). No side effects.
func Can(a Action) error {
	switch a {
	case ActShutdown, ActSleep, ActHibernate:
		return can(a)
	}
	return fmt.Errorf("unknown power action %q", string(a))
}

// Do does it. force overrides objections (inhibitors, open apps, logged-on
// users); without it such an objection is an error naming what objects. It
// may return only once the machine is awake again (Windows), and nil means
// that the system accepted the request, not that it is down.
func Do(a Action, force bool, reason string) error {
	if err := Can(a); err != nil {
		return err
	}
	return do(a, force, cleanReason(reason))
}

// cleanReason makes a caller's text safe to log and to show to users.
func cleanReason(s string) string {
	s = strings.Map(func(r rune) rune {
		if unicode.IsControl(r) {
			return ' '
		}
		return r
	}, s)
	if r := []rune(s); len(r) > 200 {
		s = string(r[:200])
	}
	return strings.TrimSpace(s)
}

const runTimeout = 20 * time.Second

// run runs a tool given by absolute path (we are root: no $PATH lookup) and
// returns its output, with what it complained about in the error.
func run(path string, args ...string) ([]byte, error) {
	ctx, cancel := context.WithTimeout(context.Background(), runTimeout)
	defer cancel()
	out, err := exec.CommandContext(ctx, path, args...).Output()
	if err == nil {
		return out, nil
	}
	if ctx.Err() != nil {
		return nil, fmt.Errorf("%s: no answer after %v", path, runTimeout)
	}
	var ee *exec.ExitError
	if errors.As(err, &ee) {
		if msg := strings.TrimSpace(string(ee.Stderr)); msg != "" {
			return nil, fmt.Errorf("%s: %s", path, msg)
		}
	}
	return nil, fmt.Errorf("%s: %w", path, err)
}

// sleepAssertions reads who forbids sleep from `pmset -g assertions`
// (macOS). Only PreventSystemSleep counts: PreventUserIdleSystemSleep is
// held all the time by the system itself, e.g. while the display is on.
func sleepAssertions(out string) []string {
	var who []string
	for _, m := range assertionLine.FindAllStringSubmatch(out, -1) {
		who = append(who, fmt.Sprintf("%s (%s)", m[1], m[2]))
	}
	return who
}

var assertionLine = regexp.MustCompile(`(?m)^\s*pid \d+\((.*?)\): .*\bPreventSystemSleep named: "(.*?)"`)
