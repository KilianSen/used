package daemon

import (
	"testing"
	"time"

	"github.com/KilianSen/used/internal/learn"
	"github.com/KilianSen/used/internal/presence"
	"github.com/KilianSen/used/internal/sense"
)

// The shadow model answers for sources on a break, and only advises.
func TestLearnedNow(t *testing.T) {
	d := systemDaemon(t, false)
	if d.learnedNow(Snapshot{}) != nil {
		t.Fatal("a guess without a model")
	}
	w := make([]float64, len(learn.Features))
	for j, f := range learn.Features {
		switch f {
		case "bias":
			w[j] = -1
		case sense.KindAudio:
			w[j] = 2
		}
	}
	d.learned = &learn.Model{Features: learn.Features, Weights: w, Breaks: 100}
	now := time.Now()
	snap := Snapshot{Sources: []Source{
		{Reading: sense.Reading{At: now, Idle: time.Hour, Source: sense.SourceNone}},                                                                      // sees nothing
		{Session: "1", Reading: sense.Reading{At: now, Idle: 10 * time.Second, Source: sense.SourceHID}, Status: presence.Status{State: presence.Active}}, // working
		{Session: "2", Reading: sense.Reading{At: now, Idle: 5 * time.Minute, Source: sense.SourceHID,
			Evidence: []sense.Evidence{{Kind: sense.KindAudio, PID: 3}}}, Status: presence.Status{State: presence.Present}},
	}}
	l := d.learnedNow(snap)
	if l == nil || !l.Enough || len(l.Guesses) != 1 {
		t.Fatalf("%+v", l)
	}
	g := l.Guesses[0]
	if g.Session != "2" || g.Back != 0.73 || len(g.Why) != 1 || g.Why[0].Feature != sense.KindAudio {
		t.Errorf("%+v", g)
	}
}
