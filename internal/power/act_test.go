package power

import (
	"slices"
	"strings"
	"testing"
)

// Never call Do here: it would work.

func TestCan(t *testing.T) {
	if Can("reboot") == nil || Can("") == nil {
		t.Fatal("unknown action accepted")
	}
	for _, a := range []Action{ActShutdown, ActSleep, ActHibernate} {
		t.Logf("%s: %v", a, Can(a)) // depends on the machine
	}
}

func TestCleanReason(t *testing.T) {
	if got := cleanReason(" a\nb\x00c "); got != "a b c" {
		t.Errorf("got %q", got)
	}
	if got := cleanReason(strings.Repeat("ä", 300)); got != strings.Repeat("ä", 200) {
		t.Errorf("not cut at 200 characters: %q", got)
	}
}

func TestSleepAssertions(t *testing.T) {
	out := `Assertion status system-wide:
   BackgroundTask                 0
   PreventUserIdleSystemSleep     1
   PreventSystemSleep             1
Listed by owning process:
   pid 97(powerd): [0x0000000100018001] 00:00:12 PreventUserIdleSystemSleep named: "Powerd - Prevent sleep while display is on"
   pid 501(caffeinate): [0x0000000100018002] 00:01:00 PreventSystemSleep named: "caffeinate command-line tool"
	Details: caffeinate asserting forever
`
	if got, want := sleepAssertions(out), []string{"caffeinate (caffeinate command-line tool)"}; !slices.Equal(got, want) {
		t.Errorf("got %q, want %q", got, want)
	}
}
