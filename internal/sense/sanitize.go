package sense

import (
	"slices"
	"strings"
	"unicode/utf8"
)

// Limits on what Sanitize lets through.
const (
	maxEvidence = 16
	// maxAssertion: app-supplied assertion text is cut to this many bytes.
	maxAssertion = 128
	maxCount     = 10000 // input counts per minute
)

// details are the fixed strings probes put in Evidence.Detail, by kind; ""
// is always allowed. Assertion text comes from apps and is only cut short.
var details = map[string][]string{
	KindFullscreen: {"fullscreen", "d3d", "presentation"},
	KindCamera:     {"camera", "microphone"},
	KindAssertion:  nil,
	KindAudio:      nil,
	KindForeground: nil,
	KindDevice:     nil,
	KindBluetooth:  nil,
}

// Sanitize keeps only what a probe could have produced. On the system
// daemon any logged-in user can send readings of their own; what they send
// ends up in presence, memory and recordings.
func (r Reading) Sanitize() Reading {
	ev := make([]Evidence, 0, min(len(r.Evidence), maxEvidence))
	for _, e := range r.Evidence {
		if len(ev) == maxEvidence {
			break
		}
		allowed, ok := details[e.Kind]
		if !ok {
			continue
		}
		switch {
		case e.Kind == KindAssertion:
			e.Detail = cut(e.Detail, maxAssertion)
		case !slices.Contains(allowed, e.Detail):
			e.Detail = ""
		}
		ev = append(ev, e)
	}
	if len(ev) == 0 {
		ev = nil
	}
	r.Evidence = ev
	switch r.Source {
	case SourceHID, SourceCompositor, SourceX11, SourceOS, SourceLogind, SourceSession, SourceSSH, SourceNone:
	default:
		r.Source = SourceNone
	}
	r.Idle = max(r.Idle, 0)
	if r.Display != "on" && r.Display != "off" {
		r.Display = ""
	}
	if r.Lid != "open" && r.Lid != "closed" {
		r.Lid = ""
	}
	if r.Input != nil {
		in := *r.Input
		in.Keys = clamp(in.Keys, maxCount)
		in.Clicks = clamp(in.Clicks, maxCount)
		in.Controller = clamp(in.Controller, maxCount)
		in.WindowSwitches = clamp(in.WindowSwitches, maxCount)
		in.MotionSeconds = clamp(in.MotionSeconds, 60)
		in.ActiveSeconds = clamp(in.ActiveSeconds, 60)
		r.Input = &in
	}
	return r
}

func clamp(n, hi int) int { return min(max(n, 0), hi) }

// cut shortens s to at most n bytes of valid UTF-8.
func cut(s string, n int) string {
	s = strings.ToValidUTF8(s, "")
	if len(s) <= n {
		return s
	}
	for n > 0 && !utf8.RuneStart(s[n]) { // not in the middle of a rune
		n--
	}
	return s[:n]
}
