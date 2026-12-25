// Package forecast learns from the presence history when a machine is usually
// used, and how long breaks usually last.
//
// It only advises: nothing here may change the presence state or loosen a
// restore's checks. A forecast is a guess about people, not evidence.
//
// Both estimates ask what happened in similar situations before:
//
//   - Use: on past days when the machine was unused around this time of day,
//     how often was it used within the horizon? Recent days count more, and the
//     same weekday more than other days. Next comes a day whose horizon covers
//     the same run of weekdays and weekend: Friday evening is followed by a
//     weekend, so Thursdays say little about it.
//   - Breaks: of past breaks that had lasted as long as this one, how many
//     ended within the horizon? Those at a similar time of day count more.
//
// Asking for the whole horizon at once matters. Rates per half hour, multiplied
// up, take a burst of short breaks for many independent arrivals and find
// patterns in noise.
package forecast

import (
	"math"
	"slices"
	"sort"
	"time"

	"github.com/KilianSen/used/internal/history"
	"github.com/KilianSen/used/internal/presence"
)

// Tuned on simulated routines other than those in the tests; the results
// hardly change around these values.
const (
	// halfLife: data this old counts half, so a changed routine is picked up.
	halfLife = 21 * 24 * time.Hour
	// How much days count next to the same weekday (1): those whose horizon
	// covers the same run of weekdays and weekend days, and the rest.
	sameClass, otherClass = 0.7, 0.1
	// lookBack: older days count too little to be worth reading.
	lookBack = 8 * halfLife
	// longUnused: unused for longer, the machine was put away, or a clock was
	// wrong (a first entry from before NTP, or 1970). It counts as no more
	// watched time than this, and tells nothing about when it gets used.
	longUnused = 14 * 24 * time.Hour
	// nearby: people aren't punctual, so this much earlier and later count too.
	nearby = 30 * time.Minute
	// useLean and breakLean are how many past cases it takes to outweigh the
	// general average.
	useLean, breakLean = 1.0, 4.0
	// breakHours is how far apart in time of day breaks still inform each other.
	breakHours = 3.0

	// EnoughDays of watched time are needed before a forecast is worth much:
	// each weekday seen twice.
	EnoughDays = 14

	// motionOnly is how long nobody had been there when presence gave up on
	// a mouse that only moved: 30 min of it, and a minute until the last key
	// or click no longer counted.
	motionOnly = 31 * time.Minute
)

type kind int

const (
	skip   kind = iota // not watched, or set by hand: teaches nothing
	unused             // includes off and asleep
	used
)

// segment is a stretch of time in one kind.
type segment struct {
	from, to time.Time
	kind     kind
}

// pause is the time between someone's last input and their next.
type pause struct {
	start time.Time
	d     time.Duration
	ended bool // false: they hadn't returned by start+d, as far as we know
}

// Model is what was learned up to a point in time.
type Model struct {
	loc     *time.Location
	now     time.Time
	from    time.Time // where the segments begin to tell about use
	segs    []segment
	pauses  []pause
	watched time.Duration
}

// Train learns from transitions (in order) up to now. Times of day are those
// of loc. idleAfter is presence.idle_after: a break began that long before
// the history shows it.
func Train(ts []history.Transition, now time.Time, loc *time.Location, idleAfter time.Duration) *Model {
	m := &Model{loc: loc, now: now, segs: segments(ts, now), pauses: pauses(ts, now, idleAfter)}
	for _, s := range m.segs {
		switch {
		case s.kind == skip:
		case s.kind == unused && s.to.Sub(s.from) > longUnused:
			m.watched += longUnused
		default:
			m.watched += s.to.Sub(s.from)
		}
		if m.from.IsZero() && (s.kind == used || s.kind == unused && s.to.Sub(s.from) <= longUnused) {
			m.from = s.from
		}
	}
	return m
}

// Days is how much watched time the model saw.
func (m *Model) Days() float64 { return m.watched.Hours() / 24 }

// Enough reports whether that's enough to rely on.
func (m *Model) Enough() bool { return m.Days() >= EnoughDays }

// UsedWithin is the probability that a machine unused at t gets used within d.
func (m *Model) UsedWithin(t time.Time, d time.Duration) float64 {
	p, _ := m.estimate(t, d)
	return p
}

// Support is how many past days like t's (the same weekday, or one whose
// horizon covers the same run of weekdays and weekend) UsedWithin(t, d) rests
// on: those when the machine was unused at that time of day, and watched for
// d after. Below 1 the answer comes from other days and the overall average.
func (m *Model) Support(t time.Time, d time.Duration) float64 {
	_, support := m.estimate(t, d)
	return support
}

func (m *Model) estimate(t time.Time, d time.Duration) (p, support float64) {
	var yes, n, allYes, all float64
	t = t.In(m.loc)
	for back := 1; !m.from.IsZero(); back++ {
		day := t.AddDate(0, 0, -back) // same time on the clock
		if day.Before(m.from) || t.Sub(day) > lookBack {
			break
		}
		alike := otherClass
		switch {
		case day.Weekday() == t.Weekday():
			alike = 1
		case sameRun(day, t, d):
			alike = sameClass
		}
		for i, w := range [...]float64{0.25, 0.5, 0.25} {
			at := day.Add(time.Duration(i-1) * nearby)
			if at.Add(d).After(m.now) {
				continue // not over yet; counting only the yeses would skew it
			}
			used, ok := usedWithin(m.segs, at, d)
			if !ok {
				continue
			}
			if alike >= sameClass {
				support += w
			}
			w *= weight(t.Sub(day))
			all += w
			allYes += w * truth(used)
			n += w * alike
			yes += w * alike * truth(used)
		}
	}
	average := (allYes + 1) / (all + 2)
	return (yes + useLean*average) / (n + useLean), support
}

// sameRun reports whether the days from a and from b on, as many as the
// horizon d from b reaches into, are weekdays and weekend alike.
func sameRun(a, b time.Time, d time.Duration) bool {
	midnight := func(t time.Time) time.Time {
		y, m, day := t.Date()
		return time.Date(y, m, day, 0, 0, 0, 0, t.Location())
	}
	a, b, last := midnight(a), midnight(b), midnight(b.Add(d))
	for k := 0; k < 7 && !b.AddDate(0, 0, k).After(last); k++ { // then it repeats
		if weekend(a.AddDate(0, 0, k)) != weekend(b.AddDate(0, 0, k)) {
			return false
		}
	}
	return true
}

// NextUse is the time by which a machine unused at t has more likely than not
// been used again: the end of that half hour (counted from t). ok is false if
// that's more than a week off, or if that answer rests on less than one past
// day like t's (see Support): when the machine is normally in use at t, the
// days it wasn't are no guide.
func (m *Model) NextUse(t time.Time) (at time.Time, ok bool) {
	const step = 30 * time.Minute
	for d := step; d <= 7*24*time.Hour; d += step {
		if p, support := m.estimate(t, d); p > 0.5 {
			return t.Add(d), support >= 1
		}
	}
	return time.Time{}, false
}

// BackWithin is the probability that someone whose last input was idle ago
// gives input again within d of t.
func (m *Model) BackWithin(t time.Time, idle, d time.Duration) float64 {
	hour := m.hour(t.Add(-idle))
	var back, total, nearBack, nearTotal float64
	for _, p := range m.pauses {
		if p.d <= idle || !p.ended && p.d < idle+d {
			continue // over by then, or we don't know how it went on
		}
		w := weight(t.Sub(p.start))
		apart := math.Abs(m.hour(p.start) - hour)
		apart = min(apart, 24-apart) / breakHours
		near := w * math.Exp(-apart*apart)
		total += w
		nearTotal += near
		if p.ended && p.d <= idle+d {
			back += w
			nearBack += near
		}
	}
	prior := (back + 1) / (total + 2)
	return (nearBack + breakLean*prior) / (nearTotal + breakLean)
}

func (m *Model) hour(t time.Time) float64 {
	t = t.In(m.loc)
	return float64(t.Hour()) + float64(t.Minute())/60
}

func weekend(t time.Time) bool {
	return t.Weekday() == time.Saturday || t.Weekday() == time.Sunday
}

func weight(age time.Duration) float64 {
	return math.Exp2(-float64(max(age, 0)) / float64(halfLife))
}

// classify tells what a transition says about people. A hold or release was
// set by hand and says nothing about whether someone is there.
func classify(t history.Transition) kind {
	if slices.Contains(t.Reasons, "override:hold") || slices.Contains(t.Reasons, "override:release") {
		return skip
	}
	switch t.To {
	case presence.Active, presence.Present:
		return used
	case presence.Unused, history.Off, history.Asleep, history.Hibernated:
		return unused
	}
	return skip
}

// jitter reports that the use before t ended with a mouse moving by itself.
func jitter(t history.Transition) bool { return slices.Contains(t.Reasons, "motion_only") }

// note reports input that changed nothing (ignored input): the state goes on.
// Other entries without a change of state note an override that left the
// state as it was, or its end: from there on it was set by hand, or not.
func note(t history.Transition) bool {
	return t.From == t.To && slices.Contains(t.Reasons, "ignored_input")
}

// segments turns transitions into stretches up to now, merging equal kinds.
func segments(ts []history.Transition, now time.Time) []segment {
	var out []segment
	for i, t := range ts {
		if !t.At.Before(now) {
			break
		}
		if i > 0 && note(t) {
			continue // the stretch goes on, whatever it was
		}
		k := classify(t)
		if n := len(out); n > 0 && jitter(t) && out[n-1].kind == used {
			// Not someone, but it hid whether anyone was there: skip it.
			if cut := t.At.Add(-motionOnly); cut.After(out[n-1].from) {
				out[n-1].to = cut
				out = append(out, segment{from: cut, kind: skip})
			} else if n > 1 && out[n-2].kind == skip {
				out = out[:n-1]
			} else {
				out[n-1].kind = skip
			}
		}
		if n := len(out); n > 0 {
			out[n-1].to = t.At
			if out[n-1].kind == k {
				continue
			}
		}
		out = append(out, segment{from: t.At, kind: k})
	}
	if n := len(out); n > 0 {
		out[n-1].to = now
	}
	return out
}

// pauses finds the breaks that began before now.
func pauses(ts []history.Transition, now time.Time, idleAfter time.Duration) []pause {
	var out []pause
	var start time.Time          // zero: nobody is on a break we saw begin
	var active, before time.Time // when the current use began, and the start of the break it ended
	end := func(at time.Time, back bool) {
		if !start.IsZero() && at.After(start) {
			out = append(out, pause{start, at.Sub(start), back})
		}
		start = time.Time{}
	}
	for _, t := range ts {
		if !t.At.Before(now) {
			break
		}
		switch {
		case note(t):
		case classify(t) == skip:
			end(t.At, false)
		case t.To == presence.Active:
			active, before = t.At, start
			end(t.At, true)
		case t.From == presence.Active && jitter(t):
			start = t.At.Add(-motionOnly)
			if !start.After(active) { // nobody had come back: the break goes on
				start = before
				if n := len(out); n > 0 && !before.IsZero() && out[n-1].start.Equal(before) {
					out = out[:n-1]
				}
			}
		case t.From == presence.Active:
			start = t.At
			if slices.ContainsFunc(t.Reasons, func(r string) bool { return r == "recent_input" || r == "ssh_input" || r == "idle" }) {
				start = t.At.Add(-idleAfter)
			}
		}
	}
	end(now, false)
	return out
}

// usedWithin looks up whether the machine, unused at t, got used within d. ok
// is false if it was in use at t, the window wasn't fully watched, or t lies
// in an unused stretch longer than longUnused.
func usedWithin(segs []segment, t time.Time, d time.Duration) (yes, ok bool) {
	i := sort.Search(len(segs), func(i int) bool { return segs[i].to.After(t) })
	if i == len(segs) || segs[i].from.After(t) || segs[i].kind != unused || segs[i].to.Sub(segs[i].from) > longUnused {
		return false, false
	}
	if !segs[i].to.Before(t.Add(d)) {
		return false, true
	}
	if i+1 == len(segs) || segs[i+1].kind != used {
		return false, false
	}
	return true, true
}

func truth(yes bool) float64 {
	if yes {
		return 1
	}
	return 0
}
