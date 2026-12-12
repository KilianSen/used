package sense

import (
	"testing"
	"time"
)

func TestWinSystemProbe(t *testing.T) {
	boot := time.Date(2026, 12, 12, 6, 0, 0, 0, time.UTC)
	min := func(m float64) time.Time { return boot.Add(time.Duration(m * float64(time.Minute))) }

	type step struct {
		at      float64
		sess    *winSession
		noSess  bool
		source  string
		idleMin float64
	}
	user := func(logon float64, locked bool) *winSession {
		return &winSession{id: 1, logon: min(logon), locked: locked}
	}
	cases := []struct {
		name      string
		mode      string
		autoLogon bool
		steps     []step
	}{
		{"auto, manual logon counts", "auto", false, []step{
			{at: 1, noSess: true},
			{at: 3, sess: user(2, false), source: SourceSession, idleMin: 1},
		}},
		{"auto, auto-logon right after boot doesn't", "auto", true, []step{
			{at: 1, sess: user(0.5, false), source: SourceNone},
			{at: 30, sess: user(0.5, true), source: SourceNone},
			{at: 40, sess: user(0.5, false), source: SourceSession, idleMin: 0}, // unlock counts
		}},
		{"auto, later logon after auto-logon counts", "auto", true, []step{
			{at: 20, sess: user(19, false), source: SourceSession, idleMin: 1},
		}},
		{"never", "never", false, []step{
			{at: 3, sess: user(2, false), source: SourceNone},
		}},
		{"auto, Fast Startup: auto-logon right after a resume doesn't count", "auto", true, []step{
			{at: 1, noSess: true},
			{at: 24 * 60, noSess: true}, // "shut down" a day later (hibernated), woken by WoL
			{at: 24*60 + 1, sess: user(24*60+0.5, false), source: SourceNone},
		}},
		{"always", "always", true, []step{
			{at: 1, sess: user(0.5, false), source: SourceSession, idleMin: 0.5},
		}},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			p := &winSystemProbe{logonMode: c.mode, autoLogon: c.autoLogon, boot: boot}
			for i, s := range c.steps {
				p.now = func() time.Time { return min(s.at) }
				p.sessions = func() (winSession, bool) {
					if s.sess == nil {
						return winSession{}, false
					}
					return *s.sess, true
				}
				r, _ := p.Read()
				if r.NoSession != s.noSess || r.Source != s.source && !s.noSess {
					t.Fatalf("step %d: source %s nosession %t", i, r.Source, r.NoSession)
				}
				if s.source == SourceSession && r.Idle != time.Duration(s.idleMin*float64(time.Minute)) {
					t.Fatalf("step %d: idle %s, want %.1fm", i, r.Idle, s.idleMin)
				}
			}
		})
	}
}
