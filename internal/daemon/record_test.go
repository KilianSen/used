package daemon

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/KilianSen/used/internal/osession"
	"github.com/KilianSen/used/internal/presence"
	"github.com/KilianSen/used/internal/record"
	"github.com/KilianSen/used/internal/sense"
)

// Every source of a tick is recorded: the probe and each agent's session,
// with the decision its state machine made.
func TestRecordTick(t *testing.T) {
	d := systemDaemon(t, false)
	e, now := newTestEngine(t)
	d.engine, d.reg = e, e.reg
	dir := t.TempDir()
	rec, err := record.Open(dir, 24*time.Hour, func(p string) error { return os.WriteFile(p, nil, 0o600) }, nil)
	if err != nil {
		t.Fatal(err)
	}
	d.rec = rec
	tick := func() { *now = now.Add(time.Second); d.recordTick(e.Tick()) }

	tick()
	gen, _ := e.AgentConnect(osession.Info{ID: "1", User: "u"})
	*now = now.Add(time.Second)
	e.AgentReading("1", gen, sense.Reading{Idle: 0, Source: sense.SourceHID,
		Evidence: []sense.Evidence{{Kind: sense.KindAudio, PID: 7}}})
	tick()
	rec.Close()

	var got []record.Line
	if err := record.Read(dir, func(l record.Line) error { got = append(got, l); return nil }); err != nil {
		t.Fatal(err)
	}
	if len(got) != 3 {
		t.Fatalf("got %d lines: %+v", len(got), got)
	}
	agent := got[2]
	if agent.Session != "1" || agent.UserHash != "h:u" || agent.Why != record.First || agent.State != presence.Active ||
		agent.Machine != presence.Active || len(agent.Reading.Evidence) != 1 || agent.Reading.Evidence[0].PID != 0 {
		t.Errorf("agent line %+v", agent)
	}
	if got[0].Session != "" || got[0].State != presence.Unused {
		t.Errorf("probe line %+v", got[0])
	}
}

// Someone's own agent can't put free text or made-up kinds into presence,
// memory or the recordings.
func TestAgentReadingSanitized(t *testing.T) {
	e, now := newTestEngine(t)
	gen, _ := e.AgentConnect(osession.Info{ID: "1", User: "u"})
	*now = now.Add(time.Second)
	e.AgentReading("1", gen, sense.Reading{Source: "lies", Display: strings.Repeat("x", 1000),
		Evidence: []sense.Evidence{{Kind: "x"}, {Kind: sense.KindCamera, Detail: strings.Repeat("y", 1000)}}})
	r := e.agents["1"].last
	if r.Source != sense.SourceNone || r.Display != "" || len(r.Evidence) != 1 || r.Evidence[0] != (sense.Evidence{Kind: sense.KindCamera}) {
		t.Errorf("stored %+v", r)
	}
}

// With recording off, old recordings are still deleted after keep.
func TestTidyRecordings(t *testing.T) {
	t.Setenv("USED_SYSTEM_DIR", t.TempDir())
	d := systemDaemon(t, false)
	d.tidyRecordings(time.Now()) // no dir: nothing to do
	dir, _ := RecordDir(true)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	// Recording was turned off a little less than keep ago.
	old := time.Now().Add(-d.cfg.Record.Keep - 48*time.Hour).UTC().Format(time.DateOnly)
	recent := time.Now().Add(-d.cfg.Record.Keep + 48*time.Hour).UTC().Format(time.DateOnly)
	for _, n := range []string{old + ".jsonl.gz", recent + ".jsonl"} {
		if err := os.WriteFile(filepath.Join(dir, n), nil, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	d.tidyRecordings(time.Now())
	if _, err := os.Stat(filepath.Join(dir, old+".jsonl.gz")); err == nil {
		t.Error("an old recording was kept")
	}
	if _, err := os.Stat(filepath.Join(dir, recent+".jsonl")); err != nil {
		t.Error(err)
	}
}
