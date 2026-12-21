package daemon

import (
	"errors"
	"fmt"
	"net/http"
	"runtime"
	"slices"
	"strings"
	"time"
	"unicode"

	"github.com/KilianSen/used/internal/history"
	"github.com/KilianSen/used/internal/power"
	"github.com/KilianSen/used/internal/presence"
)

// Restore puts the machine back into the state it had at a given time: a
// scheduler wakes it, runs a job, and asks for the state from before the
// wake (DESIGN.md §6.9). The caller can't ask for a shutdown as such, only
// for a state the machine was in, and only if nobody used it since.

// RestoreRequest is the body of POST /v1/restore.
type RestoreRequest struct {
	At     time.Time `json:"at"`               // when the wake packet was sent
	Grace  string    `json:"grace,omitempty"`  // warning time; can only lengthen restore.grace
	Reason string    `json:"reason,omitempty"` // shown to whoever is at the machine
	DryRun bool      `json:"dry_run,omitempty"`
}

// RestorePhase is where a restore is.
type RestorePhase string

const (
	RestoreNone      RestorePhase = "none"      // never asked
	RestoreNothing   RestorePhase = "nothing"   // it was running then: nothing to do
	RestoreWaiting   RestorePhase = "waiting"   // for workloads to end
	RestorePending   RestorePhase = "pending"   // warned, acts at ActsAt
	RestoreExecuting RestorePhase = "executing" // the OS was told
	RestoreDone      RestorePhase = "done"      // the OS accepted the sleep
	RestoreCancelled RestorePhase = "cancelled"
	RestoreFailed    RestorePhase = "failed"
)

// RestoreStatus is what GET /v1/restore and the restore.* events report.
type RestoreStatus struct {
	Phase   RestorePhase   `json:"phase"`
	At      *time.Time     `json:"at,omitempty"`
	StateAt presence.State `json:"state_at,omitempty"`
	Action  power.Action   `json:"action,omitempty"`
	ActsAt  *time.Time     `json:"acts_at,omitempty"`
	Reason  string         `json:"reason,omitempty"`
	By      string         `json:"by,omitempty"`     // token name; empty = a local admin
	Detail  string         `json:"detail,omitempty"` // why cancelled or failed, or what it waits for
	Updated *time.Time     `json:"updated,omitempty"`
	DryRun  bool           `json:"dry_run,omitempty"`

	grace        time.Duration
	blockedSince time.Time // something has objected since
}

func (s RestoreStatus) active() bool {
	return s.Phase == RestoreWaiting || s.Phase == RestorePending || s.Phase == RestoreExecuting
}

const (
	// blindMax: how long a Windows session may go without an agent (it is
	// starting) before we can no longer say that nobody used it.
	blindMax = 90 * time.Second
	// shutdownMax: still running this long after a shutdown was accepted
	// means something held it up.
	shutdownMax = 5 * time.Minute
	// wakeMax: the machine must have come up this soon after `at`. Else that
	// wasn't the caller's wake, just some time when it happened to be off.
	wakeMax = 15 * time.Minute
	// blockedRetry, blockedMax: programs hold off sleep for a moment all the
	// time, so an objection is only final after a while.
	blockedRetry = 30 * time.Second
	blockedMax   = 30 * time.Minute
)

// refusal is why a restore isn't possible, with its HTTP status.
type refusal struct {
	code int
	msg  string
}

func refuse(format string, a ...any) *refusal {
	return &refusal{http.StatusConflict, fmt.Sprintf(format, a...)}
}

// restoreAction decides what getting back to the state at `at` takes.
// "" = nothing to do.
func (d *Daemon) restoreAction(at, now time.Time) (power.Action, presence.State, *refusal) {
	rep := d.hist.Query(at, now)
	was := rep.StateAtSince
	when := at.UTC().Format(time.RFC3339)
	var act power.Action
	switch was {
	case history.Off:
		act = power.ActShutdown
	case history.Asleep:
		act = power.ActSleep
	case history.Hibernated:
		act = power.ActHibernate
	case presence.Active, presence.Present, presence.Unused:
		return "", was, nil
	default:
		return "", was, refuse("the state at %s is unknown", when)
	}
	if age := now.Sub(at); age > d.cfg.Restore.MaxAge {
		return "", was, refuse("%s is too long ago (restore.max_age is %s)", when, d.cfg.Restore.MaxAge)
	}
	if up := rep.StateUntil.Sub(at); up > wakeMax {
		return "", was, refuse("the machine came up only %s after %s: not the wake you mean", up.Round(time.Second), when)
	}
	d.mu.RLock()
	state := d.last.Status.State
	d.mu.RUnlock()
	switch {
	case rep.Used || state != presence.Unused:
		return "", was, refuse("someone has used the machine since %s", when)
	case rep.IgnoredInput:
		return "", was, refuse("someone gave input since %s, remotely, at a locked screen or during a release", when)
	case !rep.Complete:
		return "", was, refuse("the history since %s has gaps: someone may have used the machine", when)
	}
	d.restoreMu.Lock()
	blind := d.blindAt
	d.restoreMu.Unlock()
	if d.blindSession() || blind.After(at) {
		return "", was, refuse("a login session has or had no agent: someone may have used the machine unseen")
	}
	need := string(act)
	if act == power.ActHibernate {
		need = string(power.ActSleep) // one permission for both
	}
	if !slices.Contains(d.cfg.Restore.Allow, need) {
		return "", was, &refusal{http.StatusForbidden, fmt.Sprintf("this machine doesn't allow it: add %q to restore.allow in its config", need)}
	}
	if err := d.powerCan(act); err != nil {
		return "", was, refuse("this machine can't %s: %v", act, err)
	}
	return act, was, nil
}

// blindSession: on Windows the service sees no input itself, so a session
// without an agent could be in use unseen. Elsewhere it reads input
// machine-wide.
func (d *Daemon) blindSession() bool {
	if runtime.GOOS != "windows" || d.sessions == nil {
		return false
	}
	for _, s := range d.sessions() {
		if !d.engine.HasAgent(s.ID) {
			return true
		}
	}
	return false
}

// watchBlind notes sessions that stay without an agent; called every few
// seconds.
func (d *Daemon) watchBlind(now time.Time) {
	blind := d.blindSession()
	d.restoreMu.Lock()
	defer d.restoreMu.Unlock()
	switch {
	case !blind:
		d.blindSince = time.Time{}
	case d.blindSince.IsZero():
		d.blindSince = now
	case now.Sub(d.blindSince) > blindMax:
		d.blindAt = now.Round(0)
	}
}

func (d *Daemon) postRestore(w http.ResponseWriter, r *http.Request) {
	if !d.cfg.System {
		fail(w, http.StatusForbidden, "restore needs the system daemon (`used install --system`)")
		return
	}
	by, remote := remoteName(r)
	if !remote && !d.privileged(r) { // remote: the token's scope was checked
		fail(w, http.StatusForbidden, "restore needs admin/root or a token with the restore scope")
		return
	}
	var req RestoreRequest
	grace, ok := decode(w, r, &req, func() string { return req.Grace })
	if !ok {
		return
	}
	if req.At.IsZero() {
		fail(w, http.StatusBadRequest, "at is required: the time whose state to restore (RFC 3339)")
		return
	}
	d.step() // decide on the current state, not the last tick's
	now := time.Now()
	act, was, no := d.restoreAction(req.At, now)
	if no != nil {
		fail(w, no.code, no.msg)
		return
	}
	at, updated := req.At.UTC(), now.UTC()
	st := RestoreStatus{Phase: RestoreWaiting, At: &at, StateAt: was, Action: act, By: by,
		Reason: clean(req.Reason), Updated: &updated, DryRun: req.DryRun, grace: max(grace, d.cfg.Restore.Grace)}
	if act == "" {
		st.Phase = RestoreNothing
		reply(w, http.StatusOK, st)
		return
	}
	if req.DryRun {
		st.Detail = d.waitingFor()
		reply(w, http.StatusOK, st)
		return
	}
	d.restoreMu.Lock()
	started := !d.restore.active()
	if started { // else one at a time: the caller joins the running one
		d.restore = st
	}
	d.restoreMu.Unlock()
	if started {
		d.log.Info("restore requested", "at", at.Format(time.RFC3339), "action", act, "by", by)
		d.stepRestore(now)
	}
	reply(w, http.StatusAccepted, d.restoreStatus())
}

func (d *Daemon) deleteRestore(w http.ResponseWriter, r *http.Request) {
	if _, remote := remoteName(r); !remote {
		if err := d.mayOverride(r); err != nil {
			fail(w, http.StatusForbidden, err.Error())
			return
		}
	}
	if !d.cancelRestore("cancelled by request") {
		fail(w, http.StatusConflict, "no restore is waiting or pending")
		return
	}
	reply(w, http.StatusOK, d.restoreStatus())
}

func (d *Daemon) restoreStatus() RestoreStatus {
	d.restoreMu.Lock()
	defer d.restoreMu.Unlock()
	if d.restore.Phase == "" {
		return RestoreStatus{Phase: RestoreNone}
	}
	return d.restore
}

// waitingFor lists the workloads a restore waits for; "" = none.
func (d *Daemon) waitingFor() string {
	var tags []string
	for _, l := range d.reg.Leases() {
		tags = append(tags, clean(l.Tag))
	}
	if len(tags) == 0 {
		return ""
	}
	return "workloads: " + strings.Join(tags, ", ")
}

// setRestore changes the restore if it's still in phase from. Pointers in
// it are replaced, never written through: copies are handed out.
func (d *Daemon) setRestore(from RestorePhase, change func(*RestoreStatus)) bool {
	d.restoreMu.Lock()
	defer d.restoreMu.Unlock()
	if d.restore.Phase != from {
		return false
	}
	now := time.Now().UTC()
	change(&d.restore)
	d.restore.Updated = &now
	return true
}

// cancelRestore stops a restore that hasn't acted yet.
func (d *Daemon) cancelRestore(why string) bool {
	cancel := func(s *RestoreStatus) { s.Phase, s.ActsAt, s.Detail = RestoreCancelled, nil, why }
	warned := d.setRestore(RestorePending, cancel)
	if !warned && !d.setRestore(RestoreWaiting, cancel) {
		return false
	}
	d.log.Info("restore cancelled", "why", why)
	d.publishRestore("restore.cancelled")
	if warned {
		_ = d.notifyAgents("Staying on", "This machine keeps running: "+why+".")
	}
	return true
}

// stepRestore runs after every tick. It checks everything again, so
// whatever happened since the request, or since the warning, stops it.
func (d *Daemon) stepRestore(now time.Time) {
	st := d.restoreStatus()
	switch st.Phase {
	case RestoreWaiting, RestorePending:
	case RestoreExecuting:
		if st.Action == power.ActShutdown && now.Sub(*st.Updated) > shutdownMax {
			d.failRestore(fmt.Sprintf("still running %s after the shutdown was accepted: a program holds it up, and it may still go down once that ends", shutdownMax))
		}
		return
	default:
		return
	}
	act, _, no := d.restoreAction(*st.At, now)
	switch {
	case no != nil:
		d.cancelRestore(no.msg)
		return
	case act == "":
		d.cancelRestore("the history changed")
		return
	case act != st.Action:
		// Windows tells sleep from hibernation and Fast Startup a bit late.
		d.setRestore(st.Phase, func(s *RestoreStatus) { s.Action = act })
		st.Action = act
	}
	jobs := d.waitingFor()
	switch {
	case jobs != "":
		// Also from pending: a job that starts during the warning restarts it.
		first := st.Phase == RestorePending || st.Detail == ""
		if d.setRestore(st.Phase, func(s *RestoreStatus) { s.Phase, s.ActsAt, s.Detail = RestoreWaiting, nil, jobs }) && first {
			d.publishRestore("restore.waiting")
		}
	case st.Phase == RestoreWaiting:
		at := now.Add(st.grace).UTC()
		if d.setRestore(RestoreWaiting, func(s *RestoreStatus) { s.Phase, s.ActsAt, s.Detail = RestorePending, &at, "" }) {
			d.log.Info("restore pending", "action", act, "in", st.grace)
			d.publishRestore("restore.pending")
			d.warnRestore(st)
		}
	case !now.Before(*st.ActsAt):
		if d.beginRestore() {
			d.log.Info("restoring", "action", act, "state", st.StateAt, "at", st.At.Format(time.RFC3339))
			d.publishRestore("restore.executing")
			go d.act(act, st.Reason) // going to sleep can block until the wake
		}
	}
}

// beginRestore moves from pending to executing unless a workload came up:
// addLease takes the same lock.
func (d *Daemon) beginRestore() bool {
	d.restoreMu.Lock()
	defer d.restoreMu.Unlock()
	if d.restore.Phase != RestorePending || len(d.reg.Leases()) > 0 {
		return false
	}
	now := time.Now().UTC()
	d.restore.Phase, d.restore.ActsAt, d.restore.Detail, d.restore.Updated = RestoreExecuting, nil, "", &now
	return true
}

// retryRestore waits for an objection to go away; false = long enough.
func (d *Daemon) retryRestore(why string) bool {
	now := time.Now()
	again, first := now.Add(blockedRetry).UTC(), false
	if d.restoreStatus().blockedFor(now) > blockedMax {
		return false
	}
	ok := d.setRestore(RestoreExecuting, func(s *RestoreStatus) {
		if first = s.blockedSince.IsZero(); first {
			s.blockedSince = now
		}
		s.Phase, s.ActsAt, s.Detail = RestorePending, &again, why
	})
	if ok && first {
		d.log.Info("restore held up; trying again", "why", why, "for", blockedMax)
		d.publishRestore("restore.pending")
	}
	return ok
}

func (s RestoreStatus) blockedFor(now time.Time) time.Duration {
	if s.blockedSince.IsZero() {
		return 0
	}
	return now.Sub(s.blockedSince)
}

func (d *Daemon) act(a power.Action, reason string) {
	if reason == "" {
		reason = "used: back to the state before a job"
	}
	if err := d.powerDo(a, d.cfg.Restore.Force, reason); err != nil {
		var b *power.BlockedError
		if errors.As(err, &b) && d.retryRestore(b.Why) {
			return
		}
		d.failRestore(err.Error())
		return
	}
	if a != power.ActShutdown {
		d.setRestore(RestoreExecuting, func(s *RestoreStatus) { s.Phase = RestoreDone })
	}
}

func (d *Daemon) failRestore(why string) {
	if d.setRestore(RestoreExecuting, func(s *RestoreStatus) { s.Phase, s.Detail = RestoreFailed, why }) {
		d.log.Warn("restore failed", "err", why)
		d.publishRestore("restore.failed")
	}
}

// warnRestore tells everyone logged in, even with [notify] off: it's their
// chance to stop it.
func (d *Daemon) warnRestore(st RestoreStatus) {
	does, was := "goes to sleep", "asleep"
	switch st.Action {
	case power.ActShutdown:
		does, was = "shuts down", "off"
	case power.ActHibernate:
		does, was = "hibernates", "hibernated"
	case power.ActSleep:
	}
	body := fmt.Sprintf("It was %s before a job woke it. Any input keeps it on.", was)
	if st.Reason != "" {
		body += " (" + st.Reason + ")"
	}
	_ = d.notifyAgents(fmt.Sprintf("This machine %s in %s", does, st.grace), body)
}

// clean makes caller text safe to show and log: one line, bounded.
func clean(s string) string {
	s = strings.Map(func(r rune) rune {
		if !unicode.IsPrint(r) {
			return ' '
		}
		return r
	}, s)
	if r := []rune(s); len(r) > 200 {
		s = string(r[:200])
	}
	return strings.TrimSpace(s)
}
