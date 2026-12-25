package forecast

import (
	"time"

	"github.com/KilianSen/used/internal/history"
)

// Score compares forecasts with what happened. The errors are mean squared
// differences between probability and outcome (Brier): 0 is perfect, and
// always saying 50% scores 0.25.
type Score struct {
	N        int     // forecasts checked
	Happened float64 // how often it did
	Model    float64
	Rate     float64 // always giving the past average
	LastWeek float64 // expecting the same as a week earlier; 0 for breaks
}

type tally struct {
	n, happened           int
	model, rate, lastWeek float64
}

func (t *tally) score() Score {
	if t.n == 0 {
		return Score{}
	}
	n := float64(t.n)
	return Score{t.n, float64(t.happened) / n, t.model / n, t.rate / n, t.lastWeek / n}
}

// outcome of a question asked at some time, known once it's settled.
type outcome struct {
	settled time.Time
	yes     bool
}

// average answers with the share of yes among the outcomes known by now.
func average(past []outcome, now time.Time) float64 {
	yes, n := 1.0, 2.0
	for _, o := range past {
		if !o.settled.After(now) {
			n++
			yes += truth(o.yes)
		}
	}
	return yes / n
}

// ReplayUse goes through the history and asks every hour the machine was
// unused: will it be used within d? Each forecast sees only what was recorded
// before the day it's made on. It starts once there's enough data.
func ReplayUse(ts []history.Transition, end time.Time, loc *time.Location, idleAfter, d time.Duration) Score {
	segs := segments(ts, end)
	var t tally
	var past []outcome
	var m *Model
	var avg float64
	var trained time.Time
	for at := first(segs); at.Before(end); at = at.Add(time.Hour) {
		if m == nil || at.Sub(trained) >= 24*time.Hour {
			m, avg, trained = Train(ts, at, loc, idleAfter), average(past, at), at
		}
		yes, ok := usedWithin(segs, at, d)
		if !ok {
			continue
		}
		past = append(past, outcome{at.Add(d), yes})
		if !m.Enough() {
			continue
		}
		week, ok := usedWithin(segs, at.In(loc).AddDate(0, 0, -7), d)
		guess := truth(week)
		if !ok || d > 7*24*time.Hour { // in use then, not watched, or it reaches into now
			guess = avg
		}
		t.add(yes, m.UsedWithin(at, d), avg, guess)
	}
	return t.score()
}

// ReplayBreaks asks during each past break, a few times as it goes on: will
// they be back within d?
func ReplayBreaks(ts []history.Transition, end time.Time, loc *time.Location, idleAfter, d time.Duration) Score {
	var t tally
	var m *Model
	var trained time.Time
	past := map[time.Duration][]outcome{} // by how long the break had lasted: a fair rival knows that too
	for _, p := range pauses(ts, end, idleAfter) {
		if m == nil || p.start.Sub(trained) >= 24*time.Hour {
			m, trained = Train(ts, p.start, loc, idleAfter), p.start
		}
		for _, idle := range []time.Duration{idleAfter, idleAfter + 3*time.Minute, idleAfter + 8*time.Minute, idleAfter + 20*time.Minute} {
			if p.d <= idle || !p.ended && p.d < idle+d {
				continue
			}
			yes := p.ended && p.d <= idle+d
			at := p.start.Add(idle)
			if m.Enough() {
				t.add(yes, m.BackWithin(at, idle, d), average(past[idle], trained), truth(yes))
			}
			past[idle] = append(past[idle], outcome{at.Add(d), yes})
		}
	}
	return t.score()
}

func (t *tally) add(yes bool, model, rate, lastWeek float64) {
	y := truth(yes)
	t.n++
	t.happened += int(y)
	t.model += (model - y) * (model - y)
	t.rate += (rate - y) * (rate - y)
	t.lastWeek += (lastWeek - y) * (lastWeek - y)
}

func first(segs []segment) time.Time {
	if len(segs) == 0 {
		return time.Unix(1<<40, 0) // after any end: nothing to replay
	}
	return segs[0].from
}
