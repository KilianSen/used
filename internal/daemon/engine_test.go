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
	gen := e.AgentConnect(sess)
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

func TestEngineAgentReplacedAndGone(t *testing.T) {
	e, now := newTestEngine(t)
	sess := osession.Info{ID: "2", User: "u"}
	old := e.AgentConnect(sess)
	cur := e.AgentConnect(sess) // agent restarted
	e.AgentReading("2", old, sense.Reading{Idle: 0, Source: sense.SourceHID})
	*now = now.Add(time.Second)
	if s := e.Tick(); len(s.Status.Sessions) != 0 {
		t.Fatalf("old generation's reading was used")
	}
	if e.AgentGone("2", old) {
		t.Fatal("old generation removed the new agent")
	}
	if !e.AgentGone("2", cur) || e.HasAgent("2") {
		t.Fatal("current agent not removed")
	}
}

func TestEngineSuspendIsNotLoss(t *testing.T) {
	e, now := newTestEngine(t)
	gen := e.AgentConnect(osession.Info{ID: "1"})
	e.AgentReading("1", gen, sense.Reading{Source: sense.SourceHID, Idle: time.Hour})
	*now = now.Add(time.Second)
	e.Tick()
	*now = now.Add(8 * time.Hour) // laptop slept; no tick, no readings
	if s := e.Tick(); len(s.Lost) != 0 || !e.HasAgent("1") {
		t.Fatal("agent counted as lost after sleep")
	}
}

func TestEngineOverrideReachesLaterAgents(t *testing.T) {
	e, now := newTestEngine(t)
	if err := e.SetOverride("release", 0, true); err != nil {
		t.Fatal(err)
	}
	gen := e.AgentConnect(osession.Info{ID: "1"})
	e.AgentReading("1", gen, sense.Reading{Idle: 0, Source: sense.SourceHID})
	*now = now.Add(time.Second)
	if s := e.Tick(); s.Status.State != presence.Unused || s.Status.Sessions[0].Reasons[0] != "override:release" {
		t.Fatalf("sticky release not applied to new agent: %+v", s.Status.Sessions)
	}
}
