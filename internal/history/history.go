// Package history keeps recent presence transitions so callers can ask
// "was this machine used between T and now?" — e.g. a scheduler that woke a
// machine, ran a job and now decides whether it may power it off.
//
// The log lives in memory: it covers the time since the daemon started, up
// to a bounded number of transitions. Report.Complete says whether it covers
// the whole window asked about; use before the daemon started is unknown.
package history

import (
	"fmt"
	"sync"
	"time"

	"github.com/KilianSen/used/internal/presence"
)

// DefaultMax bounds the log. Transitions are rare (a few dozen a day), so
// this covers weeks; when it fills, the oldest are dropped.
const DefaultMax = 4096

// Transition is one state change. The first one after the daemon starts has
// no From.
type Transition struct {
	At      time.Time      `json:"at"`
	From    presence.State `json:"from,omitempty"`
	To      presence.State `json:"to"`
	Reasons []string       `json:"reasons"`
}

// Report answers "was the machine used in [Since, Until]?". Used means the
// state was active or present (a manual hold counts) at any point.
type Report struct {
	Since        time.Time      `json:"since"`
	Until        time.Time      `json:"until"`
	CoveredFrom  *time.Time     `json:"covered_from"`             // earliest time the log knows the state; null = nothing recorded
	Complete     bool           `json:"complete"`                 // the log covers all of [since, until]
	Used         bool           `json:"used"`                     // within the covered part
	UsedSeconds  int64          `json:"used_seconds"`             // time spent active or present
	FirstUsedAt  *time.Time     `json:"first_used_at"`            // null = not used
	LastUsedAt   *time.Time     `json:"last_used_at"`             // until, if used right now
	StateAtSince presence.State `json:"state_at_since,omitempty"` // empty when not complete
	Transitions  []Transition   `json:"transitions"`
}

type Log struct {
	mu    sync.Mutex
	max   int
	items []Transition
}

func New(max int) *Log {
	if max < 1 {
		max = DefaultMax
	}
	return &Log{max: max}
}

// Record appends a transition. Times are wall-clock: if the clock stepped
// back, a transition is moved up to the previous one's time, so the log
// stays ordered.
func (l *Log) Record(t Transition) {
	t.At = t.At.UTC()
	t.Reasons = append([]string(nil), t.Reasons...)
	l.mu.Lock()
	defer l.mu.Unlock()
	if n := len(l.items); n > 0 && t.At.Before(l.items[n-1].At) {
		t.At = l.items[n-1].At
	}
	if len(l.items) == l.max {
		copy(l.items, l.items[1:])
		l.items = l.items[:len(l.items)-1]
	}
	l.items = append(l.items, t)
}

// Query reports on [since, now]. A zero since means "as far back as known".
func (l *Log) Query(since, now time.Time) Report {
	l.mu.Lock()
	items := append([]Transition(nil), l.items...)
	l.mu.Unlock()

	since, now = since.UTC(), now.UTC()
	r := Report{Since: since, Until: now, Transitions: []Transition{}}
	if len(items) == 0 {
		if r.Since.IsZero() {
			r.Since = now
		}
		return r
	}
	covered := items[0].At
	r.CoveredFrom = &covered
	if r.Since.IsZero() {
		r.Since = covered
	}
	start := r.Since
	if start.After(now) {
		// A window that starts in the future (clocks disagree, or ours
		// stepped back): we can't vouch for it.
		return r
	}
	r.Complete = !start.Before(covered)
	if !r.Complete {
		start = covered
	}
	// State at start: the last transition at or before it.
	var cur presence.State
	i := 0
	for ; i < len(items) && !items[i].At.After(start); i++ {
		cur = items[i].To
	}
	if r.Complete {
		r.StateAtSince = cur
	}
	for _, t := range items {
		if !t.At.Before(start) && !t.At.After(now) {
			r.Transitions = append(r.Transitions, t)
		}
	}

	// Walk the segments [segStart, next transition) and sum the used ones.
	var used time.Duration
	segStart := start
	span := func(end time.Time) {
		if cur == "" || cur == presence.Unused {
			return
		}
		r.Used = true
		if r.FirstUsedAt == nil {
			t := segStart
			r.FirstUsedAt = &t
		}
		t := end
		r.LastUsedAt = &t
		used += end.Sub(segStart)
	}
	for ; i < len(items) && !items[i].At.After(now); i++ {
		span(items[i].At)
		segStart, cur = items[i].At, items[i].To
	}
	span(now)
	r.UsedSeconds = int64(used / time.Second)
	return r
}

// ParseSince reads a window start: empty (as far back as known), a duration
// before now ("2h", "90m") or an RFC 3339 time.
func ParseSince(s string, now time.Time) (time.Time, error) {
	if s == "" {
		return time.Time{}, nil
	}
	if d, err := time.ParseDuration(s); err == nil {
		if d < 0 {
			return time.Time{}, fmt.Errorf("since: negative duration %q", s)
		}
		return now.Add(-d), nil
	}
	t, err := time.Parse(time.RFC3339, s)
	if err != nil {
		return time.Time{}, fmt.Errorf("since: want a duration (2h) or RFC 3339 time, got %q", s)
	}
	return t, nil
}
