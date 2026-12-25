package sense

import (
	"strings"
	"testing"
	"unicode/utf8"
)

// A reading from someone's own "agent" keeps only what probes produce.
func TestSanitize(t *testing.T) {
	var ev []Evidence
	ev = append(ev,
		Evidence{Kind: "made-up", Detail: "x"},
		Evidence{Kind: KindCamera, PID: 7, Detail: "microphone"},
		Evidence{Kind: KindCamera, Detail: "my secret notes"},
		Evidence{Kind: KindFullscreen, Detail: "d3d"},
		Evidence{Kind: KindAudio, Detail: "song title"},
		Evidence{Kind: KindAssertion, Detail: strings.Repeat("é", 100)},
	)
	for range 40 {
		ev = append(ev, Evidence{Kind: KindDevice})
	}
	r := Reading{Source: "magic", Display: "dim", Lid: "ajar", Idle: -5, Evidence: ev,
		Input: &Input{Keys: 1 << 30, Clicks: -3, MotionSeconds: 999, ActiveSeconds: 61, WindowSwitches: 5}}
	in := *r.Input
	got := r.Sanitize()

	if got.Source != SourceNone || got.Display != "" || got.Lid != "" || got.Idle != 0 {
		t.Errorf("source %q display %q lid %q idle %v", got.Source, got.Display, got.Lid, got.Idle)
	}
	if len(got.Evidence) != maxEvidence {
		t.Fatalf("%d evidence entries, want %d", len(got.Evidence), maxEvidence)
	}
	want := []Evidence{{Kind: KindCamera, PID: 7, Detail: "microphone"}, {Kind: KindCamera}, {Kind: KindFullscreen, Detail: "d3d"}, {Kind: KindAudio}}
	for i, w := range want {
		if got.Evidence[i] != w {
			t.Errorf("evidence %d: %+v, want %+v", i, got.Evidence[i], w)
		}
	}
	if a := got.Evidence[4]; a.Kind != KindAssertion || len(a.Detail) != maxAssertion || !utf8.ValidString(a.Detail) {
		t.Errorf("assertion %q (%d bytes)", a.Detail, len(a.Detail))
	}
	if i := *got.Input; i != (Input{Keys: maxCount, MotionSeconds: 60, ActiveSeconds: 60, WindowSwitches: 5}) {
		t.Errorf("input %+v", i)
	}
	if *r.Input != in || r.Evidence[0].Kind != "made-up" {
		t.Error("the original was changed")
	}

	ok := Reading{Source: SourceHID, Display: "off", Lid: "closed", Evidence: []Evidence{{Kind: KindAssertion, PID: 3, Detail: "Playing video"}}}
	if got := ok.Sanitize(); got.Source != ok.Source || got.Display != "off" || got.Lid != "closed" || got.Evidence[0] != ok.Evidence[0] {
		t.Errorf("a probe's reading was changed: %+v", got)
	}
}

func TestCut(t *testing.T) {
	for _, c := range []struct {
		in   string
		n    int
		want string
	}{{"abc", 5, "abc"}, {"abcdef", 3, "abc"}, {"aé", 2, "a"}, {"a\xffb", 5, "ab"}} {
		if got := cut(c.in, c.n); got != c.want {
			t.Errorf("cut(%q, %d) = %q, want %q", c.in, c.n, got, c.want)
		}
	}
}
