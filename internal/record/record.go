// Package record keeps a detailed log of what the daemon saw, for trying new
// ways of telling whether someone is there against what really happened.
//
// It is off unless [record] enabled = true. Each source (the system probe,
// each login session's agent) gets a line once a minute, whenever something
// about it changes, and when input comes back after a gap. Lines hold signals
// and decisions, never process IDs, app names or anything typed. Files are
// per day (UTC), readable by admins only (by the user for a per-user daemon);
// past days are compressed and days older than Keep are deleted.
package record

import (
	"bufio"
	"bytes"
	"compress/gzip"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"sort"
	"strings"
	"time"

	"github.com/KilianSen/used/internal/presence"
	"github.com/KilianSen/used/internal/sense"
)

// Line is one source at one moment.
type Line struct {
	At       time.Time      `json:"at"`
	Session  string         `json:"session,omitempty"` // "" = the daemon's own probe
	UserHash string         `json:"user_hash,omitempty"`
	Why      string         `json:"why"` // first, minute, change or input
	State    presence.State `json:"state"`
	Reasons  []string       `json:"reasons"`
	Machine  presence.State `json:"machine"` // the machine's state, all sources together
	Override string         `json:"override,omitempty"`
	// Workloads is how many leases were registered; Filtered the kinds of
	// evidence they caused, which the state didn't count.
	Workloads int           `json:"workloads,omitempty"`
	Filtered  []string      `json:"filtered,omitempty"`
	Reading   sense.Reading `json:"reading"`
}

// Why a line was written.
const (
	First  = "first"  // the source wasn't recorded before
	Minute = "minute" // nothing else happened for a minute
	Change = "change"
	Input  = "input" // input after a gap
)

const (
	every = time.Minute
	// gap: input after this long without any is worth a line of its own:
	// it is when a break ended.
	gap = 30 * time.Second
)

// MaxGap is the longest time between two lines of a source that is still
// watched: a minute, and some slack for a slow tick.
const MaxGap = every + 30*time.Second

// Recorder writes lines. It isn't safe for concurrent use.
type Recorder struct {
	dir     string
	keep    time.Duration
	create  func(path string) error // makes an empty file with the right permissions
	f       *os.File
	day     string
	last    map[string]Line // by session: the last line written
	prev    map[string]Line // by session: the last line seen
	failing bool
}

// Open starts recording into dir. create makes an empty file only its owner
// (admins, or the user) can read.
func Open(dir string, keep time.Duration, create func(path string) error) (*Recorder, error) {
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return nil, err
	}
	return &Recorder{dir: dir, keep: keep, create: create, last: map[string]Line{}, prev: map[string]Line{}}, nil
}

// Add records the sources of one tick, as far as they're worth a line. A
// source that isn't in a tick is no longer watched; its next line is First.
func (r *Recorder) Add(lines []Line) error {
	seen := map[string]bool{}
	var out []Line
	for _, l := range lines {
		seen[l.Session] = true
		l = clean(l)
		prev, hadPrev := r.prev[l.Session]
		r.prev[l.Session] = l
		last, ok := r.last[l.Session]
		switch {
		case !ok:
			l.Why = First
		case hadPrev && prev.Reading.Idle >= gap && l.Reading.Idle < prev.Reading.Idle:
			l.Why = Input
		case changed(last, l):
			l.Why = Change
		case l.At.Sub(last.At) >= every || l.At.Before(last.At):
			l.Why = Minute
		default:
			continue
		}
		r.last[l.Session] = l
		out = append(out, l)
	}
	for s := range r.last {
		if !seen[s] {
			delete(r.last, s)
			delete(r.prev, s)
		}
	}
	if len(out) == 0 {
		return nil
	}
	return r.write(out)
}

func (r *Recorder) write(lines []Line) error {
	day := lines[0].At.UTC().Format(time.DateOnly)
	if r.f == nil || day > r.day { // never back to an earlier day: the clock was set back
		if err := r.rotate(day, lines[0].At); err != nil {
			return r.fail(err)
		}
	}
	var buf bytes.Buffer
	for _, l := range lines {
		b, err := json.Marshal(l)
		if err != nil {
			return err
		}
		buf.Write(append(b, '\n'))
	}
	if _, err := r.f.Write(buf.Bytes()); err != nil {
		return r.fail(err)
	}
	r.failing = false
	return nil
}

// fail closes the file so that the next write starts afresh. It returns
// the error the first time only: it would otherwise fill the log.
func (r *Recorder) fail(err error) error {
	if r.f != nil {
		r.f.Close()
		r.f = nil
	}
	if r.failing {
		return nil
	}
	r.failing = true
	return err
}

func (r *Recorder) rotate(day string, now time.Time) error {
	if r.f != nil {
		r.f.Close()
		r.f = nil
	}
	path := filepath.Join(r.dir, day+".jsonl")
	if _, err := os.Stat(path); errors.Is(err, fs.ErrNotExist) {
		if err := r.create(path); err != nil {
			return err
		}
	}
	f, err := os.OpenFile(path, os.O_WRONLY|os.O_APPEND, 0)
	if err != nil {
		return err
	}
	r.f, r.day = f, day
	return r.tidy(day, now) // once a day, and at start
}

// tidy compresses past days and deletes those older than keep.
func (r *Recorder) tidy(today string, now time.Time) error {
	entries, err := os.ReadDir(r.dir)
	if err != nil {
		return err
	}
	oldest := now.Add(-r.keep).UTC().Format(time.DateOnly)
	var errs []error
	for _, e := range entries {
		day, ext, ok := dayOf(e.Name())
		path := filepath.Join(r.dir, e.Name())
		switch {
		case !ok:
		case day < oldest:
			errs = append(errs, os.Remove(path))
		case ext == ".jsonl" && day != today:
			errs = append(errs, r.compress(path))
		}
	}
	return errors.Join(errs...)
}

func (r *Recorder) compress(path string) error {
	b, err := os.ReadFile(path)
	if err != nil {
		return err
	}
	gz := path + ".gz"
	if _, err := os.Stat(gz); err == nil {
		// Both exist (stopped while compressing): keep both lines, in order.
		old, err := readFile(gz)
		if err != nil {
			return err
		}
		b = append(old, b...)
	}
	var buf bytes.Buffer
	w := gzip.NewWriter(&buf)
	if _, err := w.Write(b); err != nil {
		return err
	}
	if err := w.Close(); err != nil {
		return err
	}
	tmp := gz + ".tmp"
	if err := r.create(tmp); err != nil {
		return err
	}
	f, err := os.OpenFile(tmp, os.O_WRONLY|os.O_TRUNC, 0)
	if err != nil {
		return err
	}
	_, err = f.Write(buf.Bytes())
	if cerr := f.Close(); err == nil {
		err = cerr
	}
	if err == nil {
		err = os.Rename(tmp, gz)
	}
	if err != nil {
		os.Remove(tmp)
		return err
	}
	return os.Remove(path)
}

// Close ends the current file.
func (r *Recorder) Close() error {
	if r.f == nil {
		return nil
	}
	err := r.f.Close()
	r.f = nil
	return err
}

// dayOf parses YYYY-MM-DD.jsonl or YYYY-MM-DD.jsonl.gz.
func dayOf(name string) (day, ext string, ok bool) {
	day, ext, _ = strings.Cut(name, ".")
	ext = "." + ext
	if ext != ".jsonl" && ext != ".jsonl.gz" {
		return "", "", false
	}
	if _, err := time.Parse(time.DateOnly, day); err != nil {
		return "", "", false
	}
	return day, ext, true
}

// clean drops what a recording doesn't need and shouldn't keep.
func clean(l Line) Line {
	ev := make([]sense.Evidence, 0, len(l.Reading.Evidence))
	for _, e := range l.Reading.Evidence {
		ev = append(ev, sense.Evidence{Kind: e.Kind, Detail: e.Detail})
	}
	l.Reading.Evidence = ev
	l.Filtered = slices.Compact(slices.Sorted(slices.Values(l.Filtered)))
	return l
}

// changed: something other than the passing of time.
func changed(a, b Line) bool {
	ra, rb := a.Reading, b.Reading
	return a.State != b.State || !slices.Equal(a.Reasons, b.Reasons) || a.Machine != b.Machine ||
		a.Override != b.Override || a.Workloads != b.Workloads || !slices.Equal(a.Filtered, b.Filtered) ||
		ra.Source != rb.Source || ra.Locked != rb.Locked || ra.Remote != rb.Remote || ra.NoSession != rb.NoSession ||
		ra.Display != rb.Display || ra.Lid != rb.Lid || !sameTime(ra.Terminal, rb.Terminal) || !sameTime(ra.Shell, rb.Shell) ||
		!slices.Equal(kinds(ra.Evidence), kinds(rb.Evidence))
}

func kinds(ev []sense.Evidence) []string {
	var out []string
	for _, e := range ev {
		out = append(out, e.Kind)
	}
	slices.Sort(out)
	return slices.Compact(out)
}

// sameTime: within a second. Some are worked out from process start times
// and move by milliseconds from one reading to the next.
func sameTime(a, b *time.Time) bool {
	return a == nil && b == nil || a != nil && b != nil && a.Sub(*b).Abs() < time.Second
}

// Read calls fn for every line in dir, oldest file first. A damaged line is
// skipped; a damaged file ends the reading with an error.
func Read(dir string, fn func(Line) error) error {
	entries, err := os.ReadDir(dir)
	if err != nil {
		return err
	}
	byDay := map[string][]string{}
	for _, e := range entries {
		if day, _, ok := dayOf(e.Name()); ok {
			byDay[day] = append(byDay[day], e.Name())
		}
	}
	days := make([]string, 0, len(byDay))
	for d := range byDay {
		days = append(days, d)
	}
	sort.Strings(days)
	for _, d := range days {
		names := byDay[d]
		sort.Sort(sort.Reverse(sort.StringSlice(names))) // .jsonl.gz before .jsonl
		for _, n := range names {
			b, err := readFile(filepath.Join(dir, n))
			if err != nil {
				return fmt.Errorf("%s: %w", n, err)
			}
			sc := bufio.NewScanner(bytes.NewReader(b))
			sc.Buffer(make([]byte, 0, 64<<10), 1<<20)
			for sc.Scan() {
				var l Line
				if json.Unmarshal(sc.Bytes(), &l) != nil {
					continue
				}
				if err := fn(l); err != nil {
					return err
				}
			}
		}
	}
	return nil
}

func readFile(path string) ([]byte, error) {
	if !strings.HasSuffix(path, ".gz") {
		return os.ReadFile(path)
	}
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	z, err := gzip.NewReader(f)
	if err != nil {
		return nil, err
	}
	defer z.Close()
	return io.ReadAll(z)
}
