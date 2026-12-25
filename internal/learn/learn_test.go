package learn

import (
	"math"
	"math/rand/v2"
	"os"
	"testing"
	"time"

	"github.com/KilianSen/used/internal/history"
	"github.com/KilianSen/used/internal/presence"
	"github.com/KilianSen/used/internal/record"
	"github.com/KilianSen/used/internal/sense"
)

const idleAfter = 2 * time.Minute

var monday = time.Date(2026, 1, 5, 0, 0, 0, 0, time.UTC)

// sim writes what the recorder would: a line a minute, and one when input
// comes back.
type sim struct {
	r     *rand.Rand
	at    time.Time
	last  time.Time // last input
	lines []record.Line
}

func (s *sim) line(state presence.State, ev []sense.Evidence, locked bool, why string) {
	s.lines = append(s.lines, record.Line{At: s.at, Why: why, State: state, Machine: state, Override: "none",
		Reading: sense.Reading{At: s.at, Idle: s.at.Sub(s.last), Source: sense.SourceHID, Evidence: ev, Locked: locked, Display: "on"}})
}

// session: work for a while, then a break; repeated.
//
// signal(watching) gives the evidence during a break. While watching, people
// are still there and come back soon; otherwise they're away for long.
func simulate(seed uint64, days int, signal func(r *rand.Rand, watching bool) []sense.Evidence) []record.Line {
	s := &sim{r: rand.New(rand.NewPCG(seed, 7))} //nolint:gosec // a simulation, the same every run
	s.at = monday.Add(8 * time.Hour)
	end := monday.AddDate(0, 0, days)
	for s.at.Before(end) {
		s.last = s.at
		s.line(presence.Active, nil, false, record.Input)
		for range 20 + s.r.IntN(40) { // working: input all the time
			s.at = s.at.Add(time.Minute)
			s.last = s.at.Add(-time.Duration(s.r.IntN(20)) * time.Second)
			s.line(presence.Active, nil, false, record.Minute)
		}
		watching := s.r.Float64() < 0.4
		mean := 45.0
		if watching {
			mean = 6
		}
		away := time.Duration((1 + s.r.ExpFloat64()*mean) * float64(time.Minute))
		ev := signal(s.r, watching)
		locked := !watching && s.r.Float64() < 0.3
		for b := s.last.Add(time.Minute); b.Before(s.last.Add(away)); b = b.Add(time.Minute) {
			s.at = b
			state := presence.Present
			if s.at.Sub(s.last) > 10*time.Minute && len(ev) == 0 || locked {
				state = presence.Unused
			}
			s.line(state, ev, locked, record.Minute)
		}
		s.at = s.last.Add(away)
		if s.at.Hour() >= 20 { // night
			next := time.Date(s.at.Year(), s.at.Month(), s.at.Day()+1, 8, 0, 0, 0, time.UTC)
			s.at = next.Add(time.Duration(s.r.IntN(60)) * time.Minute)
		}
	}
	return s.lines
}

func audioWhenWatching(r *rand.Rand, watching bool) []sense.Evidence {
	if watching && r.Float64() < 0.8 || !watching && r.Float64() < 0.1 {
		return []sense.Evidence{{Kind: sense.KindAudio}}
	}
	return nil
}

func audioAtRandom(r *rand.Rand, _ bool) []sense.Evidence {
	if r.Float64() < 0.4 {
		return []sense.Evidence{{Kind: sense.KindAudio}}
	}
	return nil
}

// With a signal that tells who is still there, the model must use it. How
// much it can gain is limited by how random breaks are: even knowing exactly
// who is watching (camera here) gains only 11–13% over break length and time of day in this simulation, so audio
// that is right 80% of the time must gain a part of that.
func TestSignalsHelp(t *testing.T) {
	knows := func(r *rand.Rand, watching bool) []sense.Evidence {
		ev := audioWhenWatching(r, watching)
		if watching {
			ev = append(ev, sense.Evidence{Kind: sense.KindCamera})
		}
		return ev
	}
	for seed := range uint64(4) {
		t.Run("", func(t *testing.T) {
			t.Parallel()
			samples := Samples(simulate(seed, 42, audioWhenWatching), time.UTC, idleAfter, Horizon, nil)
			s := Replay(samples, time.UTC)
			t.Logf("%d audio: %+v", seed, s)
			if s.Breaks < 300 || s.Model.Brier >= 0.97*s.Baseline.Brier || s.Model.LogLoss >= 0.97*s.Baseline.LogLoss {
				t.Errorf("%d: the signal didn't help: %+v", seed, s)
			}
			m := Fit(samples, monday.AddDate(0, 0, 50))
			if w := m.Weights[index[sense.KindAudio]]; w < 0.5 {
				t.Errorf("%d: audio weight %.2f", seed, w)
			}
			if w := m.Weights[index["locked"]]; w >= 0 {
				t.Errorf("%d: locked weight %.2f", seed, w)
			}
			k := Replay(Samples(simulate(seed, 42, knows), time.UTC, idleAfter, Horizon, nil), time.UTC)
			t.Logf("%d knows: %+v", seed, k)
			if k.Model.Brier >= 0.9*k.Baseline.Brier || k.Model.Brier >= s.Model.Brier {
				t.Errorf("%d: knowing who's watching didn't help: %+v", seed, k)
			}
		})
	}
}

// A signal that means nothing must not make it worse.
func TestNoiseDoesNoHarm(t *testing.T) {
	for seed := range uint64(4) {
		t.Run("", func(t *testing.T) {
			t.Parallel()
			s := Replay(Samples(simulate(seed, 42, audioAtRandom), time.UTC, idleAfter, Horizon, nil), time.UTC)
			t.Logf("%d: %+v", seed, s)
			if s.Breaks < 300 || s.Model.Brier > 1.03*s.Baseline.Brier {
				t.Errorf("%d: noise made it worse: %+v", seed, s)
			}
		})
	}
}

// Evidence only ever argues for someone being there.
func TestEvidenceNeverNegative(t *testing.T) {
	// Audio while away, silence while watching: the data says audio means
	// nobody; the model mustn't say so.
	inverted := func(r *rand.Rand, watching bool) []sense.Evidence { return audioWhenWatching(r, !watching) }
	m := Fit(Samples(simulate(1, 30, inverted), time.UTC, idleAfter, Horizon, nil), monday.AddDate(0, 0, 40))
	for j, f := range Features {
		if positive[j] && m.Weights[j] < 0 {
			t.Errorf("%s: weight %.3f", f, m.Weights[j])
		}
	}
}

func TestSamples(t *testing.T) {
	at := monday.Add(9 * time.Hour)
	var lines []record.Line
	last := at
	// add a line a minute from..to (minutes after at), idle since the last input.
	add := func(from, to int, st presence.State, override string) {
		for m := from; m <= to; m++ {
			a := at.Add(time.Duration(m) * time.Minute)
			if st == presence.Active {
				last = a
			}
			lines = append(lines, record.Line{At: a, State: st, Override: override,
				Reading: sense.Reading{At: a, Idle: a.Sub(last), Source: sense.SourceHID}})
		}
	}
	add(0, 0, presence.Active, "none")
	add(1, 1, presence.Active, "none")    // idle 0: working
	add(2, 6, presence.Present, "none")   // a break; back at 9
	add(7, 8, presence.Present, "none")   // still the break
	add(9, 9, presence.Active, "none")    // back
	add(10, 25, presence.Present, "none") // the next break: nothing until 25
	add(26, 26, presence.Present, "hold")
	add(27, 40, presence.Present, "none")
	add(42, 42, presence.Active, "none") // after a gap in the recording

	got := Samples(lines, time.UTC, idleAfter, Horizon, nil)
	var first, second []Sample
	for _, s := range got {
		if s.At.Before(at.Add(9 * time.Minute)) {
			first = append(first, s)
		} else {
			second = append(second, s)
		}
	}
	// First break: idle ≥ 2 min from minute 3 to 8, all back within 10 min.
	if len(first) != 6 {
		t.Fatalf("first break: %d samples: %+v", len(first), first)
	}
	for _, s := range first {
		if !s.Yes || math.Abs(s.W-1.0/6) > 1e-9 || !s.Settled.Equal(at.Add(9*time.Minute)) {
			t.Errorf("first break: %+v", s)
		}
	}
	// Second break: idle ≥ 2 min from 11. Until 15 the 10 minutes pass
	// before the hold at 26: no. From 16 to 25 the hold hides the answer, at
	// 26 it's on. 27 to 29 have their 10 minutes before the gap at 41: no.
	// The rest don't. One break throughout.
	if len(second) != 8 {
		t.Fatalf("second break: %d samples: %+v", len(second), second)
	}
	for _, s := range second {
		if s.Yes || !s.Settled.Equal(s.At.Add(Horizon)) || math.Abs(s.W-1.0/8) > 1e-9 {
			t.Errorf("second break: %+v", s)
		}
	}
}

// Training sees only what was settled.
func TestNoPeeking(t *testing.T) {
	samples := Samples(simulate(2, 30, audioWhenWatching), time.UTC, idleAfter, Horizon, nil)
	cut := monday.AddDate(0, 0, 15)
	var known []Sample
	for _, s := range samples {
		if !s.Settled.After(cut) {
			known = append(known, s)
		}
	}
	a, b := Fit(samples, cut), Fit(known, cut)
	for j := range a.Weights {
		if a.Weights[j] != b.Weights[j] {
			t.Fatal("the future changed the model")
		}
	}
}

func TestNothingToLearn(t *testing.T) {
	if Fit(nil, monday) != nil {
		t.Error("a model from nothing")
	}
	if s := Replay(nil, time.UTC); s.Samples != 0 {
		t.Errorf("%+v", s)
	}
}

// What the recorder writes and reads back is what the model learns from:
// the same score as from the lines themselves.
func TestThroughRecorder(t *testing.T) {
	lines := simulate(5, 30, audioWhenWatching)
	dir := t.TempDir()
	rec, err := record.Open(dir, 365*24*time.Hour, func(p string) error { return os.WriteFile(p, nil, 0o600) }, nil)
	if err != nil {
		t.Fatal(err)
	}
	for i, l := range lines {
		if i%100 == 0 {
			rec.Sync() // far faster than a tick
		}
		if err := rec.Add([]record.Line{l}); err != nil {
			t.Fatal(err)
		}
	}
	rec.Close()
	var back []record.Line
	if err := record.Read(dir, func(l record.Line) error { back = append(back, l); return nil }); err != nil {
		t.Fatal(err)
	}
	if len(back) != len(lines) {
		t.Fatalf("wrote %d lines, read %d", len(lines), len(back))
	}
	a := Replay(Samples(lines, time.UTC, idleAfter, Horizon, nil), time.UTC)
	b := Replay(Samples(back, time.UTC, idleAfter, Horizon, nil), time.UTC)
	if a.Samples == 0 || a != b {
		t.Errorf("in memory %+v, through the recorder %+v", a, b)
	}
}

// Training before a break is over sees only how far it had got.
func TestNoPeekingIntoBreaks(t *testing.T) {
	at := time.Date(2026, 3, 2, 10, 0, 0, 0, time.UTC)
	var ss []Sample
	for i := range 6 {
		ss = append(ss, Sample{At: at.Add(time.Duration(i) * time.Minute), Settled: at.Add(time.Duration(i+10) * time.Minute), W: 1.0 / 6, Break: 7})
	}
	w, _ := seen(ss, at.Add(12*time.Minute)) // three settled
	for i, want := range []float64{1.0 / 3, 1.0 / 3, 1.0 / 3, 0, 0, 0} {
		if math.Abs(w[i]-want) > 1e-9 {
			t.Fatalf("weights %v", w)
		}
	}
}

// lines builds a source's recording: a line a minute from..to (minutes after
// at), idle since the last input.
type lines struct {
	at, last time.Time
	ls       []record.Line
}

func (b *lines) add(from, to int, st presence.State) {
	for m := from; m <= to; m++ {
		a := b.at.Add(time.Duration(m) * time.Minute)
		if st == presence.Active {
			b.last = a
		}
		b.ls = append(b.ls, record.Line{At: a, State: st, Override: "none",
			Reading: sense.Reading{At: a, Idle: a.Sub(b.last), Source: sense.SourceHID}})
	}
}

func minute(m float64) time.Time {
	return monday.Add(9*time.Hour + time.Duration(m*float64(time.Minute)))
}

// A machine that goes to sleep soon after someone leaves: the time asleep
// was watched, and nobody came back then.
func TestSleepIsWatched(t *testing.T) {
	b := &lines{at: minute(0), last: minute(0)}
	b.add(0, 0, presence.Active)
	b.add(1, 5, presence.Present)    // a break; asleep from 5.5 to 60
	b.add(61, 75, presence.Unused)   // woke by itself, nobody there
	b.add(100, 102, presence.Unused) // after a gap the history doesn't explain
	b.add(103, 103, presence.Active) // back
	ts := []history.Transition{
		{At: minute(0), To: presence.Active},
		{At: minute(1), From: presence.Active, To: presence.Present},
		{At: minute(5.5), From: presence.Present, To: history.Asleep},
		{At: minute(60), From: history.Asleep, To: presence.Unused},
		{At: minute(200), From: presence.Unused, To: history.Off}, // still off: no end
	}
	down := Down(ts)
	if len(down) != 1 || !down[0].From.Equal(minute(5.5)) || !down[0].To.Equal(minute(60)) {
		t.Fatalf("down %+v", down)
	}
	bl := NewBuilder(time.UTC, idleAfter, Horizon, down)
	for _, l := range b.ls {
		bl.Add(l)
	}
	got, c := bl.Finish()
	// 2..5: their 10 minutes end while asleep: no, known at 61. 61..64: no
	// at +10. 65..75: the gap hides the answer. 100..102: back at 103.
	var n int
	for _, s := range got {
		switch m := s.At.Sub(minute(0)) / time.Minute; {
		case m >= 2 && m <= 5:
			n++
			if s.Yes || !s.Settled.Equal(minute(61)) {
				t.Errorf("before sleeping: %+v", s)
			}
		case m >= 61 && m <= 64:
			n++
			if s.Yes || !s.Settled.Equal(s.At.Add(Horizon)) {
				t.Errorf("after: %+v", s)
			}
		case m >= 100 && m <= 102:
			n++
			if !s.Yes || !s.Settled.Equal(minute(103)) {
				t.Errorf("back: %+v", s)
			}
		default:
			t.Errorf("unexpected %+v", s)
		}
	}
	if n != 11 || c != (Censored{Breaks: 1, Samples: 11}) {
		t.Errorf("%d samples, censored %+v", n, c)
	}
	// Without the history the sleep is a gap like any other.
	if got := Samples(b.ls, time.UTC, idleAfter, Horizon, nil); len(got) != 7 {
		t.Errorf("without history: %+v", got)
	}

	// Woken by someone within the 10 minutes: they came back.
	b = &lines{at: minute(0), last: minute(0)}
	b.add(0, 0, presence.Active)
	b.add(1, 3, presence.Present)
	b.add(8, 8, presence.Active)
	got = Samples(b.ls, time.UTC, idleAfter, Horizon, []Interval{{minute(3.5), minute(7.9)}})
	if len(got) != 2 || !got[0].Yes || !got[1].Yes || !got[0].Settled.Equal(minute(8)) {
		t.Errorf("woken: %+v", got)
	}
}

// Typing over SSH, which presence takes for a return, while the machine's
// own idle time grows on.
func TestBackOverSSH(t *testing.T) {
	b := &lines{at: minute(0), last: minute(0)}
	b.add(0, 0, presence.Active)
	b.add(1, 5, presence.Present)
	for m := 6; m <= 20; m++ {
		a := minute(float64(m))
		b.ls = append(b.ls, record.Line{At: a, State: presence.Active, Override: "none",
			Reading: sense.Reading{At: a, Idle: a.Sub(b.last), Source: sense.SourceHID, Terminal: &a}})
	}
	got := Samples(b.ls, time.UTC, idleAfter, Horizon, nil)
	if len(got) != 4 {
		t.Fatalf("%+v", got)
	}
	for _, s := range got {
		if !s.Yes || !s.Settled.Equal(minute(6)) {
			t.Errorf("%+v", s)
		}
	}
}

// breaks makes n breaks of k samples, one an hour; yes(b) says whether
// input came back after break b.
func breaks(n, k int, yes func(b int) bool) []Sample {
	var out []Sample
	for b := range n {
		at := monday.Add(time.Duration(b) * time.Hour)
		for i := range k {
			s := Sample{At: at.Add(time.Duration(i) * time.Minute), Yes: yes(b), W: 1 / float64(k), Break: b}
			s.X[0], s.X[index["log_idle_min"]] = 1, float32(math.Log1p(float64(2+i)))
			s.Settled = s.At.Add(time.Minute)
			out = append(out, s)
		}
	}
	return out
}

// One minute with the camera on, in all the recordings, followed by input:
// that says next to nothing, however many breaks there are besides.
func TestRareSignalStaysSmall(t *testing.T) {
	var ws []float64
	for _, n := range []int{30, 300} {
		ss := breaks(n, 20, func(b int) bool { return b%5 < 2 })
		ss[0].Yes, ss[0].X[index[sense.KindCamera]] = true, 1
		m := Fit(ss, ss[len(ss)-1].Settled)
		w := m.Weights[index[sense.KindCamera]]
		t.Logf("%d breaks: camera %+.3f", n, w)
		ws = append(ws, w)
		if w > 0.3 {
			t.Errorf("%d breaks: camera weight %.2f", n, w)
		}
	}
	if ws[1] > ws[0]+0.01 {
		t.Errorf("more data, larger weight: %.3f", ws)
	}
}

// Breaks all one way: about as sure as the past average, not certain.
func TestOneSided(t *testing.T) {
	for _, yes := range []bool{false, true} {
		ss := breaks(40, 10, func(int) bool { return yes })
		now := ss[len(ss)-1].Settled
		m := Fit(ss, now)
		p, rate := m.pv(&ss[5].X), average(ss, now)
		if yes {
			p, rate = 1-p, 1-rate
		}
		t.Logf("yes=%t: P(other) %.4f, past average %.4f, bias %.2f", yes, p, rate, m.Weights[0])
		if p < 0.01 || p > 0.06 || p > 2.5*rate || p < rate/2.5 {
			t.Errorf("yes=%t: %.4f, past average %.4f", yes, p, rate)
		}
	}
}

// A break a day: scoring starts after 30 of them, though by then the oldest
// count for little.
func TestBreakADay(t *testing.T) {
	ss := breaks(90, 10, func(b int) bool { return b%3 == 0 })
	for i := range ss {
		ss[i].At = monday.AddDate(0, 0, ss[i].Break).Add(time.Duration(i%10) * time.Minute)
		ss[i].Settled = ss[i].At.Add(time.Minute)
	}
	m := Fit(ss, ss[len(ss)-1].Settled)
	if m.Breaks != 90 || m.Weight > 30 {
		t.Errorf("%d breaks, weighing %.1f", m.Breaks, m.Weight)
	}
	if s := Replay(ss, time.UTC); s.Samples == 0 {
		t.Errorf("nothing scored: %+v", s)
	}
}
