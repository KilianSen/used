// Package history keeps recent presence transitions so callers can ask
// "was this machine used between T and now?" — e.g. a scheduler that woke a
// machine, ran a job and now decides whether it may power it off.
//
// The log is bounded and, opened with Open, kept on disk, so it survives
// daemon restarts (`used update`). Time the machine was off or asleep is
// recorded as that: nobody used it. While the machine ran without the daemon
// the state is unknown: a gap longer than GapTolerance is recorded as such,
// and a window overlapping it is reported incomplete. Report.Complete says
// whether the log covers the whole window asked about.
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

// States only the history has, next to presence's.
const (
	Unknown    presence.State = "unknown" // the daemon wasn't watching (stopped or crashed)
	Off        presence.State = "off"
	Asleep     presence.State = "asleep"
	Hibernated presence.State = "hibernated"
)

// idle: nobody can have used the machine in this state.
func idle(s presence.State) bool {
	return s == presence.Unused || s == Off || s == Asleep || s == Hibernated
}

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
	StateUntil   *time.Time     `json:"state_until,omitempty"`    // when that state ended (until, if it hasn't)
	IgnoredInput bool           `json:"ignored_input,omitempty"`  // someone gave input that doesn't count as use (remote, release, locked)
	Transitions  []Transition   `json:"transitions"`
}

type Log struct {
	mu    sync.Mutex
	max   int
	items []Transition

	// Persistence (Open): transitions are appended to path as JSON lines;
	// alive holds the last time the daemon was known to run, and how it ended.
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

// How the previous run ended, the second line of the alive file. Files from
// v0.4.1 have no such line, which reads as stopped: the cautious answer.
const (
	running  = "running" // still there: it crashed or lost power
	stopped  = "stopped"
	shutdown = "shutdown"
)

// Options for Open.
type Options struct {
	Path string // JSON lines
	Max  int
	Now  time.Time
	// Write creates files with the right permissions (atomically).
	Write func(path string, data []byte) error
	// Boot is when the machine started; zero = not known, then powered-off
	// time is recorded as Unknown.
	Boot time.Time
	// CrashIsOff: a run that ended without a word before Boot went down with
	// the machine. True for a service the OS restarts after a crash, not for
	// a per-user daemon, which also dies when its user logs out.
	CrashIsOff bool
	// RanAfter reports whether the machine was still running well after
	// last, before it booted at boot: then a crash didn't take it down.
	// Optional.
	RanAfter func(last, boot time.Time) bool
	// WentDownAt reports whether the machine shut down around t, where the
	// daemon can't tell while being stopped. Optional.
	WentDownAt func(t time.Time) bool
}

// Open loads the log kept at o.Path and keeps appending to it. The time
// since the previous run is recorded as Off if the machine was, or as
// Unknown if it's longer than GapTolerance.
func Open(o Options) (*Log, error) {
	l := New(o.Max)
	now, path := o.Now.Round(0), o.Path
	l.path, l.alive, l.write = path, path+".alive", o.Write
	if b, err := os.ReadFile(path); err == nil {
		for line := range bytes.SplitSeq(b, []byte("\n")) {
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
		last, end := l.items[n-1].At, stopped
		if b, err := os.ReadFile(l.alive); err == nil {
			at, how, _ := strings.Cut(strings.TrimSpace(string(b)), "\n")
			if t, err := time.Parse(time.RFC3339Nano, at); err == nil {
				if !t.Before(last) {
					last, end = t, how
				} else if how == running {
					end = how // it is written once a minute, transitions right away
				}
			}
		}
		add := func(at time.Time, to presence.State, reason string) {
			l.items = append(l.items, Transition{At: at.UTC(), From: l.items[len(l.items)-1].To, To: to, Reasons: []string{reason}})
		}
		rebooted := o.Boot.After(last) && !o.Boot.After(now)
		switch {
		case rebooted && (end == shutdown || end == running && o.CrashIsOff && !(o.RanAfter != nil && o.RanAfter(last, o.Boot)) ||
			end == stopped && o.WentDownAt != nil && o.WentDownAt(last)):
			add(last, Off, "powered_off")
			if now.Sub(o.Boot) > GapTolerance {
				add(o.Boot, Unknown, "daemon_stopped")
			} else {
				add(o.Boot, presence.Unused, "booted")
			}
		case now.Sub(last) > GapTolerance && l.items[n-1].To != Unknown:
			add(last, Unknown, "daemon_stopped")
		}
		if n := len(l.items); n > l.max {
			l.items = slices.Clone(l.items[n-l.max:])
		}
	}
	if err := l.compact(); err != nil {
		return nil, err
	}
	// Until Alive says otherwise: a daemon that fails to start isn't watching.
	l.mark(now, stopped)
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

// Alive records that the daemon is running now (call it every minute): the
// next start measures its absence from here.
func (l *Log) Alive(now time.Time) { l.mark(now, running) }

// Stopped records that the daemon ends now, on purpose; off: because the
// machine is shutting down.
func (l *Log) Stopped(now time.Time, off bool) {
	if off {
		l.mark(now, shutdown)
	} else {
		l.mark(now, stopped)
	}
}

func (l *Log) mark(now time.Time, how string) {
	if l.write != nil {
		_ = l.write(l.alive, []byte(now.UTC().Format(time.RFC3339Nano)+"\n"+how+"\n"))
	}
}

// Slept records that the machine was asleep in [from, to].
func (l *Log) Slept(from, to time.Time, before presence.State) {
	l.Record(Transition{At: from, From: before, To: Asleep, Reasons: []string{"suspended"}})
	l.Record(Transition{At: to, From: Asleep, To: presence.Unused, Reasons: []string{"resumed"}})
}

const ignoredInput = "ignored_input"

// Ignored records input at a time when the machine stayed unused.
func (l *Log) Ignored(at time.Time) {
	l.Record(Transition{At: at, From: presence.Unused, To: presence.Unused, Reasons: []string{ignoredInput}})
}

// AmendSleep corrects the sleep recorded from `from` once it's known to have
// been something else (Off or Hibernated).
func (l *Log) AmendSleep(from time.Time, to presence.State, reason string) {
	from = from.UTC().Round(0)
	l.mu.Lock()
	defer l.mu.Unlock()
	for i := len(l.items) - 1; i >= 0; i-- {
		if t := &l.items[i]; t.To != Asleep || !t.At.Equal(from) {
			continue
		}
		l.items[i].To, l.items[i].Reasons = to, []string{reason}
		if i+1 < len(l.items) && l.items[i+1].From == Asleep {
			l.items[i+1].From = to
		}
		if l.file != nil {
			_ = l.compact()
		}
		return
	}
}

// Transitions returns a copy of what the log holds, oldest first.
func (l *Log) Transitions() []Transition {
	l.mu.Lock()
	defer l.mu.Unlock()
	return slices.Clone(l.items)
}

// ReadFile reads the transitions kept at path by Open, without opening the
// log: for tools that only look. Lines that don't parse are skipped.
func ReadFile(path string) ([]Transition, error) {
	b, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	var out []Transition
	for line := range bytes.SplitSeq(b, []byte("\n")) {
		var t Transition
		if len(bytes.TrimSpace(line)) > 0 && json.Unmarshal(line, &t) == nil {
			out = append(out, t)
		}
	}
	return out, nil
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
	t.At = t.At.UTC().Round(0) // wall clock only: Go's other clock stops during sleep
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

	since, now = since.UTC().Round(0), now.UTC().Round(0)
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
		end := now
		j := i
		for j < len(items) && items[j].To == cur { // notes (ignored input, an override) don't end it
			j++
		}
		if j < len(items) && items[j].At.Before(now) {
			end = items[j].At
		}
		r.StateUntil = &end
	}
	for _, t := range items {
		if t.At.Before(start) {
			continue
		}
		if slices.Contains(t.Reasons, ignoredInput) {
			r.IgnoredInput = true
		}
		if !t.At.After(now) {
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
		if cur == "" || cur == Unknown || idle(cur) {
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
	for ; i < len(items); i++ {
		// Recorded after "now": the clock was set back since. When these
		// happened is lost, but not that they did.
		r.Complete = false
		if s := items[i].To; s != Unknown && !idle(s) && !r.Used {
			r.Used, r.FirstUsedAt, r.LastUsedAt = true, &now, &now
		}
	}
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
