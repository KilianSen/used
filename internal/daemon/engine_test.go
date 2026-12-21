package daemon

import (
	"testing"
	"time"

	"github.com/KilianSen/used/internal/osession"
	"github.com/KilianSen/used/internal/presence"
	"github.com/KilianSen/used/internal/sense"
	"github.com/KilianSen/used/internal/workload"
)

var pcfg = presence.Config{
	IdleAfter: 2 * time.Minute, UnusedAfter: 10 * time.Minute, PresentMax: 45 * time.Minute,
	EvidenceHold: 30 * time.Second, LockIsUnused: true,
}

// fakeProbe is the Windows system probe without anyone logging in by hand.
type fakeProbe struct {
	now *time.Time
	r   sense.Reading
}

func (f *fakeProbe) Read() (sense.Reading, error) { r := f.r; r.At = *f.now; return r, nil }
func (f *fakeProbe) Close() error                 { return nil }

func newTestEngine(t *testing.T) (*Engine, *time.Time) {
	t.Helper()
	now := time.Date(2026, 12, 12, 6, 0, 0, 0, time.UTC)
	reg, err := workload.NewRegistry(nil, time.Hour)
	if err != nil {
		t.Fatal(err)
	}
	m := presence.New(pcfg)
	m.LatchAfter(now)
	probe := &fakeProbe{now: &now, r: sense.Reading{Source: sense.SourceNone}}
	e := NewEngine(probe, m, reg, false).WithAgents(pcfg, func(u string) string { return "h:" + u })
	e.clock = func() time.Time { return now }
	e.slept = func() time.Duration { return 0 }
	return e, &now
}

func TestEngineAgents(t *testing.T) {
	e, now := newTestEngine(t)
	step := func(d time.Duration) Snapshot { *now = now.Add(d); return e.Tick() }

	if s := step(time.Second); s.Status.State != presence.Unused || !s.Changed {
		t.Fatalf("start: %s", s.Status.State)
	}

	// Agent connects (auto-logon): its idle counter starts at logon, which
	// must not count.
	sess := osession.Info{ID: "1", User: "kilia"}
	gen, _ := e.AgentConnect(sess)
	e.AgentReading("1", gen, sense.Reading{Idle: 5 * time.Second, Source: sense.SourceHID})
	if s := step(time.Second); s.Status.State != presence.Unused || len(s.Status.Sessions) != 1 {
		t.Fatalf("auto-logon: %s, %d sessions", s.Status.State, len(s.Status.Sessions))
	}

	// Someone types.
	*now = now.Add(500 * time.Millisecond)
	e.AgentReading("1", gen, sense.Reading{Idle: 0, Source: sense.SourceHID})
	s := step(time.Second)
	if s.Status.State != presence.Active || !s.Changed || s.Status.Sessions[0].UserHash != "h:kilia" {
		t.Fatalf("input: %+v", s.Status)
	}
	if s.Status.LastUsed == nil || !s.Status.LastUsed.Equal(*now) {
		t.Fatalf("last_used %v", s.Status.LastUsed)
	}

	// The agent keeps the session active as readings arrive.
	for range 3 {
		e.AgentReading("1", gen, sense.Reading{Idle: 0, Source: sense.SourceHID})
		if s := step(time.Second); s.Status.State != presence.Active || s.Changed {
			t.Fatalf("steady: %s changed=%t", s.Status.State, s.Changed)
		}
	}

	// It goes silent: lost after agentStale, machine falls back to the system probe.
	step(3 * time.Second)
	if s := step(3 * time.Second); len(s.Lost) != 1 || s.Status.State != presence.Unused || e.HasAgent("1") {
		t.Fatalf("lost: %d lost, %s", len(s.Lost), s.Status.State)
	}
}

func TestEngineOneAgentPerSession(t *testing.T) {
	e, now := newTestEngine(t)
	sess := osession.Info{ID: "2", User: "u"}
	first, ok := e.AgentConnect(sess)
	if !ok {
		t.Fatal("first agent refused")
	}
	if _, ok := e.AgentConnect(sess); ok {
		t.Fatal("second agent accepted while the first is live")
	}
	// The first goes silent: a new one may take over, and the old stream
	// learns it was dropped.
	*now = now.Add(agentStale + time.Second)
	second, ok := e.AgentConnect(sess)
	if !ok {
		t.Fatal("replacement for a stale agent refused")
	}
	if e.AgentReading("2", first, sense.Reading{Source: sense.SourceHID}) {
		t.Fatal("dropped agent's reading accepted")
	}
	if e.AgentGone("2", first) {
		t.Fatal("old generation removed the new agent")
	}
	if !e.AgentReading("2", second, sense.Reading{Source: sense.SourceHID}) || !e.AgentGone("2", second) {
		t.Fatal("current agent not handled")
	}
}

func TestEngineSuspend(t *testing.T) {
	e, now := newTestEngine(t)
	gen, _ := e.AgentConnect(osession.Info{ID: "1"})
	*now = now.Add(500 * time.Millisecond)
	e.AgentReading("1", gen, sense.Reading{Source: sense.SourceHID})
	*now = now.Add(time.Second)
	if s := e.Tick(); s.Status.State != presence.Active {
		t.Fatalf("before sleep: %s", s.Status.State)
	}
	slept := *now
	*now = now.Add(8 * time.Hour) // asleep: no ticks, no readings
	s := e.Tick()
	if len(s.Lost) != 0 || !e.HasAgent("1") {
		t.Fatal("agent counted as lost after sleep")
	}
	if !s.SuspendedAt.Equal(slept) || s.SuspendedFrom != presence.Active {
		t.Fatalf("sleep not reported: at %v from %q", s.SuspendedAt, s.SuspendedFrom)
	}
	if s.Status.State != presence.Unused {
		t.Fatalf("after wake, the pre-sleep reading counted: %s", s.Status.State)
	}
	// Fresh input after waking counts again.
	*now = now.Add(500 * time.Millisecond)
	e.AgentReading("1", gen, sense.Reading{Source: sense.SourceHID})
	*now = now.Add(time.Second)
	if s := e.Tick(); s.Status.State != presence.Active {
		t.Fatalf("input after wake: %s", s.Status.State)
	}
}

// On Linux and macOS Go's clock stands still during sleep: only the OS's
// count of time asleep shows it.
func TestEngineSleepWithoutGap(t *testing.T) {
	e, now := newTestEngine(t)
	var slept time.Duration
	e.slept = func() time.Duration { return slept }
	gen, _ := e.AgentConnect(osession.Info{ID: "1"})
	*now = now.Add(500 * time.Millisecond)
	e.AgentReading("1", gen, sense.Reading{Source: sense.SourceHID})
	*now = now.Add(time.Second)
	if s := e.Tick(); s.Status.State != presence.Active || !s.SuspendedAt.IsZero() {
		t.Fatalf("before sleep: %+v", s)
	}
	for _, from := range []presence.State{presence.Active, presence.Unused} {
		slept += 8 * time.Hour
		*now = now.Add(time.Second)
		s := e.Tick()
		if !s.Asleep || s.SuspendedFrom != from || !s.ResumedAt.Equal(*now) || s.Status.State != presence.Unused {
			t.Fatalf("sleep while %s: %+v", from, s)
		}
	}
	*now = now.Add(time.Second)
	if s := e.Tick(); s.Asleep || !s.SuspendedAt.IsZero() {
		t.Fatalf("awake, but sleep reported: %+v", s)
	}
}

func TestEngineOverrideReachesLaterAgents(t *testing.T) {
	e, now := newTestEngine(t)
	if err := e.SetOverride("release", 0, true); err != nil {
		t.Fatal(err)
	}
	gen, _ := e.AgentConnect(osession.Info{ID: "1"})
	e.AgentReading("1", gen, sense.Reading{Idle: 0, Source: sense.SourceHID})
	*now = now.Add(time.Second)
	if s := e.Tick(); s.Status.State != presence.Unused || s.Status.Sessions[0].Reasons[0] != "override:release" {
		t.Fatalf("sticky release not applied to new agent: %+v", s.Status.Sessions)
	}
}

// On Linux the desktop tells idle time and the system probe sees the devices.
func TestEngineInputOnlyIfBothSawIt(t *testing.T) {
	c := pcfg
	c.FilterMotion = true
	bump := &sense.Input{MotionSeconds: 1, ActiveSeconds: 1}
	for name, x := range map[string]struct {
		deviceIdle time.Duration
		want       presence.State
	}{
		"a bump both saw":                 {0, presence.Unused},
		"typing through a virtual device": {30 * time.Second, presence.Active},
	} {
		e, now := newTestEngine(t)
		e.WithAgents(c, func(string) string { return "" })
		p := e.probe.(*fakeProbe) //nolint:forcetypeassert // newTestEngine made it
		gen, _ := e.AgentConnect(osession.Info{ID: "1"})
		*now = now.Add(5 * time.Second)
		e.AgentReading("1", gen, sense.Reading{Source: sense.SourceCompositor})
		p.r = sense.Reading{Source: sense.SourceHID, Idle: x.deviceIdle, Input: bump, Locked: true}
		if s := e.Tick(); s.Status.State != x.want {
			t.Errorf("%s: %s %v", name, s.Status.State, s.Status.Reasons)
		}
	}
}
