package daemon

import (
	"slices"
	"testing"
	"time"

	"github.com/KilianSen/used/internal/history"
	"github.com/KilianSen/used/internal/power"
	"github.com/KilianSen/used/internal/presence"
	"github.com/KilianSen/used/internal/sense"
)

// An override that leaves the state as it was is still noted in the history,
// so the forecast doesn't take a hold for use, nor a release for nobody. The
// notes change no answer about use, nor a restore.
func TestOverrideNoted(t *testing.T) {
	d := systemDaemon(t, false)
	d.cfg.Restore.Allow = []string{"sleep"}
	d.cfg.Restore.MaxAge = 24 * time.Hour
	d.powerCan = func(power.Action) error { return nil }
	p := probeOf(d)
	var input time.Time // the last
	tick := func() {
		*p.now = p.now.Add(20 * time.Second)
		p.r = sense.Reading{Source: sense.SourceHID, Idle: p.now.Sub(input)}
		d.step()
	}
	wait := func(d time.Duration) {
		for end := p.now.Add(d); p.now.Before(end); {
			tick()
		}
	}
	start := *p.now
	input = p.now.Add(20 * time.Second)
	tick()                // active
	wait(5 * time.Minute) // present
	if err := d.engine.SetOverride("hold", 14*time.Hour, false); err != nil {
		t.Fatal(err)
	}
	tick()
	held := *p.now
	wait(15 * time.Hour) // the hold ran out: unused
	if err := d.engine.SetOverride("release", 0, true); err != nil {
		t.Fatal(err)
	}
	tick()
	var slept time.Duration
	d.engine.slept = func() time.Duration { return slept }
	*p.now = p.now.Add(time.Hour)
	slept = time.Hour
	input = p.now.Add(20 * time.Second) // the release goes on
	tick()
	woke := *p.now
	wait(time.Minute)

	all := d.hist.Query(time.Time{}, p.now.Add(time.Hour)).Transitions
	note := func(at time.Time, s presence.State, reason string) bool {
		return slices.ContainsFunc(all, func(tr history.Transition) bool {
			return tr.At.Equal(at) && tr.From == s && tr.To == s && slices.Equal(tr.Reasons, []string{reason})
		})
	}
	if !note(held, presence.Present, "override:hold") || !note(woke, presence.Unused, "override:release") {
		t.Fatalf("notes missing: %+v", all)
	}

	// The same history without the notes answers the same.
	plain := history.New(0)
	for _, tr := range all {
		if tr.From != tr.To {
			plain.Record(tr)
		}
	}
	for at := start; at.Before(*p.now); at = at.Add(time.Minute) {
		a, b := d.hist.Query(at, *p.now), plain.Query(at, *p.now)
		a.Transitions, b.Transitions = nil, nil
		if !same(a, b) {
			t.Fatalf("since %s:\n%+v\n%+v", at, a, b)
		}
	}
	at := woke.Add(-10 * time.Minute)
	if act, was, no := d.restoreAction(at, *p.now); no != nil || act != power.ActSleep || was != history.Asleep {
		t.Errorf("restore to %s: %s %s %+v", at, act, was, no)
	}
}

func same(a, b history.Report) bool {
	eq := func(x, y *time.Time) bool { return x == nil && y == nil || x != nil && y != nil && x.Equal(*y) }
	return a.Since.Equal(b.Since) && a.Until.Equal(b.Until) && eq(a.CoveredFrom, b.CoveredFrom) && a.Complete == b.Complete &&
		a.Used == b.Used && a.UsedSeconds == b.UsedSeconds && eq(a.FirstUsedAt, b.FirstUsedAt) && eq(a.LastUsedAt, b.LastUsedAt) &&
		a.StateAtSince == b.StateAtSince && eq(a.StateUntil, b.StateUntil) && a.IgnoredInput == b.IgnoredInput
}
