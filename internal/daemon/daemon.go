package daemon

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"math"
	"net/http"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/KilianSen/used/internal/bus"
	"github.com/KilianSen/used/internal/config"
	"github.com/KilianSen/used/internal/history"
	"github.com/KilianSen/used/internal/ipc"
	"github.com/KilianSen/used/internal/learn"
	"github.com/KilianSen/used/internal/metrics"
	"github.com/KilianSen/used/internal/mqtt"
	"github.com/KilianSen/used/internal/notify"
	"github.com/KilianSen/used/internal/osession"
	"github.com/KilianSen/used/internal/power"
	"github.com/KilianSen/used/internal/presence"
	"github.com/KilianSen/used/internal/record"
	"github.com/KilianSen/used/internal/sense"
	"github.com/KilianSen/used/internal/sysdir"
	"github.com/KilianSen/used/internal/webhook"
	"github.com/KilianSen/used/internal/workload"
)

const PayloadVersion = 1

// Event is the payload sent to webhooks and API streams. See DESIGN.md §6.2.
type Event struct {
	Version   int              `json:"version"`
	Event     string           `json:"event"`
	ID        string           `json:"id"`
	Seq       uint64           `json:"seq"`
	TS        time.Time        `json:"ts"`
	Machine   MachineInfo      `json:"machine"`
	Presence  presence.Status  `json:"presence"`
	Workloads []workload.Lease `json:"workloads"`
	Metrics   *metrics.Sample  `json:"metrics,omitempty"`
	Lease     *workload.Lease  `json:"lease,omitempty"`   // workload.started / workload.ended
	Session   *SessionRef      `json:"session,omitempty"` // agent.lost
	Restore   *RestoreStatus   `json:"restore,omitempty"` // restore.*
}

// SessionRef names a login session in an event.
type SessionRef struct {
	ID       string `json:"id"`
	UserHash string `json:"user_hash,omitempty"`
}

type MachineInfo struct {
	ID       string            `json:"id"`
	Hostname string            `json:"hostname"`
	OS       string            `json:"os"`
	Arch     string            `json:"arch"`
	Labels   map[string]string `json:"labels,omitempty"`
}

// Daemon ticks the engine, samples metrics and serves the local API.
type Daemon struct {
	cfg     config.Config
	log     *slog.Logger
	engine  *Engine
	reg     *workload.Registry
	metrics *metrics.Collector
	bus     *bus.Bus
	hist    *history.Log
	machine MachineInfo
	seq     atomic.Uint64

	token      string // system daemon: API token (see access.go)
	agentsMu   sync.Mutex
	agentConns map[*agentConn]bool // connected agents (system daemon)
	spawn      spawner

	// Restore (restore.go). Only New sets powerDo: a test can't shut the
	// machine down by accident.
	restoreMu  sync.Mutex
	restore    RestoreStatus
	blindSince time.Time // a session has been without an agent since
	blindAt    time.Time // last time that had lasted longer than blindMax
	sessions   func() []osession.Info
	powerCan   func(power.Action) error
	powerDo    func(a power.Action, force bool, reason string) error

	stepMu    sync.Mutex // one tick at a time: the main loop and API handlers
	ignoredAt time.Time  // ignored input last recorded
	histMode  string     // the override as the history has it
	rec       *record.Recorder
	learnMu   sync.Mutex
	learned   *learn.Model // trained from the recordings; advises only

	mu   sync.RWMutex
	last Snapshot
	smp  metrics.Sample
	stop context.CancelFunc
}

// RecordDir is where [record] writes: in the system dir, or the user's
// config dir.
func RecordDir(system bool) (string, error) {
	if system {
		return filepath.Join(config.SystemDir(), "record"), nil
	}
	// On Windows the local app data: the config dir roams, and weeks of
	// recordings have no business on a profile server.
	if dir := os.Getenv("LOCALAPPDATA"); runtime.GOOS == "windows" && dir != "" {
		return filepath.Join(dir, "used", "record"), nil
	}
	dir, err := os.UserConfigDir()
	if err != nil {
		return "", err
	}
	return filepath.Join(dir, "used", "record"), nil
}

// openRecorder starts recording if the config asks for it.
func openRecorder(cfg config.Config, log *slog.Logger) (*record.Recorder, error) {
	if !cfg.Record.Enabled {
		return nil, nil
	}
	dir, err := RecordDir(cfg.System)
	if err != nil {
		return nil, err
	}
	create := func(p string) error { return os.WriteFile(p, nil, 0o600) }
	if cfg.System {
		create = func(p string) error { return sysdir.WritePrivate(p, nil) }
	}
	return record.Open(dir, cfg.Record.Keep, create, func(err error) { log.Warn("recording", "err", err) })
}

// tidyLoop deletes recordings older than record.keep, at start and daily,
// when nothing records (a recorder tidies up itself): turning recording off
// must not keep them forever.
func (d *Daemon) tidyLoop(ctx context.Context) {
	for {
		d.tidyRecordings(time.Now())
		select {
		case <-ctx.Done():
			return
		case <-time.After(24 * time.Hour):
		}
	}
}

func (d *Daemon) tidyRecordings(now time.Time) {
	dir, err := RecordDir(d.cfg.System)
	if err == nil {
		err = record.Tidy(dir, d.cfg.Record.Keep, now)
	}
	if err != nil {
		d.log.Warn("tidying up old recordings", "err", err)
	}
}

// recordTick writes what the sources saw, if recording.
func (d *Daemon) recordTick(snap Snapshot) {
	if d.rec == nil {
		return
	}
	lines := make([]record.Line, 0, len(snap.Sources))
	for _, s := range snap.Sources {
		lines = append(lines, record.Line{At: s.Reading.At, Session: s.Session, UserHash: s.UserHash,
			State: s.Status.State, Reasons: s.Status.Reasons, Machine: snap.Status.State,
			Override: snap.Status.Override.Mode, Workloads: len(d.reg.Leases()), Filtered: s.Filtered, Reading: s.Reading})
	}
	if err := d.rec.Add(lines); err != nil {
		d.log.Warn("recording", "err", err)
	}
}

// trainLoop retrains the shadow model from the recordings now and then
// daily, until ctx ends. Until there is a model, hourly: recording has
// just been turned on.
func (d *Daemon) trainLoop(ctx context.Context) {
	dir, err := RecordDir(d.cfg.System)
	if err != nil {
		return
	}
	for {
		m := d.train(dir)
		select {
		case <-ctx.Done():
			return
		case <-time.After(trainEvery(m)):
		}
	}
}

func trainEvery(m *learn.Model) time.Duration {
	if m == nil {
		return time.Hour
	}
	return 24 * time.Hour
}

// train learns from the recordings in dir, line by line: they need not fit
// in memory. The history tells when the machine was asleep or off.
func (d *Daemon) train(dir string) *learn.Model {
	b := learn.NewBuilder(time.Local, d.cfg.Presence.IdleAfter, learn.Horizon, learn.Down(d.hist.Transitions()))
	err := record.Read(dir, func(l record.Line) error { b.Add(l); return nil })
	if err != nil {
		d.log.Warn("some recordings can't be read; learning from the rest", "err", err)
	}
	samples, _ := b.Finish()
	m := learn.Fit(samples, time.Now())
	d.learnMu.Lock()
	d.learned = m
	d.learnMu.Unlock()
	if m != nil {
		d.log.Info("learned from the recordings", "breaks", m.Breaks)
	}
	return m
}

// Guess is the shadow model's estimate for a source on a break.
type Guess struct {
	Session string               `json:"session,omitempty"` // "" = the daemon's own probe
	Back    float64              `json:"back"`              // probability of input within learn.Horizon
	Why     []learn.Contribution `json:"why"`
}

// Learned is what `used explain` shows of the shadow model.
type Learned struct {
	Breaks  float64   `json:"breaks"` // learned from
	Trained time.Time `json:"trained"`
	Enough  bool      `json:"enough"` // learn.MinBreaks or more
	Guesses []Guess   `json:"guesses,omitempty"`
}

// learnedNow estimates, for each source on a break, how likely input comes
// back. It changes nothing; nil if there is no model.
func (d *Daemon) learnedNow(snap Snapshot) *Learned {
	d.learnMu.Lock()
	m := d.learned
	d.learnMu.Unlock()
	if m == nil {
		return nil
	}
	out := &Learned{Breaks: float64(m.Breaks), Trained: m.Trained, Enough: m.Breaks >= learn.MinBreaks}
	for _, s := range snap.Sources {
		r := s.Reading
		if r.Source == sense.SourceNone || r.Idle < d.cfg.Presence.IdleAfter || s.Status.State == presence.Active {
			continue
		}
		x := learn.X(record.Line{At: r.At, Reading: r}, time.Local)
		out.Guesses = append(out.Guesses, Guess{Session: s.Session, Back: math.Round(m.P(x)*100) / 100, Why: m.Why(x)})
	}
	return out
}

// openHistory loads the history kept on disk (system dir, or the user's
// config dir), so it survives restarts; on error it stays in memory.
func openHistory(cfg config.Config, log *slog.Logger) *history.Log {
	path, write := "", sysdir.Write
	if cfg.System {
		path = filepath.Join(config.SystemDir(), "history.jsonl")
	} else if dir, err := os.UserConfigDir(); err == nil {
		path = filepath.Join(dir, "used", "history.jsonl")
		write = func(p string, b []byte) error {
			if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
				return err
			}
			return os.WriteFile(p, b, 0o644)
		}
	}
	if path != "" {
		l, err := history.Open(history.Options{Path: path, Max: history.DefaultMax, Now: time.Now(), Write: write,
			Boot: power.BootTime(), CrashIsOff: cfg.System, WentDownAt: power.WentDownAt, RanAfter: power.RanAfter})
		if err == nil {
			return l
		}
		log.Warn("history kept in memory only", "path", path, "err", err)
	}
	return history.New(history.DefaultMax)
}

// SystemRunning reports whether the system daemon answers (served by
// root/SYSTEM). A per-user daemon gives way to it.
func SystemRunning() bool {
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	c, err := ipc.DialSystem(ctx, config.SystemSocket())
	if err != nil {
		return false
	}
	c.Close()
	return true
}

// Build wires an engine from config. Shared by the daemon and one-shot CLI.
func Build(cfg config.Config) (*Engine, *workload.Registry, error) {
	probe, err := sense.New(sense.Options{
		RawInput: cfg.Presence.LinuxRawInput, System: cfg.System, LogonIsInput: cfg.Presence.LogonIsInput,
	})
	if err != nil {
		return nil, nil, err
	}
	reg, err := workload.NewRegistry(cfg.Ignore, cfg.Workloads.MaxTTL)
	if err != nil {
		return nil, nil, err
	}
	m := presence.New(cfg.PresenceConfig())
	e := NewEngine(probe, m, reg, cfg.Report.AppNames)
	if cfg.System {
		m.LatchAfter(time.Now()) // runs from boot: only input from now on counts
		id := cfg.MachineID()
		e.WithAgents(cfg.PresenceConfig(), func(user string) string { return UserHash(id, user) })
	}
	return e, reg, nil
}

// UserHash identifies a user in payloads without naming them: salted with
// the machine ID, so it can't be matched across machines.
func UserHash(machineID, user string) string {
	sum := sha256.Sum256([]byte(machineID + "\x00" + user))
	return hex.EncodeToString(sum[:8])
}

func New(cfg config.Config, log *slog.Logger) (*Daemon, error) {
	engine, reg, err := Build(cfg)
	if err != nil {
		return nil, err
	}
	if cfg.System {
		path := filepath.Join(config.SystemDir(), "workloads.json")
		b, err := os.ReadFile(path)
		if err == nil || errors.Is(err, os.ErrNotExist) {
			err = reg.Persist(b, func(b []byte) error { return sysdir.WritePrivate(path, b) })
		}
		if err != nil {
			log.Warn("workloads from before the restart are lost", "err", err)
		}
	}
	host, _ := os.Hostname()
	return &Daemon{
		cfg: cfg, log: log, engine: engine, reg: reg,
		metrics: metrics.NewCollector(cfg.Report.Absolute), bus: bus.New(), hist: openHistory(cfg, log),
		sessions: osession.List, powerCan: power.Can, powerDo: power.Do,
		machine: MachineInfo{ID: cfg.MachineID(), Hostname: host, OS: runtime.GOOS, Arch: runtime.GOARCH, Labels: cfg.Report.Labels},
	}, nil
}

func (d *Daemon) Run(ctx context.Context) error {
	ctx, d.stop = context.WithCancel(ctx)
	defer d.stop()
	if d.cfg.System {
		var err error
		if d.token, err = loadToken(); err != nil {
			return fmt.Errorf("api token: %w", err)
		}
	}
	if rec, err := openRecorder(d.cfg, d.log); err != nil {
		d.log.Warn("not recording", "err", err)
	} else if rec != nil {
		d.rec = rec
		defer func() { // API handlers may still be ticking
			d.stepMu.Lock()
			defer d.stepMu.Unlock()
			d.rec.Close()
			d.rec = nil
		}()
		d.log.Info("recording", "keep", d.cfg.Record.Keep)
		go d.trainLoop(ctx)
	}
	ln, err := ipc.Listen(d.cfg.SocketPath(), d.cfg.System)
	if err != nil {
		return err
	}
	srv := &http.Server{Handler: d.routes(), ConnContext: withPeer,
		ReadHeaderTimeout: 10 * time.Second, MaxHeaderBytes: 64 << 10}
	go func() { _ = srv.Serve(ln) }()
	defer func() {
		sctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
		defer cancel()
		_ = srv.Shutdown(sctx)
		ipc.Cleanup(d.cfg.SocketPath())
	}()

	// Build every sink before starting any, so a config error leaks nothing.
	var sinks []interface {
		Run(context.Context, <-chan bus.Msg)
	}
	for _, wc := range d.cfg.Webhook {
		s, err := webhook.New(wc, d.log)
		if err != nil {
			return err
		}
		sinks = append(sinks, s)
	}
	if d.cfg.MQTT.Broker != "" {
		s, err := mqtt.New(d.cfg.MQTT, mqtt.Device{ID: d.machine.ID, Hostname: d.machine.Hostname,
			Model: d.machine.OS + "/" + d.machine.Arch}, d.log)
		if err != nil {
			return err
		}
		sinks = append(sinks, s)
	}
	if d.cfg.Notify.Enabled {
		var to func(string, string) error
		if d.cfg.System {
			to = d.notifyAgents // the service has no desktop of its own
		}
		sinks = append(sinks, notify.NewSink(d.cfg.Notify, d.log, to))
	}
	var wg sync.WaitGroup
	defer func() { d.stop(); wg.Wait() }() // let sinks say goodbye (MQTT: offline)
	for _, s := range sinks {
		ch, stop := d.bus.Subscribe(1024)
		defer stop()
		wg.Go(func() { s.Run(ctx, ch) })
	}

	if len(d.cfg.API.Listen) > 0 && !d.cfg.System {
		d.log.Warn("api.listen needs the system daemon (`used install --system`); ignored")
	} else {
		for _, addr := range d.cfg.API.Listen {
			wg.Go(func() { d.serveRemote(ctx, addr) })
		}
	}

	d.log.Info("used is watching", "socket", d.cfg.SocketPath(), "system", d.cfg.System, "sinks", len(sinks), "preset", d.cfg.Presence.Preset)
	d.sample()
	d.step()
	d.publish("daemon.started", nil)
	if d.rec == nil {
		go d.tidyLoop(ctx)
	}

	tick := time.NewTicker(time.Second)
	beat := time.NewTicker(d.cfg.Report.Heartbeat)
	agents := time.NewTicker(5 * time.Second)
	alive := time.NewTicker(time.Minute)
	defer alive.Stop()
	defer func() { d.hist.Stopped(time.Now(), power.ShuttingDown(ctx)); d.hist.Close() }()
	d.hist.Alive(time.Now())
	started := time.Now()
	defer tick.Stop()
	defer beat.Stop()
	defer agents.Stop()
	if d.cfg.System {
		d.spawnAgents()
	}
	for {
		select {
		case <-ctx.Done():
			return nil
		case <-alive.C:
			d.hist.Alive(time.Now())
		case <-agents.C:
			if d.cfg.System {
				d.spawnAgents()
				d.watchBlind(time.Now())
			} else if time.Since(started) > 30*time.Second && SystemRunning() {
				d.log.Info("the system daemon is running now; this per-user daemon exits")
				return nil
			}
		case <-tick.C:
			d.step()
			d.stepRestore(time.Now())
		case <-beat.C:
			d.sample()
			d.publish("heartbeat", nil)
		}
	}
}

// ignoredEvery: ignored input goes on for as long as someone works
// remotely; the history needs only to know that it happened.
const ignoredEvery = time.Hour

func (d *Daemon) step() {
	d.stepMu.Lock()
	defer d.stepMu.Unlock()
	snap := d.engine.Tick()
	d.recordTick(snap)
	d.mu.Lock()
	d.last = snap
	d.mu.Unlock()
	for _, l := range snap.Ended {
		d.publish("workload.ended", &l)
	}
	for _, s := range snap.Lost {
		d.agentLost(s, "stopped reporting")
	}
	if !snap.SuspendedAt.IsZero() {
		// Whoever or whatever woke it, the request was from before.
		d.cancelRestore("it slept in between")
		d.ignoredAt = time.Time{}
	}
	switch {
	case snap.Asleep:
		d.log.Info("machine slept", "from", snap.SuspendedAt.Format(time.RFC3339), "state", snap.SuspendedFrom)
		d.hist.Slept(snap.SuspendedAt, snap.ResumedAt, snap.SuspendedFrom)
		// Windows logs what kind of sleep it was, slightly after waking.
		time.AfterFunc(10*time.Second, func() {
			switch power.WokeFrom(snap.SuspendedAt) {
			case power.FastStartup:
				d.hist.AmendSleep(snap.SuspendedAt, history.Off, "powered_off")
			case power.Hibernated:
				d.hist.AmendSleep(snap.SuspendedAt, history.Hibernated, "hibernated")
			case power.Suspended: // as recorded
			}
		})
	case !snap.SuspendedAt.IsZero():
		d.log.Info("daemon was frozen", "from", snap.SuspendedAt.Format(time.RFC3339), "state", snap.SuspendedFrom)
		d.hist.Record(history.Transition{At: snap.SuspendedAt, From: snap.SuspendedFrom, To: presence.Unused, Reasons: []string{"suspended"}})
	}
	s := snap.Status
	switch mode := s.Override.Mode; {
	case snap.Changed:
		d.hist.Record(history.Transition{At: s.Since, From: s.Previous, To: s.State, Reasons: s.Reasons})
		d.log.Info("state changed", "from", s.Previous, "to", s.State, "reasons", strings.Join(s.Reasons, ","))
		d.publish("state.changed", nil)
	case mode != d.histMode && d.histMode != "" && s.State != "", snap.Asleep && mode != "none" && mode != "":
		// The history only has changes of state: note an override that
		// didn't change it (a hold while someone was there), its end, and
		// one that goes on after a sleep, which the history ends with plain
		// unused. Otherwise the forecast takes a hold for use.
		at := snap.ResumedAt
		if !snap.Asleep {
			at = tickAt(snap)
		}
		reasons := s.Reasons
		if mode != "none" {
			reasons = []string{"override:" + mode}
		}
		d.hist.Record(history.Transition{At: at, From: s.State, To: s.State, Reasons: reasons})
	}
	d.histMode = s.Override.Mode
	if in := snap.Status.IgnoredInput; snap.Status.State == presence.Unused && in.Sub(d.ignoredAt) > ignoredEvery {
		d.hist.Ignored(in)
		d.ignoredAt = in
	}
}

// tickAt is when the tick read the machine.
func tickAt(snap Snapshot) time.Time {
	if len(snap.Sources) > 0 {
		return snap.Sources[0].Reading.At
	}
	return time.Now()
}

func (d *Daemon) sample() {
	var owner metrics.OwnerFunc
	if !d.reg.Empty() {
		procs := workload.NewProcs()
		owner = func(pid int) (string, bool) { return d.reg.Owner(pid, procs) }
	}
	s := d.metrics.Collect(owner)
	d.mu.Lock()
	d.smp = s
	d.mu.Unlock()
}

// event builds a payload from the latest state. Only published events take a
// sequence number, so receivers can use gaps to detect loss.
func (d *Daemon) event(kind string, lease *workload.Lease) Event {
	d.mu.RLock()
	st, smp := d.last.Status, d.smp
	d.mu.RUnlock()
	st.Trace = nil
	return Event{
		Version: PayloadVersion, Event: kind, ID: "evt_" + strings.ToLower(rand.Text()[:16]),
		Seq: d.seq.Load(), TS: time.Now().UTC(), Machine: d.machine, Presence: st,
		Workloads: d.reg.Leases(), Metrics: &smp, Lease: lease,
	}
}

func (d *Daemon) publish(kind string, lease *workload.Lease) {
	d.publishEv(kind, lease, nil)
}

func (d *Daemon) publishRestore(kind string) {
	st := d.restoreStatus()
	ev := d.event(kind, nil)
	ev.Restore = &st
	d.send(ev)
}

func (d *Daemon) publishEv(kind string, lease *workload.Lease, session *SessionRef) {
	ev := d.event(kind, lease)
	ev.Session = session
	d.send(ev)
}

func (d *Daemon) send(ev Event) {
	ev.Seq = d.seq.Add(1)
	body, err := json.Marshal(ev)
	if err != nil {
		d.log.Error("encode event", "err", err)
		return
	}
	d.bus.Publish(bus.Msg{Type: ev.Event, ID: ev.ID, Body: body})
}
