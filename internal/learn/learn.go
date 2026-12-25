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
	"sort"
	"time"

	"github.com/KilianSen/used/internal/history"
	"github.com/KilianSen/used/internal/presence"
	"github.com/KilianSen/used/internal/record"
	"github.com/KilianSen/used/internal/sense"
)

// Horizon is how far ahead the model looks by default.
const Horizon = 10 * time.Minute

// halfLife: data this old counts half.
const halfLife = 21 * 24 * time.Hour

// names are the features, in the order of a sample's X. Bias is always 1.
var names = [...]string{
	"bias", "log_idle_min", "hour_sin", "hour_cos", "weekend",
	sense.KindFullscreen, sense.KindAssertion, sense.KindAudio, sense.KindCamera,
	sense.KindForeground, sense.KindDevice, sense.KindBluetooth,
	"locked", "remote", "display_off", "lid_closed", "no_session", "ssh_recent", "audio_display_off",
}

// Features names a model's weights, in order.
var Features = names[:]

// Vec is a sample's features, kept compact: there are weeks of them.
type Vec [len(names)]float32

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

// Baseline are the features of the model that knows only how long the break
// has lasted and when it is: what the signals must beat.
var Baseline = []string{"bias", "log_idle_min", "hour_sin", "hour_cos", "weekend"}

// Sample is one recorded moment of a break.
type Sample struct {
	At      time.Time
	Session string
	X       Vec
	Yes     bool      // input came back within the horizon
	Settled time.Time // when that was known
	W       float64   // 1 / the number of samples of its break: each break counts once
	Break   int       // which break it belongs to
}

// seen weighs the samples settled by now so that each break counts once,
// by its samples settled by then: those after would tell how long it went
// on. 0 for the rest. breaks counts the breaks with any.
func seen(samples []Sample, now time.Time) (w []float64, breaks int) {
	n := map[int]int{}
	for _, s := range samples {
		if !s.Settled.After(now) {
			n[s.Break]++
		}
	}
	w = make([]float64, len(samples))
	for i, s := range samples {
		if !s.Settled.After(now) {
			w[i] = 1 / float64(n[s.Break])
		}
	}
	return w, len(n)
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

func vec(l record.Line, loc *time.Location) Vec {
	var v Vec
	for j, f := range X(l, loc) {
		v[j] = float32(f)
	}
	return v
}

// Interval is a span of time.
type Interval struct{ From, To time.Time }

// Down lists when the history says the machine was asleep, hibernated or
// off: nobody gave input then.
func Down(ts []history.Transition) []Interval {
	var out []Interval
	var from time.Time
	down := false
	for _, t := range ts {
		switch d := t.To == history.Asleep || t.To == history.Hibernated || t.To == history.Off; {
		case d && !down:
			from, down = t.At, true
		case !d && down:
			out = append(out, Interval{from, t.At})
			down = false
		}
	}
	return out // one still open has no end to vouch for
}

// Samples finds the moments of breaks in lines (in the order recorded) and
// whether input came back within horizon of each, as Builder does.
func Samples(lines []record.Line, loc *time.Location, idleAfter, horizon time.Duration, down []Interval) []Sample {
	b := NewBuilder(loc, idleAfter, horizon, down)
	for _, l := range lines {
		b.Add(l)
	}
	s, _ := b.Finish()
	return s
}

// Censored counts the moments left out for want of an answer.
type Censored struct {
	Breaks  int `json:"breaks"` // breaks that lost moments so
	Samples int `json:"samples"`
}

// Builder finds samples in lines fed to it in the order recorded. It keeps
// per source only the moments still waiting for their answer, so weeks of
// lines are never in memory at once.
//
// Moments without an answer are left out: the recording stopped, or a hold
// or release hid it. A gap in the recording while the machine was down
// (asleep, off) is watched time without input: a moment whose horizon ends
// in it is a no, known when the recording resumes.
type Builder struct {
	loc                *time.Location
	idleAfter, horizon time.Duration
	down               []Interval
	sources            map[string]*source
	out                []Sample
	breaks             int
	censored           int
	cut                map[int]bool // breaks that lost moments
}

type source struct {
	name    string
	prev    record.Line
	started bool
	brk     int // the current break; -1 between breaks
	pending []moment
}

// moment of a break, waiting for its answer.
type moment struct {
	at, since time.Time
	x         Vec
	brk       int
}

// NewBuilder starts finding samples; down is when the machine was asleep or
// off (Down).
func NewBuilder(loc *time.Location, idleAfter, horizon time.Duration, down []Interval) *Builder {
	return &Builder{loc: loc, idleAfter: idleAfter, horizon: horizon, down: down,
		sources: map[string]*source{}, cut: map[int]bool{}}
}

// lastInput is the latest input a line knows of: at the machine, or over
// SSH, which presence counts as a return too while Idle grows on.
func lastInput(l record.Line) time.Time {
	t := l.At.Add(-l.Reading.Idle)
	if ts := l.Reading.Terminal; ts != nil && ts.After(t) && !ts.After(l.At) {
		t = *ts
	}
	return t
}

// back: input that presence took for a person came after since.
func back(l record.Line, since time.Time) bool {
	return l.State == presence.Active && lastInput(l).Sub(since) > time.Second
}

// Add feeds the next line.
func (b *Builder) Add(l record.Line) {
	s := b.sources[l.Session]
	if s == nil {
		s = &source{name: l.Session, brk: -1}
		b.sources[l.Session] = s
	}
	gap := s.started && l.At.Sub(s.prev.At) > record.MaxGap
	slept := gap && b.slept(s.prev.At, l.At)
	held := l.Override != "none" && l.Override != ""
	keep := s.pending[:0]
	for _, m := range s.pending {
		switch {
		case gap && !slept:
			b.censor(m) // not watched meanwhile
		case gap && l.At.Sub(m.at) > b.horizon:
			b.settle(s, m, false, l.At) // the time ran out while it was down
		case l.At.Sub(m.at) > b.horizon:
			b.settle(s, m, false, m.at.Add(b.horizon))
		case held:
			b.censor(m)
		case back(l, m.since):
			b.settle(s, m, true, l.At)
		default:
			keep = append(keep, m)
		}
	}
	s.pending = keep
	if s.started && (gap || back(l, lastInput(s.prev))) {
		s.brk = -1
	}
	s.prev, s.started = l, true
	r := l.Reading
	if r.Source == sense.SourceNone || r.Idle < b.idleAfter || l.State == presence.Active || held {
		return
	}
	if s.brk < 0 {
		s.brk = b.breaks
		b.breaks++
	}
	s.pending = append(s.pending, moment{at: l.At, since: lastInput(l), x: vec(l, b.loc), brk: s.brk})
}

// slept: the machine was down throughout the gap [from, to], give or take
// a line at either end.
func (b *Builder) slept(from, to time.Time) bool {
	i := sort.Search(len(b.down), func(i int) bool { return !b.down[i].To.Before(to.Add(-record.MaxGap)) })
	return i < len(b.down) && !b.down[i].From.After(from.Add(record.MaxGap))
}

func (b *Builder) settle(s *source, m moment, yes bool, at time.Time) {
	b.out = append(b.out, Sample{At: m.at, Session: s.name, X: m.x, Yes: yes, Settled: at, Break: m.brk})
}

func (b *Builder) censor(m moment) {
	b.censored++
	b.cut[m.brk] = true
}

// Finish ends the recording: moments still waiting are left out. The
// samples come in the order of their moments.
func (b *Builder) Finish() ([]Sample, Censored) {
	for _, s := range b.sources {
		for _, m := range s.pending {
			b.censor(m)
		}
		s.pending = nil
	}
	n := map[int]int{}
	for _, x := range b.out {
		n[x.Break]++
	}
	for i := range b.out {
		b.out[i].W = 1 / float64(n[b.out[i].Break])
	}
	slices.SortStableFunc(b.out, func(a, b Sample) int { return a.At.Compare(b.At) })
	return b.out, Censored{Breaks: len(b.cut), Samples: b.censored}
}

// Model is a trained logistic regression.
type Model struct {
	Features []string  `json:"features"`
	Weights  []float64 `json:"weights"`
	Breaks   int       `json:"breaks"` // how many breaks it learned from
	Weight   float64   `json:"weight"` // the same, older ones counting less
	Trained  time.Time `json:"trained"`
}

// Fit trains on the samples settled by now, using only the named features
// (all if none). nil if there's nothing to learn from.
func Fit(samples []Sample, now time.Time, features ...string) *Model {
	return fitFrom(samples, now, nil, features)
}

// fitFrom starts from the weights of prev, if any: a model from a little
// earlier is close to the answer.
func fitFrom(samples []Sample, now time.Time, prev *Model, features []string) *Model {
	use := make([]bool, len(Features))
	for i, f := range Features {
		use[i] = len(features) == 0 || slices.Contains(features, f)
	}
	ws, breaks := seen(samples, now)
	total := 0.0
	for i, s := range samples {
		if ws[i] > 0 {
			ws[i] *= math.Exp2(-float64(max(now.Sub(s.At), 0)) / float64(halfLife))
			total += ws[i]
		}
	}
	if total == 0 {
		return nil
	}
	var start []float64
	if prev != nil {
		start = prev.Weights
	}
	return &Model{Features: Features, Weights: fit(samples, ws, total, use, start), Breaks: breaks, Weight: total, Trained: now}
}

// fit minimises the weighted log loss plus penalties, on standardised
// features, keeping positive weights at 0 or above: Newton's method, with
// weights that would turn negative held at 0 while the data pushes them there.
// Samples of weight 0 don't count; start (weights, optional) is where to begin.
func fit(samples []Sample, ws []float64, total float64, use []bool, start []float64) []float64 {
	k := len(Features)
	var mean, sd [len(names)]float64
	for i := range samples {
		if w := ws[i]; w > 0 {
			for j := 1; j < k; j++ {
				mean[j] += w * float64(samples[i].X[j])
			}
		}
	}
	for j := range mean {
		mean[j] /= total
	}
	for i := range samples {
		if w := ws[i]; w > 0 {
			for j := 1; j < k; j++ {
				d := float64(samples[i].X[j]) - mean[j]
				sd[j] += w * d * d
			}
		}
	}
	active := []int{0}
	for j := 1; j < k; j++ {
		sd[j] = math.Sqrt(sd[j] / total)
		if use[j] && sd[j] > 1e-9 { // a signal that never changed teaches nothing
			active = append(active, j)
		}
	}
	a := len(active)
	z := make([]float64, a)
	standardise := func(x *Vec) {
		z[0] = 1
		for c := 1; c < a; c++ {
			j := active[c]
			z[c] = (float64(x[j]) - mean[j]) / sd[j]
		}
	}
	// About two breaks' worth of doubt per weight, on the weights as they
	// are: on standardised ones a rare signal, which hardly varies, would get
	// a large weight cheaply, and larger the more data.
	lambda := 2 / total
	pen := make([]float64, a)
	for c := 1; c < a; c++ {
		pen[c] = lambda / sq(sd[active[c]])
	}
	// The bias as if it had also seen a break with input back and one
	// without, like the past average: data all one way mustn't make it sure.
	prior := lambda / 2
	loss := func(th []float64) float64 {
		l := 0.0
		for i := range samples {
			if ws[i] > 0 {
				standardise(&samples[i].X)
				l += ws[i] * logLoss(sigmoid(dot(th, z)), truth(samples[i].Yes))
			}
		}
		l /= total
		for c := 1; c < a; c++ {
			l += pen[c] / 2 * th[c] * th[c]
		}
		return l + prior*(softplus(th[0])+softplus(-th[0]))
	}
	theta := make([]float64, a)
	if start != nil {
		theta[0] = start[0]
		for c, j := range active[1:] {
			theta[c+1] = start[j] * sd[j]
			theta[0] += start[j] * mean[j]
			if positive[j] {
				theta[c+1] = max(theta[c+1], 0)
			}
		}
	}
	held := make([]bool, a)
	grad, hess := make([]float64, a), make([][]float64, a)
	for c := range hess {
		hess[c] = make([]float64, a)
	}
	next := make([]float64, a)
	for range 100 {
		clear(grad)
		for c := range hess {
			clear(hess[c])
		}
		for i := range samples {
			w := ws[i]
			if w == 0 {
				continue
			}
			standardise(&samples[i].X)
			p := sigmoid(dot(theta, z))
			e, v := w*(p-truth(samples[i].Yes)), w*p*(1-p)
			for c := range a {
				grad[c] += e * z[c]
				vz, row := v*z[c], hess[c]
				for d := c; d < a; d++ {
					row[d] += vz * z[d]
				}
			}
		}
		p0 := sigmoid(theta[0])
		for c := range a {
			grad[c] /= total
			for d := c; d < a; d++ {
				hess[c][d] /= total
			}
			if c == 0 {
				grad[c] += prior * (2*p0 - 1)
				hess[c][c] += prior * 2 * p0 * (1 - p0)
			} else {
				grad[c] += pen[c] * theta[c]
				hess[c][c] += pen[c]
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
		before, t, better := loss(theta), 1.0, false
		for range 30 {
			for c, j := range active {
				next[c] = theta[c] - t*dir[c]
				if positive[j] && next[c] < 0 {
					next[c] = 0
				}
			}
			if better = loss(next) <= before; better {
				break
			}
			t /= 2
		}
		if !better {
			break // no step helps: as good as it gets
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

// softplus is log(1+eˣ), without overflow.
func softplus(x float64) float64 { return max(x, 0) + math.Log1p(math.Exp(-math.Abs(x))) }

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

// pv is P of a sample's features.
func (m *Model) pv(x *Vec) float64 {
	s := 0.0
	for j, w := range m.Weights {
		s += w * float64(x[j])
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
