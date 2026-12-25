// Package record keeps a detailed log of what the daemon saw, for trying new
// ways of telling whether someone is there against what really happened.
//
// It is off unless [record] enabled = true. Each source (the system probe,
// each login session's agent) gets a line once a minute, whenever something
// about it changes, and when input comes back after a gap. Lines hold signals
// and decisions, never process IDs, app names or anything typed. Files are
// per day (UTC), readable by admins only (by the user for a per-user daemon);
// past days are compressed and days older than Keep are deleted. A day file
// stops growing at 64 MiB, whatever agents send.
package record

import (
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

// Recorder writes lines. Add isn't safe for concurrent use; the writing
// itself happens on a goroutine of its own, so a slow or stuck disk never
// holds up the caller.
type Recorder struct {
	dir    string
	keep   time.Duration
	create func(path string) error // makes an empty file with the right permissions
	warn   func(error)

	// Used by Add only.
	last    map[string]Line // by session: the last line written
	prev    map[string]Line // by session: the last line seen
	dropped int             // lines the writer had no room for, since the last report

	queue chan job
	done  chan struct{}

	// Used by the writer only.
	f       *os.File
	day     string
	size    int64  // of the day file
	budget  int64  // the most a day file may hold
	full    string // the day the budget was reported
	failing bool
}

const (
	// queued: batches waiting for the disk. A tick makes at most one, so
	// this is a few minutes of a stuck disk; after that lines are dropped.
	queued = 256
	// backwards: a clock set back by more than this starts writing to the
	// earlier day again; less (a correction around midnight) doesn't.
	backwards = time.Hour
	// closeWait: how long Close waits for the disk.
	closeWait = 5 * time.Second
	// budget: a day of a few sessions is a few MB; more is someone's agent
	// sending changes every second, and must not fill the disk.
	budget = 64 << 20
	// settle: a wrong clock is put right well within this.
	settle = 7 * 24 * time.Hour
)

// Open starts recording into dir. create makes an empty file only its owner
// (admins, or the user) can read. warn hears what goes wrong while writing,
// once each time it starts going wrong; nil ignores it.
func Open(dir string, keep time.Duration, create func(path string) error, warn func(error)) (*Recorder, error) {
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return nil, err
	}
	if warn == nil {
		warn = func(error) {}
	}
	r := &Recorder{dir: dir, keep: keep, create: create, warn: warn, last: map[string]Line{}, prev: map[string]Line{},
		queue: make(chan job, queued), done: make(chan struct{}), budget: budget}
	go r.writer()
	return r, nil
}

// Add records the sources of one tick, as far as they're worth a line. A
// source that isn't in a tick is no longer watched; its next line is First.
// It never waits for the disk: an error means lines were dropped because the
// writer is behind.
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
	select {
	case r.queue <- job{lines: out}:
		if r.dropped > 0 {
			n := r.dropped
			r.dropped = 0
			return fmt.Errorf("recording: the disk was too slow, %d lines were dropped", n)
		}
	default:
		r.dropped += len(out)
	}
	return nil
}

func (r *Recorder) writer() {
	defer close(r.done)
	for j := range r.queue {
		if j.synced != nil {
			close(j.synced)
			continue
		}
		r.report(r.write(j.lines))
	}
	if r.f != nil {
		r.report(r.f.Close())
		r.f = nil
	}
}

// report passes on the first error of a run of them: they'd fill the log.
func (r *Recorder) report(err error) {
	if err == nil {
		r.failing = false
		return
	}
	if !r.failing {
		r.warn(err)
	}
	r.failing = true
}

func (r *Recorder) write(lines []Line) error {
	at := lines[0].At.UTC()
	day := at.Format(time.DateOnly)
	switch {
	case r.f == nil, day > r.day:
		if err := r.rotate(day, at); err != nil {
			return err
		}
	case day < r.day && at.Before(dayStart(r.day).Add(-backwards)):
		// Set back for good, not a correction around midnight.
		if err := r.rotate(day, at); err != nil {
			return err
		}
	}
	var buf bytes.Buffer
	for _, l := range lines {
		b, err := json.Marshal(l)
		if err != nil {
			return err
		}
		if r.size+int64(buf.Len()+len(b)+1) > r.budget {
			if r.full != r.day {
				r.full = r.day
				r.warn(fmt.Errorf("recording: %s.jsonl reached %d MiB; no more lines that day", r.day, r.budget>>20))
			}
			break
		}
		buf.Write(append(b, '\n'))
	}
	if buf.Len() == 0 {
		return nil
	}
	if _, err := r.f.Write(buf.Bytes()); err != nil {
		r.f.Close()
		r.f = nil // the next batch opens it afresh
		return err
	}
	r.size += int64(buf.Len())
	return nil
}

func dayStart(day string) time.Time {
	t, _ := time.Parse(time.DateOnly, day)
	return t
}

// rotate opens the file of day. Tidying up comes after and can't stop the
// recording: an old file that can't be compressed or deleted is reported
// and tried again at the next rotation.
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
	f, err := os.OpenFile(path, os.O_RDWR|os.O_APPEND, 0)
	if err != nil {
		return err
	}
	size, err := endLine(f)
	if err != nil {
		f.Close()
		return err
	}
	r.f, r.day, r.size = f, day, size
	if err := r.tidy(day, now); err != nil {
		r.warn(fmt.Errorf("recording: tidying up old files: %w", err))
	}
	return nil
}

// endLine ends a torn last line (a crash while writing), so the next line
// starts on its own, and says how big the file is then.
func endLine(f *os.File) (int64, error) {
	st, err := f.Stat()
	if err != nil {
		return 0, err
	}
	size := st.Size()
	if size == 0 {
		return 0, nil
	}
	last := make([]byte, 1)
	if _, err := f.ReadAt(last, size-1); err != nil {
		return 0, err
	}
	if last[0] == '\n' {
		return size, nil
	}
	if _, err := f.Write([]byte{'\n'}); err != nil {
		return 0, err
	}
	return size + 1, nil
}

// tidy compresses past days and deletes those older than keep.
func (r *Recorder) tidy(today string, now time.Time) error {
	entries, err := os.ReadDir(r.dir)
	if err != nil {
		return err
	}
	oldest := oldestKept(entries, r.keep, today, now)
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

// Tidy deletes the days in dir older than keep, by the same rules as a
// recorder: for when nothing is recording. A missing dir is nothing to do.
func Tidy(dir string, keep time.Duration, now time.Time) error {
	entries, err := os.ReadDir(dir)
	if errors.Is(err, fs.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	oldest := oldestKept(entries, keep, "", now)
	var errs []error
	for _, e := range entries {
		if day, _, ok := dayOf(e.Name()); ok && day < oldest {
			errs = append(errs, os.Remove(filepath.Join(dir, e.Name())))
		}
	}
	return errors.Join(errs...)
}

// oldestKept is the first day not to delete: keep before now. A clock far
// ahead must not delete the real recordings, so:
//   - While recording (today != ""), keep counts from the newest earlier
//     day, too, if that is older: a clock that jumps years ahead deletes
//     nothing. (When nothing records, that would keep the last days forever.)
//   - Days before a gap longer than keep in the recordings are deleted only
//     once the recordings after it span settle: a wrong clock is put right
//     by then. A real long absence keeps them that much longer.
func oldestKept(entries []os.DirEntry, keep time.Duration, today string, now time.Time) string {
	var days []string
	for _, e := range entries {
		if day, _, ok := dayOf(e.Name()); ok {
			days = append(days, day)
		}
	}
	slices.Sort(days)
	days = slices.Compact(days)
	before := func(day string) string { return dayStart(day).Add(-keep).Format(time.DateOnly) }
	oldest := now.Add(-keep).UTC().Format(time.DateOnly)
	if i := len(days) - 1; today != "" && i >= 0 {
		if days[i] == today {
			i--
		}
		if i >= 0 { // the newest day but today
			oldest = min(oldest, before(days[i]))
		}
	}
	for i := 1; i < len(days); i++ {
		after := dayStart(days[i])
		if after.Sub(dayStart(days[i-1])) > keep && dayStart(days[len(days)-1]).Sub(after) < settle {
			oldest = min(oldest, before(days[i-1]))
		}
	}
	return oldest
}

// compress writes path to path.gz and removes path. A .gz may be there
// already: compressed before, but the original couldn't be deleted (open
// elsewhere, on Windows), and maybe written to after.
func (r *Recorder) compress(path string) error {
	gz := path + ".gz"
	both := false
	if _, err := os.Stat(gz); err == nil {
		plain, err := os.Stat(path)
		if err != nil {
			return err
		}
		old, err := unzippedSize(gz)
		if err != nil {
			return err
		}
		switch {
		case old >= plain.Size() && sameAt(gz, old-plain.Size(), path, plain.Size()):
			return os.Remove(path) // it's all in there
		case old <= plain.Size() && sameAt(gz, 0, path, old):
			// Written to after: the original has it all.
		default:
			both = true // keep both, in order
		}
	}
	tmp := gz + ".tmp"
	if err := r.create(tmp); err != nil {
		return err
	}
	err := writeGz(tmp, gz, path, both)
	if err == nil {
		err = os.Rename(tmp, gz)
	}
	if err != nil {
		os.Remove(tmp)
		return err
	}
	return os.Remove(path)
}

// writeGz compresses path into tmp, after what gz holds if both.
func writeGz(tmp, gz, path string, both bool) error {
	f, err := os.OpenFile(tmp, os.O_WRONLY|os.O_TRUNC, 0)
	if err != nil {
		return err
	}
	defer f.Close()
	w := gzip.NewWriter(f)
	if both {
		if err := copyFile(w, gz); err != nil {
			return err
		}
	}
	if err := copyFile(w, path); err != nil {
		return err
	}
	if err := w.Close(); err != nil {
		return err
	}
	// On disk before the rename: a power cut mustn't leave an empty .gz
	// in place of the original.
	if err := f.Sync(); err != nil {
		return err
	}
	return f.Close()
}

func copyFile(w io.Writer, path string) error {
	rc, err := open(path)
	if err != nil {
		return err
	}
	defer rc.Close()
	_, err = io.Copy(w, rc)
	return err
}

func unzippedSize(path string) (int64, error) {
	rc, err := open(path)
	if err != nil {
		return 0, err
	}
	defer rc.Close()
	return io.Copy(io.Discard, rc)
}

// sameAt: the n bytes of a (unzipped) from offset are b's first n.
func sameAt(a string, offset int64, b string, n int64) bool {
	ra, err := open(a)
	if err != nil {
		return false
	}
	defer ra.Close()
	rb, err := open(b)
	if err != nil {
		return false
	}
	defer rb.Close()
	if _, err := io.CopyN(io.Discard, ra, offset); err != nil {
		return false
	}
	bufA, bufB := make([]byte, 32<<10), make([]byte, 32<<10)
	for n > 0 {
		k := min(n, int64(len(bufA)))
		if _, err := io.ReadFull(ra, bufA[:k]); err != nil {
			return false
		}
		if _, err := io.ReadFull(rb, bufB[:k]); err != nil {
			return false
		}
		if !bytes.Equal(bufA[:k], bufB[:k]) {
			return false
		}
		n -= k
	}
	return true
}

// job is lines to write, or a request to say when all before it are.
type job struct {
	lines  []Line
	synced chan struct{}
}

// Sync waits until everything added so far is written: for those who add
// faster than once a second.
func (r *Recorder) Sync() {
	ch := make(chan struct{})
	r.queue <- job{synced: ch}
	<-ch
}

// Close writes what is queued and ends the file. It waits for the disk up to
// closeWait; a stuck one keeps the rest. Add must not be called after.
func (r *Recorder) Close() error {
	close(r.queue)
	select {
	case <-r.done:
		return nil
	case <-time.After(closeWait):
		return errors.New("recording: the disk didn't finish in time")
	}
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
	l.Reading = l.Reading.Sanitize() // again: agents' readings are anyone's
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

// kinds: the kinds of evidence, with their details (fixed strings, but for
// assertions).
func kinds(ev []sense.Evidence) []string {
	var out []string
	for _, e := range ev {
		out = append(out, e.Kind+" "+e.Detail)
	}
	slices.Sort(out)
	return slices.Compact(out)
}

// sameTime: within a second. Some are worked out from process start times
// and move by milliseconds from one reading to the next.
func sameTime(a, b *time.Time) bool {
	return a == nil && b == nil || a != nil && b != nil && a.Sub(*b).Abs() < time.Second
}

// Read calls fn for every line in dir, oldest file first. Damaged lines and
// files are skipped: the error, if any, lists the files, after all the rest
// was read. An error from fn ends the reading.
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
	var damaged []error
	for _, d := range days {
		names := byDay[d]
		sort.Sort(sort.Reverse(sort.StringSlice(names))) // .jsonl.gz before .jsonl
		for _, n := range names {
			b, err := readFile(filepath.Join(dir, n))
			if err != nil {
				damaged = append(damaged, fmt.Errorf("%s: %w", n, err))
				continue
			}
			bad, err := eachLine(b, fn)
			if err != nil {
				return err
			}
			if bad > 0 {
				damaged = append(damaged, fmt.Errorf("%s: %d damaged lines skipped", n, bad))
			}
		}
	}
	return errors.Join(damaged...)
}

// maxLine: a longer line is damage, not a recording.
const maxLine = 1 << 20

// eachLine calls fn for each line of b that parses; bad counts the rest.
func eachLine(b []byte, fn func(Line) error) (bad int, err error) {
	for len(b) > 0 {
		var raw []byte
		raw, b, _ = bytes.Cut(b, []byte{'\n'})
		if len(bytes.TrimSpace(raw)) == 0 {
			continue
		}
		var l Line
		if len(raw) > maxLine || json.Unmarshal(raw, &l) != nil {
			bad++
			continue
		}
		if err := fn(l); err != nil {
			return bad, err
		}
	}
	return bad, nil
}

func readFile(path string) ([]byte, error) {
	rc, err := open(path)
	if err != nil {
		return nil, err
	}
	defer rc.Close()
	return io.ReadAll(rc)
}

// open opens a day file, unzipping a .gz.
func open(path string) (io.ReadCloser, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	if !strings.HasSuffix(path, ".gz") {
		return f, nil
	}
	z, err := gzip.NewReader(f)
	if err != nil {
		f.Close()
		return nil, err
	}
	return gzReader{z, f}, nil
}

type gzReader struct {
	*gzip.Reader
	f *os.File
}

func (g gzReader) Close() error {
	g.Reader.Close()
	return g.f.Close()
}
