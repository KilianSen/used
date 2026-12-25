package record

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/KilianSen/used/internal/presence"
	"github.com/KilianSen/used/internal/sense"
)

func create(path string) error { return os.WriteFile(path, nil, 0o600) }

var start = time.Date(2026, 3, 1, 23, 58, 0, 0, time.UTC)

func line(at time.Time, idle time.Duration, st presence.State) Line {
	return Line{At: at, State: st, Machine: st, Reasons: []string{"x"},
		Reading: sense.Reading{At: at, Idle: idle, Source: sense.SourceHID,
			Evidence: []sense.Evidence{{Kind: sense.KindAudio, PID: 42}}}}
}

func readAll(t *testing.T, dir string) []Line {
	t.Helper()
	var out []Line
	if err := Read(dir, func(l Line) error { out = append(out, l); return nil }); err != nil {
		t.Fatal(err)
	}
	return out
}

func TestWhatIsWritten(t *testing.T) {
	dir := t.TempDir()
	r, err := Open(dir, 30*24*time.Hour, create, nil)
	if err != nil {
		t.Fatal(err)
	}
	add := func(l ...Line) {
		t.Helper()
		if err := r.Add(l); err != nil {
			t.Fatal(err)
		}
	}
	// One second at a time: first line, then nothing new for a minute.
	for s := range 125 {
		at := start.Add(time.Duration(s) * time.Second)
		add(line(at, time.Duration(s)*time.Second, presence.Present))
	}
	at := start.Add(125 * time.Second)
	add(line(at, 0, presence.Active)) // input after a gap
	locked := line(at.Add(time.Second), time.Second, presence.Active)
	locked.Reading.Locked = true
	add(locked)                                                      // a change
	add(line(at.Add(2*time.Second), 2*time.Second, presence.Active)) // and back
	other := line(at.Add(3*time.Second), time.Hour, presence.Unused)
	other.Session = "2"
	add(other)                                                       // another source; the first is gone
	add(line(at.Add(4*time.Second), 4*time.Second, presence.Active)) // so it's first again
	r.Close()

	got := readAll(t, dir)
	want := []string{First, Minute, Minute, Input, Change, Change, First, First}
	if len(got) != len(want) {
		t.Fatalf("got %d lines, want %d: %+v", len(got), len(want), got)
	}
	for i, l := range got {
		if l.Why != want[i] {
			t.Errorf("line %d: %s, want %s", i, l.Why, want[i])
		}
		if len(l.Reading.Evidence) != 1 || l.Reading.Evidence[0].PID != 0 {
			t.Errorf("line %d: evidence %+v, want it without a PID", i, l.Reading.Evidence)
		}
	}
	// The minute passed in the first file, the rest is in the next day's.
	if _, err := os.Stat(filepath.Join(dir, "2026-03-01.jsonl.gz")); err != nil {
		t.Error("the past day wasn't compressed:", err)
	}
	if _, err := os.Stat(filepath.Join(dir, "2026-03-02.jsonl")); err != nil {
		t.Error(err)
	}
}

func TestKeep(t *testing.T) {
	dir := t.TempDir()
	for _, n := range []string{"2026-01-01.jsonl.gz", "2026-02-20.jsonl", "notes.txt"} {
		if err := os.WriteFile(filepath.Join(dir, n), []byte("{}\n"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	r, err := Open(dir, 30*24*time.Hour, create, nil)
	if err != nil {
		t.Fatal(err)
	}
	if err := r.Add([]Line{line(start, 0, presence.Active)}); err != nil {
		t.Fatal(err)
	}
	r.Close()
	entries, _ := os.ReadDir(dir)
	var names []string
	for _, e := range entries {
		names = append(names, e.Name())
	}
	want := []string{"2026-02-20.jsonl.gz", "2026-03-01.jsonl", "notes.txt"}
	if len(names) != len(want) || names[0] != want[0] || names[1] != want[1] || names[2] != want[2] {
		t.Errorf("files %v, want %v", names, want)
	}
}

// A clock set back keeps writing to the day it's at.
func TestClockBack(t *testing.T) {
	dir := t.TempDir()
	r, _ := Open(dir, 30*24*time.Hour, create, nil)
	_ = r.Add([]Line{line(start.Add(5*time.Minute), 0, presence.Active)})
	_ = r.Add([]Line{line(start, time.Second, presence.Unused)})
	r.Close()
	if got := readAll(t, dir); len(got) != 2 {
		t.Errorf("got %d lines", len(got))
	}
	if _, err := os.Stat(filepath.Join(dir, "2026-03-01.jsonl")); err == nil {
		t.Error("wrote to the earlier day")
	}
}

func TestPrivate(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("modes don't apply")
	}
	dir := filepath.Join(t.TempDir(), "record")
	r, err := Open(dir, 24*time.Hour, create, nil)
	if err != nil {
		t.Fatal(err)
	}
	_ = r.Add([]Line{line(start, 0, presence.Active)})
	r.Close()
	for _, p := range []string{dir, filepath.Join(dir, "2026-03-01.jsonl")} {
		st, err := os.Stat(p)
		if err != nil {
			t.Fatal(err)
		}
		if st.Mode().Perm()&0o077 != 0 {
			t.Errorf("%s: mode %s", p, st.Mode())
		}
	}
}

// Times worked out anew on each reading jitter by milliseconds: no change.
func TestJitterIsNoChange(t *testing.T) {
	dir := t.TempDir()
	r, _ := Open(dir, 24*time.Hour, create, nil)
	shell := start.Add(-time.Hour)
	for s := range 30 {
		l := line(start.Add(time.Duration(s)*time.Second), time.Hour, presence.Unused)
		at := shell.Add(time.Duration(s) * time.Millisecond)
		l.Reading.Shell = &at
		_ = r.Add([]Line{l})
	}
	l := line(start.Add(30*time.Second), time.Hour, presence.Unused)
	later := shell.Add(time.Minute) // a new shell
	l.Reading.Shell = &later
	_ = r.Add([]Line{l})
	r.Close()
	if got := readAll(t, dir); len(got) != 2 || got[1].Why != Change {
		t.Errorf("got %d lines: %+v", len(got), got)
	}
}

func names(t *testing.T, dir string) []string {
	t.Helper()
	entries, _ := os.ReadDir(dir)
	var out []string
	for _, e := range entries {
		out = append(out, e.Name())
	}
	return out
}

// An old file that can't be tidied up is reported; recording goes on.
func TestTidyFailureKeepsRecording(t *testing.T) {
	dir := t.TempDir()
	if err := os.Mkdir(filepath.Join(dir, "2026-02-25.jsonl"), 0o700); err != nil { // can't be read as a file
		t.Fatal(err)
	}
	var warned []error
	r, _ := Open(dir, 30*24*time.Hour, create, func(err error) { warned = append(warned, err) })
	for s := range 3 {
		_ = r.Add([]Line{line(start.Add(time.Duration(s)*time.Minute), 0, presence.Active)})
	}
	r.Close()
	var got []Line
	err := Read(dir, func(l Line) error { got = append(got, l); return nil })
	if len(got) != 3 || err == nil {
		t.Errorf("got %d lines and %v, want 3 and the directory reported", len(got), err)
	}
	if len(warned) == 0 {
		t.Error("the failure wasn't reported")
	}
}

// Compressed, but the original couldn't be deleted: no line twice.
func TestCompressedBefore(t *testing.T) {
	dir := t.TempDir()
	r, _ := Open(dir, 30*24*time.Hour, create, nil)
	_ = r.Add([]Line{line(start, 0, presence.Active)})
	_ = r.Add([]Line{line(start.Add(5*time.Minute), 0, presence.Active)}) // the next day: compresses the first
	r.Close()
	gz := filepath.Join(dir, "2026-03-01.jsonl.gz")
	b, err := readFile(gz)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "2026-03-01.jsonl"), b, 0o600); err != nil { // as if the delete had failed
		t.Fatal(err)
	}
	r, _ = Open(dir, 30*24*time.Hour, create, nil)
	_ = r.Add([]Line{line(start.Add(10*time.Minute), 0, presence.Active)})
	r.Close()
	if got := readAll(t, dir); len(got) != 3 {
		t.Errorf("got %d lines, want 3", len(got))
	}
	if n := names(t, dir); len(n) != 2 {
		t.Errorf("files %v", n)
	}
}

// A clock that jumps years ahead deletes nothing.
func TestClockJumpsAhead(t *testing.T) {
	dir := t.TempDir()
	r, _ := Open(dir, 30*24*time.Hour, create, nil)
	_ = r.Add([]Line{line(start, 0, presence.Active)})
	_ = r.Add([]Line{line(start.AddDate(5, 0, 0), 0, presence.Active)})
	_ = r.Add([]Line{line(start.Add(time.Hour), 0, presence.Active)}) // put right: back to the right day
	r.Close()
	if got := readAll(t, dir); len(got) != 3 {
		t.Errorf("got %d lines, want 3: %v", len(got), names(t, dir))
	}
	if _, err := os.Stat(filepath.Join(dir, "2026-03-02.jsonl")); err != nil {
		t.Error("didn't go back to the right day:", err)
	}
}

// Real days, then a clock far ahead across its midnight: the real days stay
// until the wrong clock has recorded a week.
func TestClockJumpsAheadAcrossMidnight(t *testing.T) {
	dir := t.TempDir()
	r, _ := Open(dir, 30*24*time.Hour, create, nil)
	for d := range 5 {
		_ = r.Add([]Line{line(start.AddDate(0, 0, d), 0, presence.Active)})
	}
	ahead := time.Date(2027, 6, 1, 23, 59, 0, 0, time.UTC)
	_ = r.Add([]Line{line(ahead, 0, presence.Active)})
	_ = r.Add([]Line{line(ahead.Add(2*time.Minute), 0, presence.Active)})
	r.Sync()
	if got := readAll(t, dir); len(got) != 7 {
		t.Fatalf("got %d lines, want 7: %v", len(got), names(t, dir))
	}
	for d := 2; d <= 8; d++ { // a week of recordings after the gap
		_ = r.Add([]Line{line(ahead.AddDate(0, 0, d), 0, presence.Active)})
	}
	r.Close()
	for _, n := range names(t, dir) {
		if n < "2027" {
			t.Errorf("%s kept after a week", n)
		}
	}
}

// Tidy deletes old days without a recorder; a missing dir is nothing to do.
func TestTidy(t *testing.T) {
	if err := Tidy(filepath.Join(t.TempDir(), "none"), 30*24*time.Hour, start); err != nil {
		t.Error(err)
	}
	dir := t.TempDir()
	for _, n := range []string{"2026-01-01.jsonl.gz", "2026-02-20.jsonl", "2026-03-01.jsonl", "notes.txt"} {
		if err := os.WriteFile(filepath.Join(dir, n), []byte("{}\n"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	// Recording was turned off on March 1st.
	if err := Tidy(dir, 30*24*time.Hour, start.AddDate(0, 0, 25)); err != nil {
		t.Fatal(err)
	}
	if n := names(t, dir); len(n) != 2 || n[0] != "2026-03-01.jsonl" || n[1] != "notes.txt" {
		t.Errorf("files %v", n)
	}
	if err := Tidy(dir, 30*24*time.Hour, start.AddDate(0, 0, 31)); err != nil {
		t.Fatal(err)
	}
	if n := names(t, dir); len(n) != 1 {
		t.Errorf("files %v", n)
	}
}

// Recorded days, a gap longer than keep, then a few days under a wrong
// clock: Tidy keeps the days before the gap.
func TestTidyGap(t *testing.T) {
	dir := t.TempDir()
	for _, n := range []string{"2026-03-01.jsonl.gz", "2027-06-01.jsonl.gz", "2027-06-02.jsonl"} {
		if err := os.WriteFile(filepath.Join(dir, n), []byte("{}\n"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	if err := Tidy(dir, 30*24*time.Hour, time.Date(2027, 6, 3, 0, 0, 0, 0, time.UTC)); err != nil {
		t.Fatal(err)
	}
	if n := names(t, dir); len(n) != 3 {
		t.Errorf("files %v", n)
	}
}

// A reading from someone's own agent: only what probes produce is recorded.
func TestOnlyWhatProbesSend(t *testing.T) {
	dir := t.TempDir()
	r, _ := Open(dir, 30*24*time.Hour, create, nil)
	l := line(start, 0, presence.Active)
	l.Reading.Evidence = []sense.Evidence{{Kind: "x", Detail: strings.Repeat("y", 1000)},
		{Kind: sense.KindCamera, PID: 3, Detail: strings.Repeat("z", 1000)}}
	l.Reading.Display = strings.Repeat("d", 1000)
	_ = r.Add([]Line{l})
	r.Close()
	got := readAll(t, dir)
	if len(got) != 1 || len(got[0].Reading.Evidence) != 1 || got[0].Reading.Evidence[0] != (sense.Evidence{Kind: sense.KindCamera}) ||
		got[0].Reading.Display != "" {
		t.Errorf("got %+v", got)
	}
}

// A day file stops growing at the budget; that is reported once.
func TestBudget(t *testing.T) {
	dir := t.TempDir()
	var warned []error
	r, _ := Open(dir, 30*24*time.Hour, create, func(err error) { warned = append(warned, err) })
	r.budget = 2000
	for s := range 100 {
		l := line(start.Add(-time.Hour+time.Duration(s)*time.Second), 0, presence.Active)
		l.Reading.Locked = s%2 == 0 // a change every time
		_ = r.Add([]Line{l})
	}
	r.Close()
	st, err := os.Stat(filepath.Join(dir, "2026-03-01.jsonl"))
	if err != nil {
		t.Fatal(err)
	}
	if st.Size() > 2000 || st.Size() < 1000 {
		t.Errorf("%d bytes", st.Size())
	}
	if len(warned) != 1 {
		t.Errorf("warned %v", warned)
	}
	// Counted from what is there already.
	r, _ = Open(dir, 30*24*time.Hour, create, nil)
	r.budget = 2000
	_ = r.Add([]Line{line(start, 0, presence.Active)})
	r.Close()
	if st2, _ := os.Stat(filepath.Join(dir, "2026-03-01.jsonl")); st2.Size() != st.Size() {
		t.Errorf("grew to %d bytes", st2.Size())
	}
}

// Compressed, the original couldn't be deleted and was written to after:
// every line once, in order.
func TestCompressedThenWritten(t *testing.T) {
	dir := t.TempDir()
	r, _ := Open(dir, 30*24*time.Hour, create, nil)
	_ = r.Add([]Line{line(start, 0, presence.Active)})
	_ = r.Add([]Line{line(start.Add(5*time.Minute), 0, presence.Active)}) // compresses the first day
	r.Close()
	b, err := readFile(filepath.Join(dir, "2026-03-01.jsonl.gz"))
	if err != nil {
		t.Fatal(err)
	}
	y, _ := json.Marshal(line(start.Add(time.Minute), 0, presence.Unused))
	if err := os.WriteFile(filepath.Join(dir, "2026-03-01.jsonl"), append(b, append(y, '\n')...), 0o600); err != nil {
		t.Fatal(err)
	}
	r, _ = Open(dir, 30*24*time.Hour, create, nil)
	_ = r.Add([]Line{line(start.Add(10*time.Minute), 0, presence.Active)})
	r.Close()
	got := readAll(t, dir)
	if len(got) != 4 || got[0].At != start || got[1].At != start.Add(time.Minute) { // and two on the next day
		t.Errorf("got %d lines: %+v", len(got), got)
	}
	// Neither contains the other: both, in order.
	z, _ := json.Marshal(line(start.Add(2*time.Minute), 0, presence.Unused))
	if err := os.WriteFile(filepath.Join(dir, "2026-03-01.jsonl"), append(z, '\n'), 0o600); err != nil {
		t.Fatal(err)
	}
	r, _ = Open(dir, 30*24*time.Hour, create, nil)
	_ = r.Add([]Line{line(start.Add(11*time.Minute), 0, presence.Active)})
	r.Close()
	if got := readAll(t, dir); len(got) != 6 || got[2].At != start.Add(2*time.Minute) {
		t.Errorf("got %d lines: %+v", len(got), got)
	}
}

// A torn last line from a crash doesn't swallow the next run's first line.
func TestTornLine(t *testing.T) {
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "2026-03-01.jsonl"), []byte(`{"at":"2026-03-01T23:5`), 0o600); err != nil {
		t.Fatal(err)
	}
	r, _ := Open(dir, 30*24*time.Hour, create, nil)
	_ = r.Add([]Line{line(start, 0, presence.Active)})
	r.Close()
	var got []Line
	err := Read(dir, func(l Line) error { got = append(got, l); return nil })
	if len(got) != 1 || err == nil {
		t.Errorf("got %d lines and %v, want 1 and the torn one reported", len(got), err)
	}
}

// Camera to microphone is a change.
func TestDetailChange(t *testing.T) {
	dir := t.TempDir()
	r, _ := Open(dir, 30*24*time.Hour, create, nil)
	for s, d := range []string{"camera", "camera", "microphone"} {
		l := line(start.Add(time.Duration(s)*time.Second), 0, presence.Active)
		l.Reading.Evidence = []sense.Evidence{{Kind: sense.KindCamera, Detail: d}}
		_ = r.Add([]Line{l})
	}
	r.Close()
	if got := readAll(t, dir); len(got) != 2 || got[1].Why != Change {
		t.Errorf("got %d lines: %+v", len(got), got)
	}
}

// Damaged files and lines are skipped; the rest is read.
func TestDamaged(t *testing.T) {
	dir := t.TempDir()
	r, _ := Open(dir, 30*24*time.Hour, create, nil)
	_ = r.Add([]Line{line(start.Add(5*time.Minute), 0, presence.Active)})
	r.Close()
	if err := os.WriteFile(filepath.Join(dir, "2026-02-27.jsonl.gz"), []byte("not gzip"), 0o600); err != nil {
		t.Fatal(err)
	}
	long := append(bytes.Repeat([]byte("x"), maxLine+10), '\n')
	ok, _ := json.Marshal(line(start, 0, presence.Active))
	if err := os.WriteFile(filepath.Join(dir, "2026-02-28.jsonl"), append(long, append(ok, '\n')...), 0o600); err != nil {
		t.Fatal(err)
	}
	var got []Line
	err := Read(dir, func(l Line) error { got = append(got, l); return nil })
	if len(got) != 2 || err == nil {
		t.Errorf("got %d lines and %v, want 2 and an error", len(got), err)
	}
}

// A stuck disk doesn't hold up Add; what didn't fit is reported.
func TestStuckDisk(t *testing.T) {
	stuck := make(chan struct{})
	slow := func(p string) error { <-stuck; return create(p) }
	r, _ := Open(t.TempDir(), 30*24*time.Hour, slow, nil)
	deadline := time.Now().Add(5 * time.Second)
	for s := range queued + 10 {
		l := line(start.Add(time.Duration(s)*time.Minute), 0, presence.Active)
		_ = r.Add([]Line{l})
		if time.Now().After(deadline) {
			t.Fatal("Add waited for the disk")
		}
	}
	close(stuck)
	reported := false
	for s := 0; s < 500 && !reported; s++ { // until the writer has caught up
		reported = r.Add([]Line{line(start.Add(time.Duration(1000+s)*time.Minute), 0, presence.Active)}) != nil
		time.Sleep(10 * time.Millisecond)
	}
	if !reported {
		t.Error("dropped lines weren't reported")
	}
	r.Close()
}
