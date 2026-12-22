package learn

import (
	"math"
	"time"
)

// Score compares forecasts with what happened. Each break counts once.
// Brier is the mean squared difference between probability and outcome (0 is
// perfect, always saying 50% scores 0.25); LogLoss the mean -log of the
// probability given to what happened.
type Score struct {
	Breaks   float64 `json:"breaks"`
	Samples  int     `json:"samples"`
	Happened float64 `json:"happened"` // share of moments after which input came back
	Model    Errors  `json:"model"`    // all signals
	IdleOnly Errors  `json:"idle_only"`
	Rate     Errors  `json:"rate"` // the past average
}

// Errors of one way of guessing.
type Errors struct {
	Brier   float64 `json:"brier"`
	LogLoss float64 `json:"log_loss"`
}

// MinBreaks is how many breaks a model needs to learn from before its
// guesses are scored.
const MinBreaks = 30

// Replay goes through the samples a day at a time (in loc). Each day's are
// guessed by models trained on what was settled when the day began.
func Replay(samples []Sample, loc *time.Location) Score {
	var s Score
	var full, idle *Model
	rate := 0.5
	var day time.Time
	var sum struct{ w, yes, model, idle, rate, lmodel, lidle, lrate float64 }
	for _, x := range samples {
		if d := startOfDay(x.At, loc); !d.Equal(day) {
			day = d
			full, idle = Fit(samples, day), Fit(samples, day, IdleOnly...)
			rate = average(samples, day)
		}
		if full == nil || full.Breaks < MinBreaks {
			continue
		}
		y := truth(x.Yes)
		pm, pi := full.P(x.X), idle.P(x.X)
		s.Samples++
		sum.w += x.W
		sum.yes += x.W * y
		sum.model += x.W * sq(pm-y)
		sum.idle += x.W * sq(pi-y)
		sum.rate += x.W * sq(rate-y)
		sum.lmodel += x.W * logLoss(pm, y)
		sum.lidle += x.W * logLoss(pi, y)
		sum.lrate += x.W * logLoss(rate, y)
	}
	if sum.w == 0 {
		return s
	}
	s.Breaks, s.Happened = sum.w, sum.yes/sum.w
	s.Model = Errors{sum.model / sum.w, sum.lmodel / sum.w}
	s.IdleOnly = Errors{sum.idle / sum.w, sum.lidle / sum.w}
	s.Rate = Errors{sum.rate / sum.w, sum.lrate / sum.w}
	return s
}

func average(samples []Sample, now time.Time) float64 {
	yes, n := 1.0, 2.0
	for _, s := range samples {
		if !s.Settled.After(now) {
			yes += s.W * truth(s.Yes)
			n += s.W
		}
	}
	return yes / n
}

func startOfDay(t time.Time, loc *time.Location) time.Time {
	t = t.In(loc)
	return time.Date(t.Year(), t.Month(), t.Day(), 0, 0, 0, 0, loc)
}

func sq(f float64) float64 { return f * f }

func logLoss(p, y float64) float64 {
	p = min(max(p, 1e-6), 1-1e-6)
	return -(y*math.Log(p) + (1-y)*math.Log(1-p))
}
