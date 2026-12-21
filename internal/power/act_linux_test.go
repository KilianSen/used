package power

import (
	"slices"
	"testing"
)

func TestBlockers(t *testing.T) {
	const out = `{"type":"a(ssssuu)","data":[[` +
		`["sleep","NetworkManager","NetworkManager needs to turn off networks","delay",0,812],` +
		`["handle-lid-switch:sleep","backup","nightly run","block",0,99],` +
		`["shutdown","Unattended Upgrades Shutdown","Stop ongoing upgrades","delay",0,900],` +
		`["shutdown:sleep","apt","installing","block-weak",0,901],` +
		`["idle","player","video","block",1000,1200]]]}`
	for a, want := range map[Action][]string{
		ActShutdown:  {"apt (installing)"},
		ActSleep:     {"backup (nightly run)", "apt (installing)"},
		ActHibernate: {"backup (nightly run)", "apt (installing)"},
	} {
		if got, err := blockers([]byte(out), a); err != nil || !slices.Equal(got, want) {
			t.Errorf("%s: got %q %v, want %q", a, got, err, want)
		}
	}
	if got, err := blockers([]byte(`{"type":"a(ssssuu)","data":[[]]}`), ActSleep); err != nil || got != nil {
		t.Errorf("empty list: %q %v", got, err)
	}
	for _, bad := range []string{``, `{}`, `{"type":"s","data":["yes"]}`, `{"type":"a(ssssuu)","data":[]}`, `{"type":"a(ssssuu)","data":[[["sleep"]]]}`} {
		if _, err := blockers([]byte(bad), ActSleep); err == nil {
			t.Errorf("%q read as no inhibitors", bad)
		}
	}
}

func TestCanAnswers(t *testing.T) {
	for in, ok := range map[string]bool{"yes": true, "challenge": true, "no": false, "na": false} {
		got, err := parseCan([]byte(`{"type":"s","data":["` + in + `"]}`))
		if err != nil || got != in {
			t.Errorf("parsed %q %v, want %q", got, err, in)
		}
		if err := canAnswer(ActSleep, got); (err == nil) != ok {
			t.Errorf("%s: %v", in, err)
		}
	}
	for in, want := range map[string][2]bool{ // sleep, hibernate
		"freeze mem disk\n": {true, true},
		"freeze\n":          {true, false},
		"disk\n":            {false, true},
		"\n":                {false, false},
	} {
		if s, h := canState(ActSleep, in), canState(ActHibernate, in); (s == nil) != want[0] || (h == nil) != want[1] {
			t.Errorf("%q: sleep %v, hibernate %v", in, s, h)
		}
	}
}

func TestSystemctlArgs(t *testing.T) {
	if got, want := systemctlArgs(ActShutdown, true, "-x"), []string{"poweroff", "--no-ask-password", "-i", "--message=-x"}; !slices.Equal(got, want) {
		t.Errorf("got %q, want %q", got, want)
	}
	if got, want := systemctlArgs(ActSleep, false, "done"), []string{"suspend", "--no-ask-password"}; !slices.Equal(got, want) {
		t.Errorf("got %q, want %q", got, want)
	}
}
