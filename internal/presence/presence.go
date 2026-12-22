// Package presence turns sense readings into a machine state:
// active, present or unused.
//
// The core invariant is the latch: only trusted input can bring a machine
// out of `unused`. Evidence (fullscreen apps, display assertions, …) can keep
// a session `present` after real input, but never start one — so a workload
// scheduled onto an idle machine cannot make it look used.
package presence

import (
	"fmt"
	"slices"
	"time"

	"github.com/KilianSen/used/internal/sense"
)

type State string

const (
	Active  State = "active"
	Present State = "present"
	Unused  State = "unused"
)

// Config holds the timers and evidence weights. See DESIGN.md §2.5.
type Config struct {
	IdleAfter        time.Duration      // active → present after this long without input
	UnusedAfter      time.Duration      // present without evidence → unused
	PresentMax       time.Duration      // evidence alone can't hold present longer than this
	EvidenceHold     time.Duration      // evidence counts this long after last seen (debounce)
	LockIsUnused     bool               // lock / session switch → unused immediately
	CountRemoteInput bool               // treat RDP & co. as a local human
	CountSSHInput    bool               // treat typing in an SSH shell as a human at work
	FilterMotion     bool               // doubt input that is nothing but pointer movement
	Weights          map[string]float64 // evidence kind → weight; 0 or missing = ignored
	Unattributed     float64            // multiplier for evidence without a PID; 0 = ignored
}

// Override is a manual hold (force present) or release (force unused).
type Override struct {
	Mode   string     `json:"mode"` // none | hold | release
	Until  *time.Time `json:"until,omitempty"`
	Sticky bool       `json:"sticky,omitempty"` // release survives new input
	set    time.Time
}

// Status is the machine's state plus why it is in it.
type Status struct {
	State       State            `json:"state"`
	Previous    State            `json:"previous,omitempty"`
	Since       time.Time        `json:"since"`
	LastUsed    *time.Time       `json:"last_used"` // last time active or present (a hold counts); null = not since start
	IdleSeconds int64            `json:"idle_seconds"`
	InputSource string           `json:"input_source"`
	Locked      bool             `json:"locked"`
	Remote      bool             `json:"remote"`
	Confidence  float64          `json:"confidence"`
	Reasons     []string         `json:"reasons"`
	Override    Override         `json:"override"`
	Evidence    []sense.Evidence `json:"evidence,omitempty"`
	Sessions    []SessionStatus  `json:"sessions,omitempty"` // per login session, from session agents
	Trace       []string         `json:"trace,omitempty"`    // decision steps, for `used explain`
	Input       *sense.Input     `json:"input,omitempty"`    // the last minute's input, where known
	Display     string           `json:"display,omitempty"`  // on | off
	Lid         string           `json:"lid,omitempty"`      // open | closed
	// IgnoredInput is the latest input seen while unused that didn't change
	// that: over a remote session, under a release, at a locked screen.
	IgnoredInput time.Time `json:"-"`
}

// SessionStatus is one login session's own state, reported by its agent.
// The machine's state is the highest of these and the system probe's.
type SessionStatus struct {
	ID          string   `json:"id"`
	UserHash    string   `json:"user_hash,omitempty"` // salted; plain usernames are never sent
	State       State    `json:"state"`
	IdleSeconds int64    `json:"idle_seconds"`
	Locked      bool     `json:"locked"`
	Remote      bool     `json:"remote"`
	Confidence  float64  `json:"confidence"`
	Reasons     []string `json:"reasons"`
}

// Rank orders states: unused < present < active.
func Rank(s State) int {
	switch s {
	case Active:
		return 2
	case Present:
		return 1
	default:
		return 0
	}
}

// How much we trust each input source.
var sourceTrust = map[string]float64{
	sense.SourceHID:        1.0,
	sense.SourceCompositor: 0.9,
	sense.SourceX11:        0.8,
	sense.SourceOS:         0.8,
	sense.SourceLogind:     0.5,
	sense.SourceSession:    0.5,
	sense.SourceSSH:        0.8,
	sense.SourceNone:       0.3,
}

type Machine struct {
	cfg        Config
	st         Status
	unusedAt   time.Time // last time we entered unused; input must be newer to latch
	evidenceAt time.Time
	evidence   []sense.Evidence
	weight     float64
	ov         Override
	// motionSince: start of an unbroken stretch of nothing but movement.
	motionSince time.Time
	// rejected: input up to here was a bump, and stays one whatever else
	// moves the state meanwhile.
	rejected time.Time
}

const (
	briefMotion = "brief_motion"
	// minMotion: movement alone must last this many seconds (within a
	// minute) to bring a machine out of unused. A bump doesn't.
	minMotion = 3
	// maxMotion: nobody moves a mouse this long without one click, scroll or
	// key. A mouse on a vibrating or shiny surface does.
	maxMotion = 30 * time.Minute
)

func New(cfg Config) *Machine { return &Machine{cfg: cfg, ov: Override{Mode: "none"}} }

// LatchAfter makes only input after t count, as if the machine had been
// unused until then. The system daemon calls it at start: it runs from boot,
// and an idle counter that starts at boot must not read as someone typing.
func (m *Machine) LatchAfter(t time.Time) { m.unusedAt, m.motionSince = t, time.Time{} }

// SetOverride sets hold/release ("none" clears). A zero `for` lasts until cleared.
func (m *Machine) SetOverride(mode string, now time.Time, d time.Duration, sticky bool) error {
	switch mode {
	case "none", "hold", "release":
	default:
		return fmt.Errorf("unknown override %q", mode)
	}
	m.ov = Override{Mode: mode, Sticky: sticky, set: now}
	if d > 0 {
		until := now.Add(d)
		m.ov.Until = &until
	}
	return nil
}

func (m *Machine) Status() Status { return m.st }

// OverrideMode is the override in force now ("none" if none).
func (m *Machine) OverrideMode() string { return m.ov.Mode }

// Update feeds one reading and returns the new status. changed reports a
// state transition.
func (m *Machine) Update(r sense.Reading) (s Status, changed bool) {
	var trace []string
	note := func(f string, a ...any) { trace = append(trace, fmt.Sprintf(f, a...)) }

	if ev, w := m.weigh(r); len(ev) > 0 {
		m.evidenceAt, m.evidence, m.weight = r.At, ev, w
	}
	held := !m.evidenceAt.IsZero() && r.At.Sub(m.evidenceAt) <= m.cfg.EvidenceHold
	if !held {
		m.evidence, m.weight = nil, 0
	}

	lastInput := r.At.Add(-r.Idle)
	usable := r.Source != sense.SourceNone && (!r.Remote || m.cfg.CountRemoteInput)
	latched := usable && lastInput.After(m.unusedAt) && lastInput.After(m.rejected)
	note("input: %s, idle %s, remote=%t → usable=%t", r.Source, r.Idle.Round(time.Second), r.Remote, usable)
	note("latch: last input %s after last unused %s → %t", stamp(lastInput), stamp(m.unusedAt), latched)
	note("evidence: %d kept (weight %.2f), held=%t", len(m.evidence), m.weight, held)

	doubt := ""
	switch {
	case latched && m.cfg.FilterMotion:
		if doubt = m.doubt(r); doubt == briefMotion {
			m.rejected = lastInput
		}
	case !latched:
		m.motionSince = time.Time{}
	}
	m.expireOverride(r.At, lastInput)
	trust := sourceTrust[r.Source]

	// Typing over SSH. It counts whatever the screen shows, but someone at
	// the machine goes first.
	var ssh time.Duration
	sshNew := r.Terminal != nil && r.Terminal.After(m.unusedAt)
	if sshNew {
		ssh = max(0, r.At.Sub(*r.Terminal))
		note("ssh: last typed %s ago, counts=%t", ssh.Round(time.Second), m.cfg.CountSSHInput)
	}
	atMachine := latched && doubt == "" && r.Idle < m.cfg.IdleAfter && !r.Locked
	bySSH := sshNew && m.cfg.CountSSHInput && ssh < m.cfg.UnusedAfter && !atMachine

	var state State
	var reasons []string
	conf := trust
	switch {
	case m.ov.Mode == "hold":
		state, reasons, conf = Present, []string{"override:hold"}, 1
	case m.ov.Mode == "release":
		state, reasons, conf = Unused, []string{"override:release"}, 1
	case bySSH:
		state, reasons, conf = Present, []string{"ssh_input"}, sourceTrust[sense.SourceSSH]
		if ssh < m.cfg.IdleAfter {
			state = Active
		}
	case r.NoSession && !(usable && latched && r.Idle < m.cfg.UnusedAfter): // typing at the login screen still counts
		state, reasons, conf = Unused, []string{"no_session"}, 1
	case r.Locked && m.cfg.LockIsUnused:
		state, reasons, conf = Unused, []string{"locked"}, 1
	case !usable && r.Remote:
		state, reasons = Unused, []string{"remote_session"}
	case !usable:
		state, reasons = Unused, []string{"no_input_source"}
	case !latched:
		state, reasons = Unused, []string{"no_input_since_unused"}
	case doubt != "":
		state, reasons = Unused, []string{doubt}
	case r.Idle < m.cfg.IdleAfter:
		state, reasons = Active, []string{"input"}
	case r.Idle < m.cfg.UnusedAfter:
		state, reasons = Present, []string{"recent_input"}
	case held && r.Idle < m.cfg.PresentMax:
		state, reasons, conf = Present, kinds(m.evidence), trust*m.weight
	case held:
		state, reasons = Unused, []string{"present_max"}
	default:
		state, reasons = Unused, []string{"idle"}
	}
	note("→ %s (%v)", state, reasons)

	prev := m.st.State
	if changed = state != prev; changed {
		m.st.Previous, m.st.Since = prev, r.At
		if state == Unused {
			m.unusedAt = r.At
		}
	}
	if state == Unused && r.Source != sense.SourceNone && lastInput.After(m.unusedAt) {
		m.st.IgnoredInput = lastInput
	}
	if state == Unused && sshNew && r.Terminal.After(m.st.IgnoredInput) {
		m.st.IgnoredInput = *r.Terminal
	}
	if state == Unused && r.Shell != nil && r.Shell.After(m.unusedAt) && r.Shell.After(m.st.IgnoredInput) {
		m.st.IgnoredInput = *r.Shell
	}
	m.st.State = state
	if state != Unused {
		t := r.At
		m.st.LastUsed = &t
	}
	m.st.IdleSeconds = int64(r.Idle / time.Second)
	m.st.InputSource = r.Source
	if bySSH && m.ov.Mode == "none" {
		m.st.IdleSeconds, m.st.InputSource = int64(ssh/time.Second), sense.SourceSSH
	}
	m.st.Input, m.st.Display, m.st.Lid = r.Input, r.Display, r.Lid
	m.st.Locked, m.st.Remote = r.Locked, r.Remote
	m.st.Confidence = round2(conf)
	m.st.Reasons = reasons
	m.st.Override = m.ov
	m.st.Evidence = m.evidence
	m.st.Trace = trace
	return m.st, changed
}

// doubt says why input that looks new may not be a person; "" = it is one.
// Only where the source tells keys and clicks from movement.
func (m *Machine) doubt(r sense.Reading) string {
	in := r.Input
	switch {
	case in == nil, in.ActiveSeconds == 0 && r.Idle < 50*time.Second, in.Deliberate():
		// The second: input that the counts missed. They don't tell all.
		m.motionSince = time.Time{}
		return ""
	case r.Idle >= m.cfg.IdleAfter:
		m.motionSince = time.Time{} // it stopped
	case m.motionSince.IsZero():
		m.motionSince = r.At
	}
	if (m.st.State == Unused || m.st.State == "") && in.ActiveSeconds < minMotion {
		return briefMotion
	}
	if !m.motionSince.IsZero() && r.At.Sub(m.motionSince) > maxMotion {
		return "motion_only"
	}
	return ""
}

// weigh drops evidence the config doesn't trust and returns the strongest weight.
func (m *Machine) weigh(r sense.Reading) (kept []sense.Evidence, best float64) {
	for _, e := range r.Evidence {
		if r.Display == "off" && !r.Remote && e.Kind != sense.KindCamera {
			continue // nobody is watching; a call may go on
		}
		w := m.cfg.Weights[e.Kind]
		if e.PID == 0 && e.Kind != sense.KindDevice && e.Kind != sense.KindBluetooth { // those have no process
			w *= m.cfg.Unattributed
		}
		if w > 0 {
			kept = append(kept, e)
			best = max(best, w)
		}
	}
	return kept, best
}

func (m *Machine) expireOverride(now, lastInput time.Time) {
	switch {
	case m.ov.Mode == "none":
		return
	case m.ov.Until != nil && now.After(*m.ov.Until):
	case m.ov.Mode == "release" && !m.ov.Sticky && lastInput.After(m.ov.set):
	default:
		return
	}
	m.ov = Override{Mode: "none"}
}

func kinds(ev []sense.Evidence) []string {
	var out []string
	for _, e := range ev {
		if !slices.Contains(out, e.Kind) {
			out = append(out, e.Kind)
		}
	}
	return out
}

func stamp(t time.Time) string {
	if t.IsZero() {
		return "never"
	}
	return t.Format("15:04:05")
}

func round2(f float64) float64 { return float64(int(f*100+0.5)) / 100 }
