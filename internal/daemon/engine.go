// Package daemon runs used: it polls the probe, keeps the presence state,
// tracks workloads, samples metrics and publishes events to webhooks and
// the local API.
package daemon

import (
	"fmt"
	"slices"
	"sync"
	"time"

	"github.com/KilianSen/used/internal/osession"
	"github.com/KilianSen/used/internal/power"
	"github.com/KilianSen/used/internal/presence"
	"github.com/KilianSen/used/internal/sense"
	"github.com/KilianSen/used/internal/workload"
)

// agentStale: an agent sends a reading every second; this long without one
// and its session falls back to what the system probe sees.
const agentStale = 5 * time.Second

// suspendGap: a gap this long between ticks (which run every second) means
// the machine was asleep or the daemon frozen. It only backs up the OS's own
// count of time asleep: Go's clock stops during sleep on Linux and macOS.
const suspendGap = 30 * time.Second

// minSleep is the shortest sleep worth recording.
const minSleep = 2 * time.Second

// Filtered is evidence dropped because a workload caused it.
type Filtered struct {
	sense.Evidence
	Tag string `json:"tag"`
}

// Snapshot is the result of one tick.
type Snapshot struct {
	Status   presence.Status  `json:"status"`
	Filtered []Filtered       `json:"filtered,omitempty"`
	Ended    []workload.Lease `json:"-"`
	Lost     []osession.Info  `json:"-"` // agents that went silent this tick
	Changed  bool             `json:"-"`
	// Suspended: nothing ran from SuspendedAt until ResumedAt (this tick);
	// the state before was SuspendedFrom. Nobody used the machine meanwhile.
	// Asleep: the OS confirms it slept; otherwise only a gap was seen.
	SuspendedAt   time.Time      `json:"-"`
	ResumedAt     time.Time      `json:"-"`
	SuspendedFrom presence.State `json:"-"`
	Asleep        bool           `json:"-"`
	// Sources is what each source read this tick and what its state machine
	// made of it: the probe first, then the agents. For the recorder.
	Sources []Source `json:"-"`
}

// Source is one source's part of a tick.
type Source struct {
	Session  string // "" = the probe
	UserHash string
	Reading  sense.Reading // after workload filtering
	Filtered []string      // kinds of evidence workloads caused
	Status   presence.Status
}

// Engine is the probe → filter → state machine pipeline. The daemon ticks it
// every second; `used status` without a daemon ticks it once.
//
// Its own probe feeds one state machine. In the system daemon, each session
// agent feeds another; the machine is in the highest state of all of them.
type Engine struct {
	mu       sync.Mutex
	probe    sense.Probe
	base     *presence.Machine
	reg      *workload.Registry
	appNames bool
	pcfg     presence.Config
	userHash func(string) string

	agents   map[string]*agent
	gen      uint64
	ov       *overrideReq // replayed onto agents that connect later
	cur      presence.Status
	lastTick time.Time
	clock    func() time.Time

	slept     func() time.Duration // total time asleep since boot
	lastSlept time.Duration
}

type agent struct {
	info      osession.Info
	gen       uint64
	m         *presence.Machine
	last      sense.Reading
	at        time.Time // when last arrived; zero = nothing yet
	connected time.Time
}

// live: reporting, or connected recently enough that it may still start.
func (a *agent) live(now time.Time) bool {
	if a.at.IsZero() {
		return now.Sub(a.connected) <= agentStale
	}
	return now.Sub(a.at) <= agentStale
}

type overrideReq struct {
	mode   string
	at     time.Time
	d      time.Duration
	sticky bool
}

func NewEngine(p sense.Probe, m *presence.Machine, reg *workload.Registry, appNames bool) *Engine {
	return &Engine{probe: p, base: m, reg: reg, appNames: appNames, agents: map[string]*agent{},
		clock: time.Now, slept: power.Slept}
}

// WithAgents lets the engine accept session agents, whose machines use cfg.
func (e *Engine) WithAgents(cfg presence.Config, userHash func(string) string) *Engine {
	e.pcfg, e.userHash = cfg, userHash
	return e
}

func (e *Engine) Tick() Snapshot {
	r, err := e.probe.Read()
	if err != nil {
		r = sense.Reading{At: e.clock(), Source: sense.SourceNone}
	}
	var snap Snapshot
	snap.Ended = e.reg.Prune(r.At, workload.Alive)
	procs := workload.NewProcs()
	r.Evidence = e.filter(r.Evidence, procs, &snap.Filtered)
	baseFiltered := filteredKinds(snap.Filtered)

	e.mu.Lock()
	defer e.mu.Unlock()
	now := r.At
	slept := e.slept()
	asleep := slept-e.lastSlept >= minSleep
	e.lastSlept = slept
	if !e.lastTick.IsZero() && (asleep || now.Sub(e.lastTick) > suspendGap) {
		// We slept. Nobody used the machine meanwhile; on waking only input
		// from now on counts, and the agents' last readings are from before
		// (they slept too: not lost, just waiting for a fresh reading).
		if e.cur.State != "" && (asleep || e.cur.State != presence.Unused) {
			snap.SuspendedAt, snap.ResumedAt, snap.SuspendedFrom, snap.Asleep = e.lastTick, now, e.cur.State, asleep
		}
		if e.cur.State != "" && e.cur.State != presence.Unused {
			e.cur.Previous, e.cur.State, e.cur.Since = e.cur.State, presence.Unused, e.lastTick
		}
		e.base.LatchAfter(now)
		for _, a := range e.agents {
			a.m.LatchAfter(now)
			a.at, a.connected = time.Time{}, now
		}
	}
	e.lastTick = now

	base, _ := e.base.Update(r)
	snap.Sources = append(snap.Sources, Source{Reading: r, Filtered: baseFiltered, Status: base})
	best := base
	lastUsed, ignored := base.LastUsed, base.IgnoredInput
	var sessions []presence.SessionStatus
	var trace []string
	ids := make([]string, 0, len(e.agents))
	for id := range e.agents {
		ids = append(ids, id)
	}
	slices.Sort(ids)
	for _, id := range ids {
		a := e.agents[id]
		if !a.live(now) {
			delete(e.agents, id)
			snap.Lost = append(snap.Lost, a.info)
			continue
		}
		if a.at.IsZero() {
			continue // connected, no reading yet
		}
		ar := a.last
		ar.Idle += now.Sub(a.at) // age the reading to now
		ar.At = now
		if ar.Input == nil && !ar.Remote && r.Source == sense.SourceHID && (r.Idle-ar.Idle).Abs() < 2*time.Second {
			// The desktop only tells idle time, the system probe sees the
			// devices: but only if both saw the same input. A key remapper or
			// a software KVM types through a virtual device, which it skips.
			ar.Input = r.Input
		}
		n := len(snap.Filtered)
		ar.Evidence = e.filter(slices.Clone(ar.Evidence), procs, &snap.Filtered)
		st, _ := a.m.Update(ar)
		snap.Sources = append(snap.Sources, Source{Session: id, UserHash: e.hash(a.info.User), Reading: ar,
			Filtered: filteredKinds(snap.Filtered[n:]), Status: st})
		sessions = append(sessions, presence.SessionStatus{
			ID: id, UserHash: e.hash(a.info.User), State: st.State, IdleSeconds: st.IdleSeconds,
			Locked: st.Locked, Remote: st.Remote, Confidence: st.Confidence, Reasons: st.Reasons,
		})
		trace = append(trace, fmt.Sprintf("session %s (agent): %s %v", id, st.State, st.Reasons))
		if presence.Rank(st.State) > presence.Rank(best.State) ||
			presence.Rank(st.State) == presence.Rank(best.State) && st.Confidence > best.Confidence {
			best = st
		}
		if st.IgnoredInput.After(ignored) {
			ignored = st.IgnoredInput
		}
		if st.LastUsed != nil && (lastUsed == nil || st.LastUsed.After(*lastUsed)) {
			lastUsed = st.LastUsed
		}
	}

	merged := best
	merged.LastUsed, merged.Sessions, merged.IgnoredInput = lastUsed, sessions, ignored
	if len(ids) > 0 {
		merged.Trace = append(slices.Clone(best.Trace),
			append([]string{fmt.Sprintf("system probe: %s %v", base.State, base.Reasons)}, trace...)...)
	}
	if snap.Changed = merged.State != e.cur.State; snap.Changed {
		merged.Previous, merged.Since = e.cur.State, now
	} else {
		merged.Previous, merged.Since = e.cur.Previous, e.cur.Since
	}
	e.cur = merged
	snap.Status = merged
	return snap
}

func filteredKinds(f []Filtered) []string {
	var out []string
	for _, e := range f {
		out = append(out, e.Kind)
	}
	return out
}

// filter drops evidence caused by workloads, recording it in out.
func (e *Engine) filter(in []sense.Evidence, procs *workload.Procs, out *[]Filtered) []sense.Evidence {
	kept := in[:0]
	for _, ev := range in {
		if !e.appNames && ev.Kind == sense.KindAssertion {
			ev.Detail = "" // app-supplied text, may name what's playing
		}
		if tag, ok := e.reg.Owner(ev.PID, procs); ok {
			*out = append(*out, Filtered{ev, tag})
			continue
		}
		kept = append(kept, ev)
	}
	return kept
}

func (e *Engine) hash(user string) string {
	if e.userHash == nil || user == "" {
		return ""
	}
	return e.userHash(user)
}

func (e *Engine) SetOverride(mode string, d time.Duration, sticky bool) error {
	e.mu.Lock()
	defer e.mu.Unlock()
	now := e.clock()
	if err := e.base.SetOverride(mode, now, d, sticky); err != nil {
		return err
	}
	for _, a := range e.agents {
		_ = a.m.SetOverride(mode, now, d, sticky)
	}
	e.ov = &overrideReq{mode, now, d, sticky}
	return nil
}

// AgentConnect registers the agent for a session and returns its generation
// for the calls below. ok is false if the session already has a live agent:
// one agent per session (a stale one is replaced).
func (e *Engine) AgentConnect(info osession.Info) (gen uint64, ok bool) {
	e.mu.Lock()
	defer e.mu.Unlock()
	if a := e.agents[info.ID]; a != nil && a.live(e.clock()) {
		return 0, false
	}
	e.gen++
	m := presence.New(e.pcfg)
	now := e.clock()
	// Only input from now on counts: a fresh session's idle counter may
	// start at logon, which on an auto-logon machine is not a person.
	m.LatchAfter(now)
	if e.ov != nil && e.base.OverrideMode() == e.ov.mode {
		_ = m.SetOverride(e.ov.mode, e.ov.at, e.ov.d, e.ov.sticky)
	}
	e.agents[info.ID] = &agent{info: info, gen: e.gen, m: m, connected: now}
	return e.gen, true
}

// AgentReading stores the latest reading from the agent of generation gen.
// false: that agent was dropped (went stale or replaced); its stream should
// end so the agent reconnects.
func (e *Engine) AgentReading(session string, gen uint64, r sense.Reading) bool {
	e.mu.Lock()
	defer e.mu.Unlock()
	a := e.agents[session]
	if a == nil || a.gen != gen {
		return false
	}
	// Any logged-in user can send readings of their own: keep only what a
	// probe could have sent.
	a.last, a.at = r.Sanitize(), e.clock()
	return true
}

// AgentGone removes the agent if it's still the current one for its session.
func (e *Engine) AgentGone(session string, gen uint64) bool {
	e.mu.Lock()
	defer e.mu.Unlock()
	if a := e.agents[session]; a != nil && a.gen == gen {
		delete(e.agents, session)
		return true
	}
	return false
}

// HasAgent reports whether an agent is connected for the session.
func (e *Engine) HasAgent(session string) bool {
	e.mu.Lock()
	defer e.mu.Unlock()
	return e.agents[session] != nil
}
