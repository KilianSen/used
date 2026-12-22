package record

import (
	"os"
	"path/filepath"
	"runtime"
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
	r, err := Open(dir, 30*24*time.Hour, create)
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
	r, err := Open(dir, 30*24*time.Hour, create)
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
	r, _ := Open(dir, 30*24*time.Hour, create)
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
	r, err := Open(dir, 24*time.Hour, create)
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
	r, _ := Open(dir, 24*time.Hour, create)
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
