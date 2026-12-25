package forecast

import (
	"bufio"
	"encoding/json"
	"math"
	"math/rand/v2"
	"os"
	"slices"
	"testing"
	"time"

	"github.com/KilianSen/used/internal/history"
	"github.com/KilianSen/used/internal/presence"
)

const idleAfter = 2 * time.Minute

var monday = time.Date(2026, 1, 5, 0, 0, 0, 0, time.UTC)

// person writes a history the way the daemon would.
type person struct {
	r  *rand.Rand
	ts []history.Transition
}

func newPerson(seed uint64) *person {
	p := &person{r: rand.New(rand.NewPCG(seed, 1))} //nolint:gosec // a simulation, the same every run
	p.to(monday, presence.Unused, "no_session")
	return p
}

func (p *person) to(at time.Time, s presence.State, reason string) {
	var from presence.State
	if n := len(p.ts); n > 0 {
		from = p.ts[n-1].To
	}
	p.ts = append(p.ts, history.Transition{At: at, From: from, To: s, Reasons: []string{reason}})
}

func (p *person) minutes(mean, spread float64) time.Duration {
	return time.Duration(max(mean+p.r.NormFloat64()*spread, 1) * float64(time.Minute))
}

// work is a session at the machine with breaks, from about from to about to.
func (p *person) work(from, to time.Time, breakMean float64) {
	if n := len(p.ts); n > 0 && !from.After(p.ts[n-1].At) {
		return
	}
	for at := from; ; {
		p.to(at, presence.Active, "input")
		last := at.Add(p.minutes(50, 20))
		pause := time.Duration((3 + p.r.ExpFloat64()*breakMean) * float64(time.Minute))
		if last.Add(pause).After(to) {
			pause = 24 * time.Hour
		}
		p.to(last.Add(idleAfter), presence.Present, "recent_input")
		if pause > 10*time.Minute {
			p.to(last.Add(10*time.Minute), presence.Unused, "idle")
		}
		if pause >= 24*time.Hour {
			return
		}
		at = last.Add(pause)
	}
}

func day(n int, hour float64) time.Time {
	return monday.AddDate(0, 0, n).Add(time.Duration(hour * float64(time.Hour)))
}

// office: weekdays about 8 to 17 with a day off now and then, some evenings.
func office(seed uint64, days int, start func(day int) float64) *person {
	p := newPerson(seed)
	for d := range days {
		if d%7 < 5 && p.r.Float64() > 0.1 {
			h := start(d)
			p.work(day(d, h).Add(p.minutes(30, 20)), day(d, h+9), 12)
		}
		if p.r.Float64() < 0.3 {
			p.work(day(d, 20).Add(p.minutes(30, 20)), day(d, 22), 5)
		}
	}
	return p
}

func eight(int) float64 { return 8 }

func TestBeatsSimplerGuesses(t *testing.T) {
	shifted := func(d int) float64 { // starts three hours later from week 6 on
		if d >= 42 {
			return 11
		}
		return 8
	}
	for name, start := range map[string]func(int) float64{"office": eight, "new routine": shifted} {
		for seed := range uint64(5) {
			const days = 84
			ts, end := office(seed, days, start).ts, day(days, 0)
			for _, d := range []time.Duration{time.Hour, 2 * time.Hour, 8 * time.Hour} {
				s := ReplayUse(ts, end, time.UTC, idleAfter, d)
				t.Logf("%s/%d use within %s: %+v", name, seed, d, s)
				if s.N < 500 || s.Model >= 0.9*s.Rate || s.Model >= 0.9*s.LastWeek {
					t.Errorf("%s/%d use within %s: not better than simpler guesses: %+v", name, seed, d, s)
				}
			}
			s := ReplayBreaks(ts, end, time.UTC, idleAfter, 10*time.Minute)
			t.Logf("%s/%d breaks: %+v", name, seed, s)
			if s.N < 200 || s.Model >= 1.02*s.Rate {
				t.Errorf("%s/%d breaks: worse than the average: %+v", name, seed, s)
			}
		}
	}
}

// Without a pattern there's nothing to learn, and it mustn't invent one.
func TestNoPattern(t *testing.T) {
	for seed := range uint64(5) {
		p := newPerson(seed)
		const days = 84
		for at := day(0, 1); at.Before(day(days, 0)); at = at.Add(time.Duration((2 + p.r.ExpFloat64()*8) * float64(time.Hour))) {
			p.work(at, at.Add(time.Hour), 5)
		}
		s := ReplayUse(p.ts, day(days, 0), time.UTC, idleAfter, 2*time.Hour)
		t.Logf("%d: %+v", seed, s)
		if s.N < 500 || s.Model > 1.08*s.Rate {
			t.Errorf("%d: found a pattern that isn't there: %+v", seed, s)
		}
	}
}

func TestForecast(t *testing.T) {
	const days = 56
	m := Train(office(1, days, eight).ts, day(days, 0), time.UTC, idleAfter)
	if !m.Enough() {
		t.Fatalf("%.1f days aren't enough?", m.Days())
	}
	night, morning := m.UsedWithin(day(days, 1), 4*time.Hour), m.UsedWithin(day(days, 7.5), 4*time.Hour)
	if night > 0.1 || morning < 0.7 {
		t.Errorf("used within 4h: %.2f at 01:00, %.2f at 07:30", night, morning)
	}
	if sat := m.UsedWithin(day(days+5, 7.5), 4*time.Hour); sat > 0.3 {
		t.Errorf("Saturday morning %.2f", sat)
	}
	next, ok := m.NextUse(day(days, 1))
	if h := next.Sub(day(days, 0)).Hours(); !ok || h < 7.5 || h > 10 {
		t.Errorf("next use %s %t, want Monday around 8:30", next, ok)
	}
	if early, late := m.BackWithin(day(days, 11), 3*time.Minute, 10*time.Minute), m.BackWithin(day(days, 11), 3*time.Hour, 10*time.Minute); early < 0.4 || late > 0.3 {
		t.Errorf("back within 10m: %.2f after 3m, %.2f after 3h", early, late)
	}
}

func TestNoData(t *testing.T) {
	m := Train(nil, monday, time.UTC, idleAfter)
	if m.Enough() || m.Days() != 0 {
		t.Error("enough without data")
	}
	for _, p := range []float64{m.UsedWithin(monday, time.Hour), m.BackWithin(monday, time.Minute, time.Hour)} {
		if math.IsNaN(p) || p <= 0 || p >= 1 {
			t.Errorf("probability %v", p)
		}
	}
	if s := ReplayUse(nil, monday, time.UTC, idleAfter, time.Hour); s.N != 0 {
		t.Errorf("replayed nothing: %+v", s)
	}
}

// Only watched time that nobody set by hand teaches anything.
func TestSkips(t *testing.T) {
	p := newPerson(0)
	p.to(day(0, 1), presence.Present, "override:hold")
	p.to(day(0, 2), presence.Unused, "override:release")
	p.to(day(0, 3), presence.Unused, "ignored_input") // during the release
	p.to(day(0, 4), presence.Active, "input")
	p.to(day(0, 5), history.Unknown, "daemon_stopped")
	p.to(day(0, 6), history.Off, "powered_off")
	p.to(day(0, 7), presence.Unused, "booted")
	want := []segment{
		{day(0, 0), day(0, 1), unused},
		{day(0, 1), day(0, 4), skip},
		{day(0, 4), day(0, 5), used},
		{day(0, 5), day(0, 6), skip},
		{day(0, 6), day(0, 8), unused},
	}
	got := segments(p.ts, day(0, 8))
	if len(got) != len(want) {
		t.Fatalf("got %v", got)
	}
	for i := range want {
		if got[i] != want[i] {
			t.Errorf("segment %d: got %v, want %v", i, got[i], want[i])
		}
	}
}

func TestPauses(t *testing.T) {
	p := newPerson(0)
	p.to(day(0, 1), presence.Active, "input")
	p.to(day(0, 2), presence.Present, "recent_input") // last input 2 min before
	p.to(day(0, 2.5), presence.Unused, "idle")
	p.to(day(0, 3), presence.Active, "input")
	p.to(day(0, 4), presence.Unused, "locked") // left right then
	p.to(day(0, 5), history.Unknown, "daemon_stopped")
	p.to(day(0, 6), presence.Active, "input")
	got := pauses(p.ts, day(0, 7), idleAfter)
	want := []pause{
		{day(0, 2).Add(-idleAfter), time.Hour + idleAfter, true},
		{day(0, 4), time.Hour, false},
	}
	if len(got) != len(want) || got[0] != want[0] || got[1] != want[1] {
		t.Errorf("got %v, want %v", got, want)
	}
}

// A break after typing over SSH begins at the last input, like any other.
func TestPauseAfterSSH(t *testing.T) {
	p := newPerson(0)
	p.to(day(0, 1), presence.Active, "ssh_input")
	p.to(day(0, 2), presence.Present, "ssh_input")
	p.to(day(0, 3), presence.Active, "input")
	want := pause{day(0, 2).Add(-idleAfter), time.Hour + idleAfter, true}
	if got := pauses(p.ts, day(0, 3.5), idleAfter); len(got) != 1 || got[0] != want {
		t.Errorf("got %v, want %v", got, want)
	}
}

// A mouse that moves by itself is nobody.
func TestJitterIsNoUse(t *testing.T) {
	p := newPerson(0)
	p.to(day(0, 1), presence.Active, "input")
	p.to(day(0, 2), presence.Unused, "locked")
	p.to(day(0, 3), presence.Active, "input") // the mouse
	p.to(day(0, 3.5), presence.Unused, "motion_only")
	p.to(day(0, 5), presence.Active, "input") // someone, then the mouse
	p.to(day(0, 7), presence.Unused, "motion_only")
	p.to(day(0, 8), presence.Active, "input")
	left := day(0, 7).Add(-motionOnly)

	segs := []segment{
		{day(0, 0), day(0, 1), unused},
		{day(0, 1), day(0, 2), used},
		{day(0, 2), day(0, 3), unused},
		{day(0, 3), day(0, 3.5), skip},
		{day(0, 3.5), day(0, 5), unused},
		{day(0, 5), left, used},
		{left, day(0, 7), skip},
		{day(0, 7), day(0, 8), unused},
		{day(0, 8), day(0, 9), used},
	}
	if got := segments(p.ts, day(0, 9)); !slices.Equal(got, segs) {
		t.Errorf("segments: got %v, want %v", got, segs)
	}
	breaks := []pause{
		{day(0, 2), 3 * time.Hour, true}, // the mouse didn't end it
		{left, time.Hour + motionOnly, true},
	}
	if got := pauses(p.ts, day(0, 9), idleAfter); !slices.Equal(got, breaks) {
		t.Errorf("breaks: got %v, want %v", got, breaks)
	}
}

// Entries at the same moment leave no break to take back.
func TestJitterAfterEmptyBreak(t *testing.T) {
	p := newPerson(0)
	p.to(day(0, 1), presence.Active, "input")
	p.to(day(0, 2), presence.Unused, "locked")
	p.to(day(0, 2), presence.Active, "input")
	p.to(day(0, 2.5), presence.Unused, "motion_only")
	p.to(day(0, 3), presence.Active, "input")
	want := pause{day(0, 2), time.Hour, true}
	if got := pauses(p.ts, day(0, 4), idleAfter); len(got) != 1 || got[0] != want {
		t.Errorf("got %v, want %v", got, want)
	}
}

// Training must not see the future, or the replay proves nothing.
func TestNoPeeking(t *testing.T) {
	ts, cut := office(3, 56, eight).ts, day(28, 12)
	var before []history.Transition
	for _, tr := range ts {
		if tr.At.Before(cut) {
			before = append(before, tr)
		}
	}
	a, b := Train(ts, cut, time.UTC, idleAfter), Train(before, cut, time.UTC, idleAfter)
	for h := range 48 {
		at := cut.Add(time.Duration(h) * time.Hour)
		if a.UsedWithin(at, 3*time.Hour) != b.UsedWithin(at, 3*time.Hour) ||
			a.BackWithin(at, 5*time.Minute, 10*time.Minute) != b.BackWithin(at, 5*time.Minute, 10*time.Minute) {
			t.Fatalf("the future changed the forecast for %s", at)
		}
	}
}

// Clocks change: 08:30 stays 08:30.
func TestDaylightSaving(t *testing.T) {
	loc, err := time.LoadLocation("Europe/Berlin")
	if err != nil {
		t.Skip(err)
	}
	p := &person{}
	p.to(time.Date(2026, 2, 2, 0, 0, 0, 0, loc), presence.Unused, "no_session")
	for d := range 55 { // to the day before the clocks change on March 29
		at := time.Date(2026, 2, 2+d, 8, 35, 0, 0, loc)
		p.to(at, presence.Active, "input")
		p.to(at.Add(time.Hour), presence.Unused, "locked")
	}
	m := Train(p.ts, time.Date(2026, 3, 29, 0, 0, 0, 0, loc), loc, idleAfter)
	next, ok := m.NextUse(time.Date(2026, 3, 31, 0, 0, 0, 0, loc))
	if want := time.Date(2026, 3, 31, 9, 0, 0, 0, loc); !ok || !next.Equal(want) {
		t.Errorf("next use by %s, want %s", next.In(loc), want)
	}
}

// TestReplayFile checks a real history:
//
//	USED_HISTORY=/path/to/history.jsonl go test -run ReplayFile -v ./internal/forecast
func TestReplayFile(t *testing.T) {
	path := os.Getenv("USED_HISTORY")
	if path == "" {
		t.Skip("USED_HISTORY not set")
	}
	f, err := os.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	var ts []history.Transition
	for sc := bufio.NewScanner(f); sc.Scan(); {
		var tr history.Transition
		if json.Unmarshal(sc.Bytes(), &tr) == nil {
			ts = append(ts, tr)
		}
	}
	if len(ts) == 0 {
		t.Fatal("no transitions")
	}
	end := ts[len(ts)-1].At
	t.Logf("%d transitions, %.1f days watched", len(ts), Train(ts, end, time.Local, idleAfter).Days())
	for _, d := range []time.Duration{time.Hour, 2 * time.Hour, 8 * time.Hour} {
		t.Logf("use within %s: %+v", d, ReplayUse(ts, end, time.Local, idleAfter, d))
	}
	t.Logf("back within 10m: %+v", ReplayBreaks(ts, end, time.Local, idleAfter, 10*time.Minute))
}

// Friday evening is followed by a weekend: only past Fridays know what that
// brings, not the other weekdays, whose next morning is a working one.
func TestFridayEvening(t *testing.T) {
	const days = 61
	ts := office(1, days, eight).ts
	fri := day(60, 18)
	m := Train(ts, fri, time.UTC, idleAfter)
	next, ok := m.NextUse(fri)
	if !ok || next.Before(day(60, 20)) || !next.Before(day(61, 0)) && next.Before(day(61, 20)) {
		t.Errorf("next use after Friday 18:00 by %s %t, want an evening session or later", next, ok)
	}
}

// strict works Monday to Friday from 8 to 17, nothing else.
func strict(days int) *person {
	p := newPerson(0)
	for d := range days {
		if d%7 < 5 {
			p.to(day(d, 8), presence.Active, "input")
			p.to(day(d, 17), presence.Unused, "locked")
		}
	}
	return p
}

// Leaving at a time the machine is normally in use: no past day like this one
// tells when they come back, and the weekends mustn't answer for them.
func TestUnusualDeparture(t *testing.T) {
	p := strict(7*8 + 4)
	fri := day(7*8+4, 13)
	p.to(day(7*8+4, 8), presence.Active, "input")
	p.to(fri, presence.Unused, "locked")
	m := Train(p.ts, fri.Add(time.Minute), time.UTC, idleAfter)
	at := fri.Add(time.Minute)
	if s := m.Support(at, 4*time.Hour); s >= 1 {
		t.Errorf("support %.2f from days it was in use", s)
	}
	if next, ok := m.NextUse(at); ok && next.Before(day(7*9, 8)) {
		t.Errorf("next use by %s, before Monday morning", next)
	}
	if s := m.Support(day(7*8+4, 18), 4*time.Hour); s < 4 { // after work: every past Friday, and more
		t.Errorf("support after work %.2f", s)
	}
}

// A hold set while someone was there, and a release that outlasted a sleep,
// are set by hand: they teach nothing.
func TestOverrideNotes(t *testing.T) {
	p := newPerson(0)
	p.to(day(0, 1), presence.Active, "input")
	p.to(day(0, 2), presence.Present, "recent_input")
	p.to(day(0, 2), presence.Present, "override:hold") // a note: no change of state
	p.to(day(0, 16), presence.Present, "recent_input") // cleared
	p.to(day(0, 17), presence.Unused, "idle")
	p.to(day(0, 18), presence.Unused, "override:release")
	p.to(day(0, 19), history.Asleep, "suspended")
	p.to(day(0, 20), presence.Unused, "resumed")
	p.to(day(0, 20), presence.Unused, "override:release")
	p.to(day(0, 21), presence.Unused, "ignored_input")
	p.to(day(0, 22), presence.Unused, "idle") // cleared
	want := []segment{
		{day(0, 0), day(0, 1), unused},
		{day(0, 1), day(0, 2), used},
		{day(0, 2), day(0, 16), skip},
		{day(0, 16), day(0, 17), used},
		{day(0, 17), day(0, 18), unused},
		{day(0, 18), day(0, 19), skip},
		{day(0, 19), day(0, 20), unused},
		{day(0, 20), day(0, 22), skip},
		{day(0, 22), day(0, 23), unused},
	}
	if got := segments(p.ts, day(0, 23)); !slices.Equal(got, want) {
		t.Errorf("got %v, want %v", got, want)
	}
	if got := pauses(p.ts, day(0, 23), idleAfter); len(got) != 1 || got[0].ended {
		t.Errorf("breaks %v: the hold ended the one break, without them coming back", got)
	}
}

// A first entry from a wrong clock (before NTP, or 1970) mustn't pass for
// months of watching, or answer for them.
func TestStaleStart(t *testing.T) {
	const days = 56
	ts, now := office(1, days, eight).ts, day(days, 0)
	base := Train(ts, now, time.UTC, idleAfter)
	for _, first := range []time.Time{monday.AddDate(-1, 0, 0), time.Unix(0, 0)} {
		stale := slices.Clone(ts)
		stale[0].At = first
		m := Train(stale, now, time.UTC, idleAfter)
		if m.Days() > base.Days()+14 {
			t.Errorf("from %s: %.0f days watched, %.0f really", first, m.Days(), base.Days())
		}
		for _, h := range []float64{1, 7, 12, 19} {
			// The first morning is lost: it lay in the long stretch.
			if got, want := m.UsedWithin(day(days, h), 2*time.Hour), base.UsedWithin(day(days, h), 2*time.Hour); math.Abs(got-want) > 0.02 {
				t.Errorf("from %s: used within 2h at %v:00 %.2f, %.2f without it", first, h, got, want)
			}
		}
		start := time.Now()
		m.NextUse(day(days, 1))
		if took := time.Since(start); took > 100*time.Millisecond {
			t.Errorf("from %s: next use took %s", first, took)
		}
	}
}

// A week ago says nothing about windows longer than a week: they reach into
// what it's asked about.
func TestReplayLongWindow(t *testing.T) {
	const days = 56
	s := ReplayUse(office(1, days, eight).ts, day(days, 0), time.UTC, idleAfter, 8*24*time.Hour)
	if s.N == 0 || s.LastWeek != s.Rate {
		t.Errorf("last week's guess for 8 days isn't the average: %+v", s)
	}
}
