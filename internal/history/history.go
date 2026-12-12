// Package history keeps recent presence transitions so callers can ask
// "was this machine used between T and now?" — e.g. a scheduler that woke a
// machine, ran a job and now decides whether it may power it off.
//
// The log is bounded and, opened with Open, kept on disk, so it survives
// daemon restarts (`used update`). While the daemon is away the state is
// unknown: a gap longer than GapTolerance is recorded as such, and a window
// overlapping it is reported incomplete. Report.Complete says whether the
// log covers the whole window asked about.
package history

import (
	"bytes"
	"encoding/json"
	"fmt"
	"os"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/KilianSen/used/internal/presence"
)

// Unknown marks time the daemon wasn't watching (it was stopped or crashed).
const Unknown presence.State = "unknown"

// GapTolerance: a daemon restart shorter than this (an update) is bridged;
// a longer absence is recorded as Unknown.
const GapTolerance = 2 * time.Minute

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

	// Persistence (Open): transitions are appended to path as JSON lines;
	// alive holds the last time the daemon was known to run.
	path, alive string
	file        *os.File
	lines       int
	write       func(path string, data []byte) error
}

func New(max int) *Log {
	if max < 1 {
		max = DefaultMax
	}
	return &Log{max: max}
}

// Open loads the log kept at path (JSON lines) and keeps appending to it.
// write creates files with the right permissions (atomically). A previous
// run's absence longer than GapTolerance, up to now, is recorded as Unknown.
func Open(path string, max int, now time.Time, write func(path string, data []byte) error) (*Log, error) {
	l := New(max)
	l.path, l.alive, l.write = path, path+".alive", write
	if b, err := os.ReadFile(path); err == nil {
		for _, line := range bytes.Split(b, []byte("\n")) {
			var t Transition
			if len(bytes.TrimSpace(line)) > 0 && json.Unmarshal(line, &t) == nil {
				l.items = append(l.items, t)
			}
		}
		if len(l.items) > l.max {
			l.items = slices.Clone(l.items[len(l.items)-l.max:])
		}
	}
	if n := len(l.items); n > 0 {
		last := l.items[n-1].At
		if b, err := os.ReadFile(l.alive); err == nil {
			if t, err := time.Parse(time.RFC3339Nano, strings.TrimSpace(string(b))); err == nil && t.After(last) {
				last = t
			}
		}
		if now.Sub(last) > GapTolerance && l.items[n-1].To != Unknown {
			l.items = append(l.items, Transition{At: last.UTC(), From: l.items[n-1].To, To: Unknown, Reasons: []string{"daemon_stopped"}})
		}
	}
	if err := l.compact(); err != nil {
		return nil, err
	}
	return l, nil
}

// compact rewrites the file with the kept items and reopens it for append.
func (l *Log) compact() error {
	var buf bytes.Buffer
	for _, t := range l.items {
		b, _ := json.Marshal(t)
		buf.Write(append(b, '\n'))
	}
	if l.file != nil {
		l.file.Close()
	}
	if err := l.write(l.path, buf.Bytes()); err != nil {
		return err
	}
	f, err := os.OpenFile(l.path, os.O_WRONLY|os.O_APPEND, 0)
	if err != nil {
		return err
	}
	l.file, l.lines = f, len(l.items)
	return nil
}

// Alive records that the daemon is running now (call it every minute and
// at exit): the next start measures its absence from here.
func (l *Log) Alive(now time.Time) {
	if l.write != nil {
		_ = l.write(l.alive, []byte(now.UTC().Format(time.RFC3339Nano)+"\n"))
	}
}

// Close flushes and closes the file.
func (l *Log) Close() {
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.file != nil {
		l.file.Close()
		l.file = nil
	}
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
	if l.file != nil {
		b, _ := json.Marshal(t)
		_, _ = l.file.Write(append(b, '\n'))
		if l.lines++; l.lines > 2*l.max {
			_ = l.compact()
		}
	}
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
		if cur == Unknown && end.After(segStart) {
			r.Complete = false // the daemon wasn't watching for part of the window
			return
		}
		if cur == "" || cur == presence.Unused || cur == Unknown {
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
