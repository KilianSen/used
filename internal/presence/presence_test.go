package presence

import (
	"testing"
	"time"

	"github.com/KilianSen/used/internal/sense"
)

var cfg = Config{
	IdleAfter: 2 * time.Minute, UnusedAfter: 10 * time.Minute, PresentMax: 45 * time.Minute,
	EvidenceHold: 30 * time.Second, LockIsUnused: true,
	Weights: map[string]float64{sense.KindFullscreen: 1, sense.KindAssertion: 0.6},
}

var game = []sense.Evidence{{Kind: sense.KindFullscreen, PID: 42}}

// step is one reading `at` minutes into the scenario, `idle` minutes since input.
type step struct {
	at, idle float64
	locked   bool
	ev       []sense.Evidence
	want     State
}

func TestScenarios(t *testing.T) {
	t0 := time.Date(2026, 10, 27, 9, 0, 0, 0, time.UTC)
	min := func(f float64) time.Duration { return time.Duration(f * float64(time.Minute)) }

	cases := map[string][]step{
		"game open, user on a break → present": {
			{at: 0, idle: 0, ev: game, want: Active},
			{at: 15, idle: 15, ev: game, want: Present},
		},
		"user left the office → unused": {
			{at: 0, idle: 0, want: Active},
			{at: 5, idle: 5, want: Present},
			{at: 11, idle: 11, want: Unused},
		},
		"game left open overnight → unused after present_max": {
			{at: 0, idle: 0, ev: game, want: Active},
			{at: 30, idle: 30, ev: game, want: Present},
			{at: 50, idle: 50, ev: game, want: Unused},
		},
		"scheduled fullscreen job on an unused machine stays unused": {
			{at: 0, idle: 60, want: Unused},
			{at: 1, idle: 61, ev: game, want: Unused},
			{at: 2, idle: 62, ev: game, want: Unused},
		},
		"lock is immediate, unlock needs fresh input": {
			{at: 0, idle: 0, want: Active},
			{at: 1, idle: 1, locked: true, want: Unused},
			{at: 2, idle: 2, want: Unused}, // input predates the lock
			{at: 3, idle: 0, want: Active},
		},
		"evidence flicker within hold keeps present": {
			{at: 0, idle: 0, ev: game, want: Active},
			{at: 12, idle: 12, ev: game, want: Present},
			{at: 12.25, idle: 12.25, want: Present},
			{at: 13, idle: 13, want: Unused},
		},
	}

	for name, steps := range cases {
		t.Run(name, func(t *testing.T) {
			m := New(cfg)
			for i, s := range steps {
				got, _ := m.Update(sense.Reading{
					At: t0.Add(min(s.at)), Idle: min(s.idle), Source: sense.SourceHID,
					Locked: s.locked, Evidence: s.ev,
				})
				if got.State != s.want {
					t.Fatalf("step %d: got %s %v, want %s\n%v", i, got.State, got.Reasons, s.want, got.Trace)
				}
			}
		})
	}
}

func TestOverrides(t *testing.T) {
	t0 := time.Date(2026, 10, 27, 9, 0, 0, 0, time.UTC)
	m := New(cfg)
	read := func(at, idle time.Duration) State {
		s, _ := m.Update(sense.Reading{At: t0.Add(at), Idle: idle, Source: sense.SourceHID})
		return s.State
	}

	_ = m.SetOverride("hold", t0, time.Hour, false)
	if got := read(30*time.Minute, 30*time.Minute); got != Present {
		t.Fatalf("hold: got %s", got)
	}
	if got := read(61*time.Minute, 61*time.Minute); got != Unused {
		t.Fatalf("hold expired: got %s", got)
	}

	_ = m.SetOverride("release", t0.Add(62*time.Minute), 0, false)
	if got := read(62*time.Minute, 0); got != Unused {
		t.Fatalf("release: got %s", got)
	}
	if got := read(63*time.Minute, 0); got != Active {
		t.Fatalf("input after release should end it: got %s", got)
	}
}

func TestLastUsed(t *testing.T) {
	t0 := time.Date(2026, 10, 27, 9, 0, 0, 0, time.UTC)
	m := New(cfg)
	read := func(at, idle time.Duration) Status {
		s, _ := m.Update(sense.Reading{At: t0.Add(at), Idle: idle, Source: sense.SourceHID})
		return s
	}
	if s := read(0, time.Hour); s.LastUsed != nil {
		t.Fatalf("never used: last_used = %v", s.LastUsed)
	}
	read(time.Minute, 0)
	if s := read(5*time.Minute, 4*time.Minute); s.State != Present || !s.LastUsed.Equal(t0.Add(5*time.Minute)) {
		t.Fatalf("present: %s, last_used = %v", s.State, s.LastUsed)
	}
	if s := read(20*time.Minute, 19*time.Minute); s.State != Unused || !s.LastUsed.Equal(t0.Add(5*time.Minute)) {
		t.Fatalf("unused keeps the last used tick: %s, last_used = %v", s.State, s.LastUsed)
	}
}

func TestSystemDaemon(t *testing.T) {
	t0 := time.Date(2026, 12, 12, 6, 0, 0, 0, time.UTC)
	m := New(cfg)
	m.LatchAfter(t0) // daemon started at boot
	read := func(at time.Duration, r sense.Reading) Status {
		r.At = t0.Add(at)
		s, _ := m.Update(r)
		return s
	}
	// HID idle counts from boot: not input.
	if s := read(30*time.Second, sense.Reading{Idle: 40 * time.Second, Source: sense.SourceHID, NoSession: true}); s.State != Unused || s.Reasons[0] != "no_session" {
		t.Fatalf("boot: %s %v", s.State, s.Reasons)
	}
	// Someone types at the login screen.
	if s := read(time.Minute, sense.Reading{Idle: 0, Source: sense.SourceHID, NoSession: true}); s.State != Active {
		t.Fatalf("login screen input: %s %v", s.State, s.Reasons)
	}
	// …and walks away without logging in.
	if s := read(15*time.Minute, sense.Reading{Idle: 14 * time.Minute, Source: sense.SourceHID, NoSession: true}); s.State != Unused || s.Reasons[0] != "no_session" {
		t.Fatalf("left login screen: %s %v", s.State, s.Reasons)
	}
	// Windows service: logon is the only input it sees.
	if s := read(16*time.Minute, sense.Reading{Idle: 0, Source: sense.SourceSession}); s.State != Active || s.Confidence != 0.5 {
		t.Fatalf("logon: %s %v %.2f", s.State, s.Reasons, s.Confidence)
	}
}

// feed runs a machine with the default rules on readings one second apart.
func feed(c Config) func(at time.Duration, r sense.Reading) Status {
	t0 := time.Date(2026, 12, 21, 9, 0, 0, 0, time.UTC)
	m := New(c)
	m.LatchAfter(t0)
	return func(at time.Duration, r sense.Reading) Status {
		r.At, r.Source = t0.Add(at), sense.SourceHID
		s, _ := m.Update(r)
		return s
	}
}

func TestMotionDoubt(t *testing.T) {
	c := cfg
	c.FilterMotion = true
	bump := &sense.Input{MotionSeconds: 1, ActiveSeconds: 1}

	see := feed(c)
	if s := see(time.Minute, sense.Reading{Input: bump}); s.State != Unused || s.Reasons[0] != "brief_motion" {
		t.Fatalf("a bumped desk: %s %v", s.State, s.Reasons)
	}
	if s := see(61*time.Second, sense.Reading{Input: bump}); s.State != Unused || s.IgnoredInput.IsZero() {
		t.Fatalf("the bump must be on record: %+v", s)
	}
	if s := see(3*time.Minute, sense.Reading{Idle: 2 * time.Minute, Input: &sense.Input{}}); s.State != Unused {
		t.Fatalf("the bump counted later: %s", s.State)
	}
	if s := see(4*time.Minute, sense.Reading{Input: &sense.Input{Keys: 1, ActiveSeconds: 1}}); s.State != Active {
		t.Fatalf("one key press: %s %v", s.State, s.Reasons)
	}

	see = feed(c)
	if s := see(time.Minute, sense.Reading{Input: &sense.Input{MotionSeconds: 3, ActiveSeconds: 3}}); s.State != Active {
		t.Fatalf("someone moving the mouse: %s", s.State)
	}
	if s := see(61*time.Second, sense.Reading{Input: nil}); s.State != Active {
		t.Fatalf("a source that doesn't tell must not be doubted: %s", s.State)
	}

	// A jittery mouse: movement every second, nothing else.
	see = feed(c)
	jitter := &sense.Input{MotionSeconds: 60, ActiveSeconds: 60}
	var s Status
	for m := range 40 {
		s = see(time.Duration(m)*time.Minute, sense.Reading{Input: jitter})
	}
	if s.State != Unused || s.Reasons[0] != "motion_only" {
		t.Fatalf("jitter: %s %v", s.State, s.Reasons)
	}
	if s := see(41*time.Minute, sense.Reading{Input: &sense.Input{Clicks: 1, ActiveSeconds: 60, MotionSeconds: 60}}); s.State != Active {
		t.Fatalf("a click after jitter: %s", s.State)
	}
	c.FilterMotion = false
	see = feed(c)
	if s := see(time.Minute, sense.Reading{Input: bump}); s.State != Active {
		t.Fatalf("filter off: %s", s.State)
	}
}

func TestSSHInput(t *testing.T) {
	for _, count := range []bool{false, true} {
		c := cfg
		c.CountSSHInput = count
		see := feed(c)
		t0 := time.Date(2026, 12, 21, 9, 0, 0, 0, time.UTC)
		typed := t0.Add(time.Hour)
		r := sense.Reading{Idle: 2 * time.Hour, Locked: true, NoSession: true, Terminal: &typed}
		before := t0.Add(-time.Minute)
		if s := see(time.Minute, sense.Reading{Idle: time.Hour, Terminal: &before}); s.State != Unused || !s.IgnoredInput.IsZero() {
			t.Fatalf("typed before we started: %+v", s)
		}
		s := see(time.Hour+time.Second, r)
		if count && (s.State != Active || s.Reasons[0] != "ssh_input" || s.InputSource != sense.SourceSSH) {
			t.Fatalf("counted: %+v", s)
		}
		if !count && (s.State != Unused || !s.IgnoredInput.Equal(typed)) {
			t.Fatalf("not counted, but it must be on record: %+v", s)
		}
		if s := see(time.Hour+5*time.Minute, r); count && s.State != Present {
			t.Fatalf("5 min later: %s", s.State)
		}
		if s := see(time.Hour+11*time.Minute, r); s.State != Unused {
			t.Fatalf("11 min later: %s", s.State)
		}
	}
}

func TestDisplayOffNobodyWatches(t *testing.T) {
	c := cfg
	c.Weights = map[string]float64{sense.KindAudio: 0.7, sense.KindCamera: 1, sense.KindBluetooth: 0.3}
	state := func(display, kind string, pid int) State {
		see := feed(c)
		see(time.Second, sense.Reading{})
		return see(20*time.Minute, sense.Reading{Idle: 19 * time.Minute, Display: display,
			Evidence: []sense.Evidence{{Kind: kind, PID: pid}}}).State
	}
	for _, x := range []struct {
		display, kind string
		pid           int
		want          State
	}{
		{"on", sense.KindAudio, 5, Present},
		{"", sense.KindAudio, 5, Present},
		{"off", sense.KindAudio, 5, Unused},
		{"off", sense.KindCamera, 5, Present}, // a call
		{"on", sense.KindBluetooth, 0, Present},
		{"on", sense.KindAudio, 0, Unused}, // no process
	} {
		if got := state(x.display, x.kind, x.pid); got != x.want {
			t.Errorf("%s with display %q: %s, want %s", x.kind, x.display, got, x.want)
		}
	}
	// None of it wakes an unused machine.
	see := feed(c)
	if s := see(time.Hour, sense.Reading{Idle: 2 * time.Hour, Display: "on", Evidence: []sense.Evidence{{Kind: sense.KindBluetooth}}}); s.State != Unused {
		t.Fatalf("a phone in range woke it: %s", s.State)
	}
}

// Input that the counts don't show (a virtual keyboard) is never doubted.
func TestUncountedInputIsTrusted(t *testing.T) {
	c := cfg
	c.FilterMotion = true
	see := feed(c)
	for m := 1; m < 45; m++ {
		if s := see(time.Duration(m)*time.Minute, sense.Reading{Input: &sense.Input{}}); s.State != Active {
			t.Fatalf("minute %d: %s %v", m, s.State, s.Reasons)
		}
	}
}

// Mouse only before the lid was closed; the next morning is a new day.
func TestMotionTimerEndsWithSleep(t *testing.T) {
	c := cfg
	c.FilterMotion = true
	t0 := time.Date(2026, 12, 21, 9, 0, 0, 0, time.UTC)
	mouse := sense.Reading{Source: sense.SourceHID, Input: &sense.Input{MotionSeconds: 20, ActiveSeconds: 20}}
	at := func(m *Machine, d time.Duration, r sense.Reading) Status {
		r.At = t0.Add(d)
		s, _ := m.Update(r)
		return s
	}
	m := New(c)
	m.LatchAfter(t0)
	at(m, time.Minute, mouse)
	m.LatchAfter(t0.Add(12 * time.Hour))
	if s := at(m, 12*time.Hour+time.Minute, mouse); s.State != Active {
		t.Fatalf("after a wake: %s %v", s.State, s.Reasons)
	}
	locked := sense.Reading{Source: sense.SourceHID, Locked: true, Idle: time.Hour}
	at(m, 14*time.Hour, locked)
	if s := at(m, 15*time.Hour, mouse); s.State != Active {
		t.Fatalf("after a lock: %s %v", s.State, s.Reasons)
	}
}

// A bump stays one, also when something else moves the state in between.
func TestBumpStaysRejected(t *testing.T) {
	c := cfg
	c.FilterMotion, c.CountSSHInput = true, true
	c.Weights = map[string]float64{sense.KindAudio: 0.7}
	music := []sense.Evidence{{Kind: sense.KindAudio, PID: 5}}
	see := feed(c)
	see(time.Minute, sense.Reading{Evidence: music, Input: &sense.Input{MotionSeconds: 1, ActiveSeconds: 1}})
	typed := time.Date(2026, 12, 21, 9, 6, 0, 0, time.UTC)
	if s := see(6*time.Minute, sense.Reading{Idle: 5 * time.Minute, Evidence: music, Input: &sense.Input{}, Terminal: &typed}); s.State != Active {
		t.Fatalf("typing over SSH: %s", s.State)
	}
	if s := see(17*time.Minute, sense.Reading{Idle: 16 * time.Minute, Evidence: music, Input: &sense.Input{}, Terminal: &typed}); s.State != Unused {
		t.Fatalf("music alone held it: %s %v", s.State, s.Reasons)
	}
}

// Opening a remote shell is on record even if no typing was seen.
func TestRemoteShellIsIgnoredInput(t *testing.T) {
	see := feed(cfg)
	opened := time.Date(2026, 12, 21, 9, 5, 0, 0, time.UTC)
	see(time.Minute, sense.Reading{Idle: time.Hour})
	if s := see(6*time.Minute, sense.Reading{Idle: time.Hour, Shell: &opened}); s.State != Unused || !s.IgnoredInput.Equal(opened) {
		t.Fatalf("%+v", s)
	}
}
