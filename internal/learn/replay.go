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
	Baseline Errors  `json:"baseline"` // break length and time of day only
	Rate     Errors  `json:"rate"`     // the past average
	// Left out for want of an answer (filled in by the caller, from Builder).
	Censored Censored `json:"censored"`
}

// Errors of one way of guessing.
type Errors struct {
	Brier   float64 `json:"brier"`
	LogLoss float64 `json:"log_loss"`
}

// MinBreaks is how many breaks a model needs to learn from (Model.Breaks)
// before its guesses are scored.
const MinBreaks = 30

// Replay goes through the samples a week at a time (in loc). Each week's are
// guessed by models trained on what was settled when the week began, each
// starting from the week before's.
func Replay(samples []Sample, loc *time.Location) Score {
	var s Score
	var full, base *Model
	rate := 0.5
	var week time.Time
	var sum struct{ w, yes, model, base, rate, lmodel, lbase, lrate float64 }
	for i := range samples {
		x := &samples[i]
		if w := startOfWeek(x.At, loc); !w.Equal(week) {
			week = w
			full, base = fitFrom(samples, week, full, nil), fitFrom(samples, week, base, Baseline)
			rate = average(samples, week)
		}
		if full == nil || full.Breaks < MinBreaks {
			continue
		}
		y := truth(x.Yes)
		pm, pi := full.pv(&x.X), base.pv(&x.X)
		s.Samples++
		sum.w += x.W
		sum.yes += x.W * y
		sum.model += x.W * sq(pm-y)
		sum.base += x.W * sq(pi-y)
		sum.rate += x.W * sq(rate-y)
		sum.lmodel += x.W * logLoss(pm, y)
		sum.lbase += x.W * logLoss(pi, y)
		sum.lrate += x.W * logLoss(rate, y)
	}
	if sum.w == 0 {
		return s
	}
	s.Breaks, s.Happened = sum.w, sum.yes/sum.w
	s.Model = Errors{sum.model / sum.w, sum.lmodel / sum.w}
	s.Baseline = Errors{sum.base / sum.w, sum.lbase / sum.w}
	s.Rate = Errors{sum.rate / sum.w, sum.lrate / sum.w}
	return s
}

func average(samples []Sample, now time.Time) float64 {
	yes, n := 1.0, 2.0
	ws, _ := seen(samples, now)
	for i, w := range ws {
		yes += w * truth(samples[i].Yes)
		n += w
	}
	return yes / n
}

// startOfWeek is the Monday before t, at midnight.
func startOfWeek(t time.Time, loc *time.Location) time.Time {
	t = t.In(loc)
	return time.Date(t.Year(), t.Month(), t.Day()-(int(t.Weekday())+6)%7, 0, 0, 0, 0, loc)
}

func sq(f float64) float64 { return f * f }

func logLoss(p, y float64) float64 {
	p = min(max(p, 1e-6), 1-1e-6)
	return -(y*math.Log(p) + (1-y)*math.Log(1-p))
}
