package power

import (
	"fmt"
	"regexp"
	"strings"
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
