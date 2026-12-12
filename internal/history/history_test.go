package history

import (
	"bytes"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/KilianSen/used/internal/presence"
)

var t0 = time.Date(2026, 12, 12, 6, 0, 0, 0, time.UTC)

func at(min float64) time.Time { return t0.Add(time.Duration(min * float64(time.Minute))) }

// wolNight: woken at 06:00, job runs, someone uses it 06:30–06:40, then idle.
func wolNight() *Log {
	l := New(0)
	l.Record(Transition{At: at(0), To: presence.Unused, Reasons: []string{"no_input_since_unused"}})
	l.Record(Transition{At: at(30), From: presence.Unused, To: presence.Active, Reasons: []string{"input"}})
	l.Record(Transition{At: at(35), From: presence.Active, To: presence.Present, Reasons: []string{"recent_input"}})
	l.Record(Transition{At: at(40), From: presence.Present, To: presence.Unused, Reasons: []string{"locked"}})
	return l
}

func TestQuery(t *testing.T) {
	l := wolNight()

	r := l.Query(time.Time{}, at(60))
	if !r.Complete || !r.Used || r.UsedSeconds != 600 || !r.Since.Equal(at(0)) {
		t.Fatalf("whole log: %+v", r)
	}
	if !r.FirstUsedAt.Equal(at(30)) || !r.LastUsedAt.Equal(at(40)) || len(r.Transitions) != 4 {
		t.Fatalf("whole log: first %v last %v, %d transitions", r.FirstUsedAt, r.LastUsedAt, len(r.Transitions))
	}

	if r := l.Query(at(45), at(60)); r.Used || !r.Complete || r.StateAtSince != presence.Unused || len(r.Transitions) != 0 {
		t.Fatalf("after use: %+v", r)
	}
	if r := l.Query(at(10), at(25)); r.Used || r.FirstUsedAt != nil || r.LastUsedAt != nil {
		t.Fatalf("before use: %+v", r)
	}

	// Window starting mid-use counts from its start.
	r = l.Query(at(33), at(60))
	if !r.Used || r.StateAtSince != presence.Active || r.UsedSeconds != 420 || !r.FirstUsedAt.Equal(at(33)) {
		t.Fatalf("mid-use: %+v", r)
	}

	// Window ending mid-use: last used is the end of the window.
	r = l.Query(at(0), at(32))
	if !r.Used || !r.LastUsedAt.Equal(at(32)) || r.UsedSeconds != 120 {
		t.Fatalf("still in use: %+v", r)
	}
}

func TestIncomplete(t *testing.T) {
	l := wolNight()
	r := l.Query(at(-60), at(20))
	if r.Complete || r.Used || r.StateAtSince != "" || !r.CoveredFrom.Equal(at(0)) {
		t.Fatalf("before daemon start: %+v", r)
	}
	if r := l.Query(at(-60), at(60)); r.Complete || !r.Used {
		t.Fatalf("use inside the covered part still counts: %+v", r)
	}
	if r := New(0).Query(time.Time{}, at(0)); r.Complete || r.CoveredFrom != nil || r.Used {
		t.Fatalf("empty log: %+v", r)
	}
}

func TestBounded(t *testing.T) {
	l := New(2)
	l.Record(Transition{At: at(0), To: presence.Unused})
	l.Record(Transition{At: at(1), From: presence.Unused, To: presence.Active})
	l.Record(Transition{At: at(2), From: presence.Active, To: presence.Unused})
	r := l.Query(at(0), at(3))
	if r.Complete || !r.CoveredFrom.Equal(at(1)) || r.UsedSeconds != 60 {
		t.Fatalf("dropped oldest: %+v", r)
	}
}

func TestParseSince(t *testing.T) {
	now := at(120)
	for in, want := range map[string]time.Time{
		"":                     {},
		"90m":                  at(30),
		"2026-12-12T06:10:00Z": at(10),
	} {
		got, err := ParseSince(in, now)
		if err != nil || !got.Equal(want) {
			t.Errorf("ParseSince(%q) = %v, %v; want %v", in, got, err, want)
		}
	}
	for _, in := range []string{"-1h", "yesterday"} {
		if _, err := ParseSince(in, now); err == nil {
			t.Errorf("ParseSince(%q): want error", in)
		}
	}
}

func TestFutureSinceIsUnknown(t *testing.T) {
	l := wolNight()
	r := l.Query(at(70), at(60)) // since is after now
	if r.Complete || r.Used {
		t.Fatalf("future since must not read as complete+unused: %+v", r)
	}
}

func TestRecordClockStepBack(t *testing.T) {
	l := New(0)
	l.Record(Transition{At: at(10), To: presence.Unused})
	l.Record(Transition{At: at(5), From: presence.Unused, To: presence.Active}) // clock stepped back
	r := l.Query(at(0), at(20))
	if !r.Used || !r.FirstUsedAt.Equal(at(10)) || r.UsedSeconds != 600 {
		t.Fatalf("out-of-order transition: %+v", r)
	}
}

func writeFile(path string, data []byte) error { return os.WriteFile(path, data, 0o644) }

func TestPersistAcrossRestarts(t *testing.T) {
	path := filepath.Join(t.TempDir(), "history.jsonl")
	l, err := Open(path, 0, at(0), writeFile)
	if err != nil {
		t.Fatal(err)
	}
	l.Record(Transition{At: at(0), To: presence.Unused})
	l.Record(Transition{At: at(30), From: presence.Unused, To: presence.Active})
	l.Record(Transition{At: at(35), From: presence.Active, To: presence.Unused})
	l.Alive(at(40))
	l.Close()

	// `used update`: back after a few seconds. Bridged, still complete.
	l, err = Open(path, 0, at(40.1), writeFile)
	if err != nil {
		t.Fatal(err)
	}
	l.Record(Transition{At: at(40.1), To: presence.Unused})
	if r := l.Query(at(0), at(50)); !r.Complete || !r.Used || r.UsedSeconds != 300 {
		t.Fatalf("after a short restart: %+v", r)
	}
	l.Alive(at(50))
	l.Close()

	// Stopped for an hour (crash, stopped service): that hour is unknown.
	l, err = Open(path, 0, at(110), writeFile)
	if err != nil {
		t.Fatal(err)
	}
	l.Record(Transition{At: at(110), To: presence.Unused})
	if r := l.Query(at(45), at(120)); r.Complete {
		t.Fatalf("window over the absence must be incomplete: %+v", r)
	}
	if r := l.Query(at(111), at(120)); !r.Complete || r.Used {
		t.Fatalf("window after restart: %+v", r)
	}
	l.Close()
}

func TestPersistCompacts(t *testing.T) {
	path := filepath.Join(t.TempDir(), "history.jsonl")
	l, err := Open(path, 3, at(0), writeFile)
	if err != nil {
		t.Fatal(err)
	}
	for i := range 20 {
		l.Record(Transition{At: at(float64(i)), To: presence.Unused})
	}
	l.Close()
	b, _ := os.ReadFile(path)
	if n := bytes.Count(b, []byte("\n")); n > 7 {
		t.Fatalf("file not compacted: %d lines", n)
	}
	l, _ = Open(path, 3, at(19.5), writeFile)
	defer l.Close()
	if r := l.Query(time.Time{}, at(20)); !r.CoveredFrom.Equal(at(17)) {
		t.Fatalf("kept the wrong transitions: covered from %v", r.CoveredFrom)
	}
}
