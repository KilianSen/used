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

// quietNight is wolNight before anyone comes by.
func quietNight() *Log {
	l := New(0)
	l.Record(Transition{At: at(0), To: presence.Unused, Reasons: []string{"no_input_since_unused"}})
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
	if r := quietNight().Query(at(10), at(25)); !r.Complete || r.Used || r.FirstUsedAt != nil || r.LastUsedAt != nil {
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
	r := quietNight().Query(at(-60), at(20))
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

// open is Open without knowing when the machine booted.
func open(path string, max int, now time.Time) (*Log, error) {
	return Open(Options{Path: path, Max: max, Now: now, Write: writeFile})
}

func writeFile(path string, data []byte) error { return os.WriteFile(path, data, 0o644) }

func TestPersistAcrossRestarts(t *testing.T) {
	path := filepath.Join(t.TempDir(), "history.jsonl")
	l, err := open(path, 0, at(0))
	if err != nil {
		t.Fatal(err)
	}
	l.Record(Transition{At: at(0), To: presence.Unused})
	l.Record(Transition{At: at(30), From: presence.Unused, To: presence.Active})
	l.Record(Transition{At: at(35), From: presence.Active, To: presence.Unused})
	l.Alive(at(40))
	l.Close()

	// `used update`: back after a few seconds. Bridged, still complete.
	l, err = open(path, 0, at(40.1))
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
	l, err = open(path, 0, at(110))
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
	l, err := open(path, 3, at(0))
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
	l, _ = open(path, 3, at(19.5))
	defer l.Close()
	if r := l.Query(time.Time{}, at(20)); !r.CoveredFrom.Equal(at(17)) {
		t.Fatalf("kept the wrong transitions: covered from %v", r.CoveredFrom)
	}
}

// A machine off from 06:10 and booted at 08:00 (by Wake-on-LAN), with the
// daemon back 30 s later.
func TestPoweredOff(t *testing.T) {
	down := func(time.Time) bool { return true }
	for _, c := range []struct {
		name   string
		end    func(*Log)
		opts   Options
		want   presence.State // at 07:59, when the wake packet was sent
		unused bool           // nobody used it since then, for certain
	}{
		{"shutdown", func(l *Log) { l.Stopped(at(10), true) }, Options{}, Off, true},
		{"power loss, service", func(l *Log) { l.Alive(at(10)) }, Options{CrashIsOff: true}, Off, true},
		{"power loss, per user", func(l *Log) { l.Alive(at(10)) }, Options{}, "", false},
		{"daemon stopped before", func(l *Log) { l.Stopped(at(10), false) }, Options{CrashIsOff: true}, "", false},
		{"stopped, but the OS logged a shutdown", func(l *Log) { l.Stopped(at(10), false) }, Options{WentDownAt: down}, Off, true},
		{"v0.4.1", func(l *Log) {
			_ = writeFile(l.alive, []byte(at(10).Format(time.RFC3339Nano)+"\n"))
		}, Options{CrashIsOff: true}, "", false},
		{"daemon late after boot", func(l *Log) { l.Stopped(at(10), true) }, Options{Boot: at(100)}, "", false},
	} {
		t.Run(c.name, func(t *testing.T) {
			path := filepath.Join(t.TempDir(), "history.jsonl")
			l, err := open(path, 0, at(0))
			if err != nil {
				t.Fatal(err)
			}
			l.Record(Transition{At: at(0), To: presence.Active})
			c.end(l)
			l.Close()

			c.opts.Path, c.opts.Now, c.opts.Write = path, at(120.5), writeFile
			if c.opts.Boot.IsZero() {
				c.opts.Boot = at(120)
			}
			if l, err = Open(c.opts); err != nil {
				t.Fatal(err)
			}
			defer l.Close()
			l.Record(Transition{At: at(120.5), To: presence.Unused})
			since := at(119)
			if c.opts.Boot.Equal(at(100)) {
				since = at(99)
			}
			r := l.Query(since, at(130))
			if r.StateAtSince != c.want && c.unused || r.Used || r.Complete != c.unused {
				t.Fatalf("%+v", r)
			}
		})
	}
}

// A start that fails before the daemon runs doesn't count as watching.
func TestFailedStartIsNotRunning(t *testing.T) {
	path := filepath.Join(t.TempDir(), "history.jsonl")
	l, _ := open(path, 0, at(0))
	l.Record(Transition{At: at(0), To: presence.Unused})
	l.Alive(at(5))
	l.Close()
	l, _ = open(path, 0, at(6)) // never calls Alive
	l.Close()
	l, err := Open(Options{Path: path, Now: at(120.5), Boot: at(120), Write: writeFile, CrashIsOff: true})
	if err != nil {
		t.Fatal(err)
	}
	defer l.Close()
	if r := l.Query(at(60), at(121)); r.Complete {
		t.Fatalf("unwatched time read as off: %+v", r)
	}
}

func TestSlept(t *testing.T) {
	path := filepath.Join(t.TempDir(), "history.jsonl")
	l, _ := open(path, 0, at(0))
	l.Record(Transition{At: at(0), To: presence.Active})
	l.Slept(at(10), at(100), presence.Active)
	if r := l.Query(at(50), at(110)); r.Used || !r.Complete || r.StateAtSince != Asleep {
		t.Fatalf("asleep: %+v", r)
	}
	if r := l.Query(at(0), at(110)); r.UsedSeconds != 600 {
		t.Fatalf("sleep counted as use: %+v", r)
	}
	l.AmendSleep(at(10), Off, "powered_off")
	l.Close()
	l, _ = open(path, 0, at(100)) // the correction is on disk
	defer l.Close()
	if r := l.Query(at(50), at(110)); r.Used || !r.Complete || r.StateAtSince != Off || r.Transitions[0].From != Off {
		t.Fatalf("amended: %+v", r)
	}
}

// The clock ran an hour ahead at boot and was corrected: what was recorded
// meanwhile lies in the future, or was moved there.
func TestClockSetBackHidesNothing(t *testing.T) {
	l := New(0)
	l.Record(Transition{At: at(0), To: Off})
	l.Record(Transition{At: at(120), From: Off, To: presence.Unused})
	if r := l.Query(at(59), at(65)); r.Complete || r.Used {
		t.Fatalf("clock set back: %+v", r)
	}
	l.Record(Transition{At: at(65), From: presence.Unused, To: presence.Active})
	l.Record(Transition{At: at(80), From: presence.Active, To: presence.Unused})
	for _, now := range []float64{90, 130} { // before and after the clock catches up
		if r := l.Query(at(59), at(now)); !r.Used || r.FirstUsedAt == nil || r.LastUsedAt == nil {
			t.Fatalf("use hidden at %v: %+v", now, r)
		}
	}
}

func TestCrashWhileMachineRanOn(t *testing.T) {
	path := filepath.Join(t.TempDir(), "history.jsonl")
	l, _ := open(path, 0, at(0))
	l.Record(Transition{At: at(0), To: presence.Unused})
	l.Alive(at(5))
	l.Close()
	l, err := Open(Options{Path: path, Now: at(120.5), Boot: at(120), Write: writeFile, CrashIsOff: true,
		RanAfter: func(last, boot time.Time) bool { return last.Equal(at(5)) && boot.Equal(at(120)) }})
	if err != nil {
		t.Fatal(err)
	}
	defer l.Close()
	if r := l.Query(at(60), at(121)); r.Complete {
		t.Fatalf("read as off: %+v", r)
	}
}

// Notes are no change of state: the state goes on past them.
func TestNotesDontEndState(t *testing.T) {
	l := quietNight()
	l.Ignored(at(10))
	l.Record(Transition{At: at(20), From: presence.Unused, To: presence.Unused, Reasons: []string{"override:release"}})
	l.Record(Transition{At: at(30), From: presence.Unused, To: presence.Active, Reasons: []string{"input"}})
	if r := l.Query(at(5), at(60)); r.StateAtSince != presence.Unused || !r.StateUntil.Equal(at(30)) {
		t.Errorf("unused until %s, want %s", r.StateUntil, at(30))
	}
}

// A tool reads what the daemon keeps without opening the log for writing.
func TestReadFile(t *testing.T) {
	path := filepath.Join(t.TempDir(), "history.jsonl")
	l, err := open(path, 0, at(0))
	if err != nil {
		t.Fatal(err)
	}
	l.Record(Transition{At: at(0), To: presence.Unused})
	l.Slept(at(10), at(70), presence.Unused)
	l.Close()
	if err := os.WriteFile(path, append(must(os.ReadFile(path)), "damaged\n"...), 0o644); err != nil {
		t.Fatal(err)
	}
	ts, err := ReadFile(path)
	if err != nil || len(ts) != 3 || ts[1].To != Asleep || !ts[2].At.Equal(at(70)) {
		t.Fatalf("%+v %v", ts, err)
	}
	if got := l.Transitions(); len(got) != 3 || !got[1].At.Equal(at(10)) {
		t.Fatalf("%+v", got)
	}
	if _, err := ReadFile(path + ".none"); !os.IsNotExist(err) {
		t.Errorf("missing file: %v", err)
	}
}

func must(b []byte, err error) []byte {
	if err != nil {
		panic(err)
	}
	return b
}
