// Package learn fuses the signals the daemon records into one estimate: how
// likely someone on a break gives real input again soon. It learns from the
// recordings of package record, on this machine only, and only from what
// happened (did input come back?), never from its own guesses.
//
// It advises: nothing here changes the presence state. The model is a logistic
// regression, small enough to read: one weight per signal. Weights for
// evidence (audio, camera, …) can't be negative, so a signal can only make
// "someone is there" more likely, as in package presence.
package learn

import (
	"math"
	"slices"
	"time"

	"github.com/KilianSen/used/internal/presence"
	"github.com/KilianSen/used/internal/record"
	"github.com/KilianSen/used/internal/sense"
)

// Horizon is how far ahead the model looks by default.
const Horizon = 10 * time.Minute

// halfLife: data this old counts half.
const halfLife = 21 * 24 * time.Hour

// Features, in the order of a sample's X. Bias is always 1.
var Features = []string{
	"bias", "log_idle_min", "hour_sin", "hour_cos", "weekend",
	sense.KindFullscreen, sense.KindAssertion, sense.KindAudio, sense.KindCamera,
	sense.KindForeground, sense.KindDevice, sense.KindBluetooth,
	"locked", "remote", "display_off", "lid_closed", "no_session", "ssh_recent", "audio_display_off",
}

var index = func() map[string]int {
	m := map[string]int{}
	for i, f := range Features {
		m[f] = i
	}
	return m
}()

// positive: weights that can only argue for someone being there.
var positive = func() []bool {
	p := make([]bool, len(Features))
	for _, f := range []string{sense.KindFullscreen, sense.KindAssertion, sense.KindAudio, sense.KindCamera,
		sense.KindForeground, sense.KindDevice, sense.KindBluetooth, "ssh_recent", "audio_display_off"} {
		p[index[f]] = true
	}
	return p
}()

// IdleOnly are the features of the model that knows only how long the break
// has lasted: what the signals must beat.
var IdleOnly = []string{"bias", "log_idle_min"}

// Sample is one recorded moment of a break.
type Sample struct {
	At      time.Time
	Session string
	X       []float64
	Yes     bool      // input came back within the horizon
	Settled time.Time // when that was known
	W       float64   // 1 / the number of samples of its break: each break counts once
	Break   int       // which break it belongs to
}

// seen weighs the samples settled by now so that each break counts once,
// by its samples settled by then: those after would tell how long it went
// on. 0 for the rest.
func seen(samples []Sample, now time.Time) []float64 {
	n := map[int]int{}
	for _, s := range samples {
		if !s.Settled.After(now) {
			n[s.Break]++
		}
	}
	w := make([]float64, len(samples))
	for i, s := range samples {
		if !s.Settled.After(now) {
			w[i] = 1 / float64(n[s.Break])
		}
	}
	return w
}

// X turns a recorded line into features. Times of day are those of loc.
func X(l record.Line, loc *time.Location) []float64 {
	r := l.Reading
	x := make([]float64, len(Features))
	set := func(f string, on bool) {
		if on {
			x[index[f]] = 1
		}
	}
	x[0] = 1
	x[index["log_idle_min"]] = math.Log1p(r.Idle.Minutes())
	t := l.At.In(loc)
	h := 2 * math.Pi * (float64(t.Hour()) + float64(t.Minute())/60) / 24
	x[index["hour_sin"]], x[index["hour_cos"]] = math.Sin(h), math.Cos(h)
	set("weekend", t.Weekday() == time.Saturday || t.Weekday() == time.Sunday)
	audio := false
	for _, e := range r.Evidence {
		if _, ok := index[e.Kind]; ok && positive[index[e.Kind]] {
			x[index[e.Kind]] = 1
		}
		audio = audio || e.Kind == sense.KindAudio
	}
	set("locked", r.Locked)
	set("remote", r.Remote)
	set("display_off", r.Display == "off")
	set("lid_closed", r.Lid == "closed")
	set("no_session", r.NoSession)
	set("ssh_recent", r.Terminal != nil && l.At.Sub(*r.Terminal) < Horizon)
	set("audio_display_off", audio && r.Display == "off")
	return x
}

// Samples finds the moments of breaks in lines (in the order recorded) and
// whether input came back within horizon of each. Moments without an answer
// are left out: the recording stopped, or a hold or release hid it.
func Samples(lines []record.Line, loc *time.Location, idleAfter, horizon time.Duration) []Sample {
	bySession := map[string][]record.Line{}
	var order []string
	for _, l := range lines {
		if _, ok := bySession[l.Session]; !ok {
			order = append(order, l.Session)
		}
		bySession[l.Session] = append(bySession[l.Session], l)
	}
	var out []Sample
	breaks := 0
	for _, s := range order {
		out = append(out, sessionSamples(bySession[s], loc, idleAfter, horizon, &breaks)...)
	}
	slices.SortStableFunc(out, func(a, b Sample) int { return a.At.Compare(b.At) })
	return out
}

func lastInput(l record.Line) time.Time { return l.At.Add(-l.Reading.Idle) }

// back: input that presence took for a person came after since.
func back(l record.Line, since time.Time) bool {
	return l.State == presence.Active && lastInput(l).Sub(since) > time.Second
}

func sessionSamples(ls []record.Line, loc *time.Location, idleAfter, horizon time.Duration, breaks *int) []Sample {
	var out []Sample
	var brk []int // indices in out of the current break's samples
	endBreak := func() {
		for _, i := range brk {
			out[i].W = 1 / float64(len(brk))
			out[i].Break = *breaks
		}
		if len(brk) > 0 {
			*breaks++
		}
		brk = nil
	}
	for i, l := range ls {
		if i > 0 && (l.At.Sub(ls[i-1].At) > record.MaxGap || back(l, lastInput(ls[i-1]))) {
			endBreak()
		}
		r := l.Reading
		if r.Source == sense.SourceNone || r.Idle < idleAfter || l.State == presence.Active || l.Override != "none" && l.Override != "" {
			continue
		}
		yes, settled, ok := outcome(ls, i, horizon)
		if !ok {
			continue
		}
		brk = append(brk, len(out))
		out = append(out, Sample{At: l.At, Session: l.Session, X: X(l, loc), Yes: yes, Settled: settled})
	}
	endBreak()
	return out
}

// outcome looks ahead from ls[i] for horizon.
func outcome(ls []record.Line, i int, horizon time.Duration) (yes bool, settled time.Time, ok bool) {
	start, since := ls[i].At, lastInput(ls[i])
	for j := i + 1; j < len(ls); j++ {
		l := ls[j]
		if l.At.Sub(ls[j-1].At) > record.MaxGap {
			return false, time.Time{}, false // not watched meanwhile
		}
		if l.At.Sub(start) > horizon {
			return false, start.Add(horizon), true
		}
		if l.Override != "none" && l.Override != "" {
			return false, time.Time{}, false
		}
		if back(l, since) {
			return true, l.At, true
		}
	}
	return false, time.Time{}, false // the recording ends before we know
}

// Model is a trained logistic regression.
type Model struct {
	Features []string  `json:"features"`
	Weights  []float64 `json:"weights"`
	Breaks   float64   `json:"breaks"` // how many breaks it learned from (weighted by age)
	Trained  time.Time `json:"trained"`
}

// Fit trains on the samples settled by now, using only the named features
// (all if none). nil if there's nothing to learn from.
func Fit(samples []Sample, now time.Time, features ...string) *Model {
	use := make([]bool, len(Features))
	for i, f := range Features {
		use[i] = len(features) == 0 || slices.Contains(features, f)
	}
	var xs [][]float64
	var ws []float64
	var ys []float64
	total := 0.0
	weights := seen(samples, now)
	for i, s := range samples {
		if s.Settled.After(now) {
			continue
		}
		w := weights[i] * math.Exp2(-float64(max(now.Sub(s.At), 0))/float64(halfLife))
		xs, ws = append(xs, s.X), append(ws, w)
		ys = append(ys, truth(s.Yes))
		total += w
	}
	if total == 0 {
		return nil
	}
	m := &Model{Features: Features, Weights: fit(xs, ys, ws, use), Breaks: total, Trained: now}
	return m
}

// fit minimises the weighted log loss plus an L2 penalty, on standardised
// features, keeping positive weights at 0 or above: Newton's method, with
// weights that would turn negative held at 0 while the data pushes them there.
func fit(xs [][]float64, ys, ws []float64, use []bool) []float64 {
	k := len(Features)
	total := 0.0
	for _, w := range ws {
		total += w
	}
	mean, sd := make([]float64, k), make([]float64, k)
	for i, x := range xs {
		for j := 1; j < k; j++ {
			mean[j] += ws[i] * x[j] / total
		}
	}
	for i, x := range xs {
		for j := 1; j < k; j++ {
			d := x[j] - mean[j]
			sd[j] += ws[i] * d * d / total
		}
	}
	active := []int{0}
	for j := 1; j < k; j++ {
		sd[j] = math.Sqrt(sd[j])
		if use[j] && sd[j] > 1e-9 { // a signal that never changed teaches nothing
			active = append(active, j)
		}
	}
	// Standardised copies of the active columns.
	n, a := len(xs), len(active)
	zs := make([][]float64, n)
	for i, x := range xs {
		zs[i] = make([]float64, a)
		for c, j := range active {
			zs[i][c] = 1
			if j > 0 {
				zs[i][c] = (x[j] - mean[j]) / sd[j]
			}
		}
	}
	lambda := 2 / total // about two breaks' worth of doubt per weight
	loss := func(th []float64) float64 {
		l := 0.0
		for i, z := range zs {
			l += ws[i] * logLoss(sigmoid(dot(th, z)), ys[i]) / total
		}
		for c := 1; c < a; c++ {
			l += lambda / 2 * th[c] * th[c]
		}
		return l
	}
	theta := make([]float64, a)
	held := make([]bool, a)
	for range 100 {
		grad, hess := make([]float64, a), make([][]float64, a)
		for c := range hess {
			hess[c] = make([]float64, a)
		}
		for i, z := range zs {
			p := sigmoid(dot(theta, z))
			e, v := ws[i]*(p-ys[i])/total, ws[i]*p*(1-p)/total
			for c := range a {
				grad[c] += e * z[c]
				for d := c; d < a; d++ {
					hess[c][d] += v * z[c] * z[d]
				}
			}
		}
		for c := range a {
			if c > 0 {
				grad[c] += lambda * theta[c]
				hess[c][c] += lambda
			}
			for d := range c {
				hess[c][d] = hess[d][c]
			}
		}
		// Held at 0: stays so while the data pushes it below.
		for c, j := range active {
			held[c] = positive[j] && theta[c] <= 0 && grad[c] >= 0
		}
		dir := solve(hess, grad, held)
		// Step back until the loss drops; stop at 0 where a weight must.
		before, t := loss(theta), 1.0
		next := make([]float64, a)
		for range 30 {
			for c, j := range active {
				next[c] = theta[c] - t*dir[c]
				if positive[j] && next[c] < 0 {
					next[c] = 0
				}
			}
			if loss(next) <= before {
				break
			}
			t /= 2
		}
		moved := 0.0
		for c := range a {
			moved = max(moved, math.Abs(next[c]-theta[c]))
		}
		copy(theta, next)
		if moved < 1e-8 {
			break
		}
	}
	// Back to the features as they are.
	w := make([]float64, k)
	w[0] = theta[0]
	for c, j := range active[1:] {
		w[j] = theta[c+1] / sd[j]
		w[0] -= theta[c+1] * mean[j] / sd[j]
	}
	return w
}

// solve returns h⁻¹g over the variables not held (0 for those held), by
// Gaussian elimination: h is small and, with the penalty, positive definite.
func solve(h [][]float64, g []float64, held []bool) []float64 {
	var free []int
	for c := range g {
		if !held[c] {
			free = append(free, c)
		}
	}
	m := len(free)
	aug := make([][]float64, m)
	for r, c := range free {
		aug[r] = make([]float64, m+1)
		for s, d := range free {
			aug[r][s] = h[c][d]
		}
		aug[r][m] = g[c]
	}
	for col := range m {
		pivot := col
		for r := col + 1; r < m; r++ {
			if math.Abs(aug[r][col]) > math.Abs(aug[pivot][col]) {
				pivot = r
			}
		}
		aug[col], aug[pivot] = aug[pivot], aug[col]
		if math.Abs(aug[col][col]) < 1e-12 {
			continue
		}
		for r := range m {
			if r != col {
				f := aug[r][col] / aug[col][col]
				for s := col; s <= m; s++ {
					aug[r][s] -= f * aug[col][s]
				}
			}
		}
	}
	out := make([]float64, len(g))
	for r, c := range free {
		if d := aug[r][r]; math.Abs(d) >= 1e-12 {
			out[c] = aug[r][m] / d
		}
	}
	return out
}

func dot(a, b []float64) float64 {
	s := 0.0
	for i := range a {
		s += a[i] * b[i]
	}
	return s
}

// P is the probability that input comes back within the horizon.
func (m *Model) P(x []float64) float64 {
	s := 0.0
	for j, w := range m.Weights {
		s += w * x[j]
	}
	return sigmoid(s)
}

// Contribution is how much one feature moved the log-odds.
type Contribution struct {
	Feature string  `json:"feature"`
	Value   float64 `json:"value"`
}

// Why lists the features that moved this answer, strongest first.
func (m *Model) Why(x []float64) []Contribution {
	var out []Contribution
	for j := 1; j < len(m.Weights); j++ {
		if v := m.Weights[j] * x[j]; math.Abs(v) >= 0.05 {
			out = append(out, Contribution{m.Features[j], math.Round(v*100) / 100})
		}
	}
	slices.SortFunc(out, func(a, b Contribution) int {
		return -cmpAbs(a.Value, b.Value)
	})
	return out
}

func cmpAbs(a, b float64) int {
	switch a, b = math.Abs(a), math.Abs(b); {
	case a < b:
		return -1
	case a > b:
		return 1
	}
	return 0
}

func sigmoid(s float64) float64 { return 1 / (1 + math.Exp(-s)) }

func truth(yes bool) float64 {
	if yes {
		return 1
	}
	return 0
}
