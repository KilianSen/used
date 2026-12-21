package daemon

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/KilianSen/used/internal/apitoken"
	"github.com/KilianSen/used/internal/history"
	"github.com/KilianSen/used/internal/osession"
	"github.com/KilianSen/used/internal/power"
	"github.com/KilianSen/used/internal/presence"
	"github.com/KilianSen/used/internal/sense"
)

// restoreDaemon was off (or asleep) from two hours ago until an hour ago.
func restoreDaemon(t *testing.T, was presence.State) (d *Daemon, did chan power.Action) {
	t.Helper()
	d = systemDaemon(t, false)
	d.cfg.Restore.Allow = []string{"shutdown", "sleep"}
	d.cfg.Restore.Grace = time.Minute
	d.cfg.Restore.MaxAge = 24 * time.Hour
	did = make(chan power.Action, 1)
	d.powerCan = func(power.Action) error { return nil }
	d.powerDo = func(a power.Action, _ bool, _ string) error { did <- a; return nil }
	d.step()
	from := time.Now().Add(-2 * time.Hour)
	d.hist.Slept(from, from.Add(time.Hour), presence.Unused)
	if was != history.Asleep {
		d.hist.AmendSleep(from, was, "test")
	}
	return d, did
}

func restoreAt(ago time.Duration, more string) string {
	return `{"at":"` + time.Now().Add(-ago).UTC().Format(time.RFC3339) + `"` + more + `}`
}

var (
	admin = Peer{UID: 0, Admin: true}
	wake  = 65 * time.Minute // 5 min before it came up: the wake packet
)

func probeOf(d *Daemon) *fakeProbe {
	return d.engine.probe.(*fakeProbe) //nolint:forcetypeassert // systemDaemon made it
}

// someoneTypes makes the next tick see fresh input.
func someoneTypes(d *Daemon) {
	p := probeOf(d)
	*p.now = p.now.Add(time.Second)
	p.r = sense.Reading{Source: sense.SourceHID}
}

func none(t *testing.T, did chan power.Action) {
	t.Helper()
	select {
	case a := <-did:
		t.Fatalf("did %s", a)
	case <-time.After(50 * time.Millisecond):
	}
}

func TestRestoreActs(t *testing.T) {
	for was, want := range map[presence.State]power.Action{
		history.Off: power.ActShutdown, history.Asleep: power.ActSleep, history.Hibernated: power.ActHibernate,
	} {
		d, did := restoreDaemon(t, was)
		if got := call(d, admin, "POST", "/v1/restore", restoreAt(wake, `,"grace":"5s"`), ""); got != http.StatusAccepted {
			t.Fatalf("%s: %d", was, got)
		}
		st := d.restoreStatus()
		if st.Phase != RestorePending || st.Action != want || time.Until(*st.ActsAt) < 50*time.Second {
			t.Fatalf("%s: want a pending %s with the configured grace, got %+v", was, want, st)
		}
		d.stepRestore(time.Now().Add(30 * time.Second))
		none(t, did)
		d.stepRestore(time.Now().Add(61 * time.Second))
		select {
		case a := <-did:
			if a != want {
				t.Fatalf("%s: did %s", was, a)
			}
		case <-time.After(2 * time.Second):
			t.Fatalf("%s: nothing done", was)
		}
	}
}

func TestRestoreRefuses(t *testing.T) {
	stranger := Peer{PID: 0, UID: 1234}
	for _, c := range []struct {
		name  string
		prep  func(*Daemon)
		peer  Peer
		body  string
		token string
		want  int
		phase RestorePhase
	}{
		{"not an admin", nil, stranger, restoreAt(wake, ""), "", http.StatusForbidden, RestoreNone},
		{"admin token", nil, stranger, restoreAt(wake, ""), testToken, http.StatusAccepted, RestorePending},
		{"no time", nil, admin, `{}`, "", http.StatusBadRequest, RestoreNone},
		{"it was running then", nil, admin, restoreAt(30*time.Minute, ""), "", http.StatusOK, RestoreNone},
		{"dry run", nil, admin, restoreAt(wake, `,"dry_run":true`), "", http.StatusOK, RestoreNone},
		{"before the history", nil, admin, restoreAt(365*24*time.Hour, ""), "", http.StatusConflict, RestoreNone},
		{"in the future", nil, admin, restoreAt(-time.Hour, ""), "", http.StatusConflict, RestoreNone},
		{"in use now", someoneTypes, admin, restoreAt(wake, ""), "", http.StatusConflict, RestoreNone},
		{"used since", func(d *Daemon) {
			at := time.Now().Add(-20 * time.Minute)
			d.hist.Record(history.Transition{At: at, To: presence.Active})
			d.hist.Record(history.Transition{At: at.Add(time.Minute), To: presence.Unused})
		}, admin, restoreAt(wake, ""), "", http.StatusConflict, RestoreNone},
		{"unwatched since", func(d *Daemon) {
			at := time.Now().Add(-20 * time.Minute)
			d.hist.Record(history.Transition{At: at, To: history.Unknown})
			d.hist.Record(history.Transition{At: at.Add(time.Minute), To: presence.Unused})
		}, admin, restoreAt(wake, ""), "", http.StatusConflict, RestoreNone},
		{"not allowed", func(d *Daemon) { d.cfg.Restore.Allow = []string{"sleep"} }, admin, restoreAt(wake, ""), "", http.StatusForbidden, RestoreNone},
		{"not possible", func(d *Daemon) { d.powerCan = func(power.Action) error { return errors.New("no") } },
			admin, restoreAt(wake, ""), "", http.StatusConflict, RestoreNone},
		{"per-user daemon", func(d *Daemon) { d.cfg.System = false }, admin, restoreAt(wake, ""), "", http.StatusForbidden, RestoreNone},
	} {
		t.Run(c.name, func(t *testing.T) {
			d, did := restoreDaemon(t, history.Off)
			if c.prep != nil {
				c.prep(d)
			}
			if got := call(d, c.peer, "POST", "/v1/restore", c.body, c.token); got != c.want {
				t.Errorf("got %d, want %d", got, c.want)
			}
			if st := d.restoreStatus(); st.Phase != c.phase {
				t.Errorf("phase %s, want %s", st.Phase, c.phase)
			}
			none(t, did)
		})
	}
}

func TestRestoreCancelledByUse(t *testing.T) {
	d, did := restoreDaemon(t, history.Off)
	call(d, admin, "POST", "/v1/restore", restoreAt(wake, ""), "")
	someoneTypes(d)
	d.step()
	d.stepRestore(time.Now().Add(2 * time.Minute)) // even if the grace is over
	if st := d.restoreStatus(); st.Phase != RestoreCancelled || !strings.Contains(st.Detail, "used") {
		t.Fatalf("%+v", st)
	}
	none(t, did)
}

func TestRestoreCancelledBySleep(t *testing.T) {
	d, did := restoreDaemon(t, history.Asleep)
	call(d, admin, "POST", "/v1/restore", restoreAt(wake, ""), "")
	d.engine.slept = func() time.Duration { return time.Hour }
	d.step()
	d.stepRestore(time.Now().Add(2 * time.Minute))
	if st := d.restoreStatus(); st.Phase != RestoreCancelled {
		t.Fatalf("%+v", st)
	}
	none(t, did)
}

func TestRestoreCancelledByRequest(t *testing.T) {
	d, did := restoreDaemon(t, history.Off)
	if got := call(d, admin, "DELETE", "/v1/restore", "", ""); got != http.StatusConflict {
		t.Fatalf("nothing to cancel: %d", got)
	}
	call(d, admin, "POST", "/v1/restore", restoreAt(wake, ""), "")
	if got := call(d, Peer{UID: 1234}, "DELETE", "/v1/restore", "", ""); got != http.StatusForbidden {
		t.Fatalf("a stranger cancelled: %d", got)
	}
	if got := call(d, admin, "DELETE", "/v1/restore", "", ""); got != http.StatusOK {
		t.Fatalf("cancel: %d", got)
	}
	d.stepRestore(time.Now().Add(2 * time.Minute))
	none(t, did)
}

func TestRestoreWaitsForWorkloads(t *testing.T) {
	d, did := restoreDaemon(t, history.Off)
	add := func() string {
		l, err := d.reg.AddDetached("backup", "", time.Hour, nil)
		if err != nil {
			t.Fatal(err)
		}
		return l.ID
	}
	id := add()
	call(d, admin, "POST", "/v1/restore", restoreAt(wake, ""), "")
	if st := d.restoreStatus(); st.Phase != RestoreWaiting || !strings.Contains(st.Detail, "backup") {
		t.Fatalf("%+v", st)
	}
	d.reg.Remove(id)
	d.stepRestore(time.Now())
	if st := d.restoreStatus(); st.Phase != RestorePending {
		t.Fatalf("after the job: %+v", st)
	}
	id = add() // another job starts during the warning
	d.stepRestore(time.Now().Add(2 * time.Minute))
	if st := d.restoreStatus(); st.Phase != RestoreWaiting || st.ActsAt != nil {
		t.Fatalf("new job: %+v", st)
	}
	none(t, did)
	d.reg.Remove(id)
	d.stepRestore(time.Now())
	if st := d.restoreStatus(); st.Phase != RestorePending || time.Until(*st.ActsAt) < 50*time.Second {
		t.Fatalf("the warning must start over: %+v", st)
	}
}

func TestRestoreFails(t *testing.T) {
	d, _ := restoreDaemon(t, history.Off)
	d.powerDo = func(power.Action, bool, string) error { return errors.New("inhibited by apt") }
	call(d, admin, "POST", "/v1/restore", restoreAt(wake, ""), "")
	d.stepRestore(time.Now().Add(2 * time.Minute))
	for range 100 {
		if d.restoreStatus().Phase == RestoreFailed {
			break
		}
		time.Sleep(10 * time.Millisecond)
	}
	if st := d.restoreStatus(); st.Phase != RestoreFailed || st.Detail != "inhibited by apt" {
		t.Fatalf("%+v", st)
	}
	if got := call(d, admin, "POST", "/v1/restore", restoreAt(wake, ""), ""); got != http.StatusAccepted {
		t.Fatalf("retry: %d", got)
	}
}

func TestRestoreBlindSession(t *testing.T) {
	if runtime.GOOS != "windows" {
		t.Skip("only Windows needs an agent to see input")
	}
	d, _ := restoreDaemon(t, history.Off)
	d.sessions = func() []osession.Info { return []osession.Info{{ID: "7"}} }
	if got := call(d, admin, "POST", "/v1/restore", restoreAt(wake, ""), ""); got != http.StatusConflict {
		t.Fatalf("session without an agent: %d", got)
	}
	// It got its agent only after a long while: still not vouched for.
	now := time.Now()
	d.watchBlind(now.Add(-10 * time.Minute))
	d.watchBlind(now.Add(-5 * time.Minute))
	d.sessions = nil
	d.watchBlind(now)
	if got := call(d, admin, "POST", "/v1/restore", restoreAt(wake, ""), ""); got != http.StatusConflict {
		t.Fatalf("session was without an agent: %d", got)
	}
}

func TestRemoteScopes(t *testing.T) {
	path := filepath.Join(t.TempDir(), "tokens.json")
	d, _ := restoreDaemon(t, history.Off)
	h := d.remoteRoutes(apitoken.NewStore(path))
	token := func(name string, s ...apitoken.Scope) string {
		secret, err := apitoken.Create(path, name, s, time.Now())
		if err != nil {
			t.Fatal(err)
		}
		return secret
	}
	do := func(secret, method, path, body string) *httptest.ResponseRecorder {
		r := httptest.NewRequest(method, path, strings.NewReader(body))
		if secret != "" {
			r.Header.Set("Authorization", "Bearer "+secret)
		}
		w := httptest.NewRecorder()
		h.ServeHTTP(w, r)
		return w
	}
	read, jobs := token("read", apitoken.Read), token("jobs", apitoken.Workloads)
	jobs2, restore := token("jobs2", apitoken.Workloads), token("restore", apitoken.Restore)

	for _, c := range []struct {
		name, secret, method, path, body string
		want                             int
	}{
		{"no token", "", "GET", "/v1/status", "", 401},
		{"admin token isn't for TCP", testToken, "GET", "/v1/status", "", 401},
		{"read", read, "GET", "/v1/history", "", 200},
		{"read can't restore", read, "POST", "/v1/restore", restoreAt(wake, ""), 403},
		{"read can't register", read, "POST", "/v1/workloads", `{"tag":"x"}`, 403},
		{"workloads can't read", jobs, "GET", "/v1/history", "", 403},
		{"restore can't register", restore, "POST", "/v1/workloads", `{"tag":"x"}`, 403},
		{"restore", restore, "POST", "/v1/restore", restoreAt(wake, `,"dry_run":true`), 200},
		{"override", restore, "POST", "/v1/override", `{"mode":"release"}`, 403},
		{"agent", read, "POST", "/v1/agent", "", 403},
		{"daemon shutdown", restore, "POST", "/v1/shutdown", "", 403},
		{"odd path", read, "GET", "/v1//override", "", 403},
		{"lease without a tag", jobs, "POST", "/v1/workloads", `{}`, 400},
	} {
		if w := do(c.secret, c.method, c.path, c.body); w.Code != c.want {
			t.Errorf("%s: got %d, want %d (%s)", c.name, w.Code, c.want, w.Body)
		}
	}

	// A token's workload has no process, whatever PID it claims, and is its own.
	w := do(jobs, "POST", "/v1/workloads", `{"tag":"job","pid":4,"ttl":"1m"}`)
	var l struct {
		ID      string
		PID     int
		Owner   string
		Expires time.Time
	}
	if err := json.Unmarshal(w.Body.Bytes(), &l); err != nil || w.Code != 201 || l.PID != 0 || l.Owner != "jobs" {
		t.Fatalf("register: %d %s", w.Code, w.Body)
	}
	if ended := d.reg.Prune(time.Now(), func(int) bool { return false }); len(ended) != 0 {
		t.Fatal("a detached workload ended with no process")
	}
	if w := do(jobs, "PUT", "/v1/workloads/"+l.ID, `{"ttl":"1h"}`); w.Code != 200 {
		t.Fatalf("renew: %d", w.Code)
	}
	if got := d.reg.Leases()[0]; time.Until(got.Expires) < 50*time.Minute {
		t.Fatalf("not renewed: %v", got.Expires)
	}
	if w := do(jobs2, "DELETE", "/v1/workloads/"+l.ID, ""); w.Code != 404 {
		t.Fatalf("another token's workload: %d", w.Code)
	}
	if w := do(jobs, "DELETE", "/v1/workloads/"+l.ID, ""); w.Code != 204 {
		t.Fatalf("end: %d", w.Code)
	}
}

// The real listener, on loopback: plain HTTP, token needed, stops with ctx.
func TestListenRemote(t *testing.T) {
	d, _ := restoreDaemon(t, history.Off)
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() {
		done <- d.listenRemote(ctx, d.remoteRoutes(apitoken.NewStore(filepath.Join(t.TempDir(), "none"))), "127.0.0.1:0")
	}()
	time.Sleep(50 * time.Millisecond)
	cancel()
	select {
	case <-done: //nolint:errcheck // any end will do
	case <-time.After(5 * time.Second):
		t.Fatal("the listener outlived its context")
	}
}

// Input that doesn't count as use (RDP, a sticky release) still means that
// someone is there: it stops a pending restore and prevents a later one.
func TestRestoreStoppedByIgnoredInput(t *testing.T) {
	for name, prep := range map[string]func(*Daemon){
		"remote session": func(d *Daemon) {
			someoneTypes(d)
			probeOf(d).r.Remote = true
		},
		"sticky release": func(d *Daemon) {
			_ = d.engine.SetOverride("release", 0, true)
			someoneTypes(d)
		},
	} {
		d, did := restoreDaemon(t, history.Off)
		call(d, admin, "POST", "/v1/restore", restoreAt(wake, ""), "")
		prep(d)
		d.step()
		if d.last.Status.State != presence.Unused {
			t.Fatalf("%s: %s", name, d.last.Status.State)
		}
		d.stepRestore(time.Now().Add(2 * time.Minute))
		if st := d.restoreStatus(); st.Phase != RestoreCancelled {
			t.Errorf("%s: %+v", name, st)
		}
		if got := call(d, admin, "POST", "/v1/restore", restoreAt(wake, ""), ""); got != http.StatusConflict {
			t.Errorf("%s: asked again: %d", name, got)
		}
		none(t, did)
	}
}

// Off at some time long before it came up, or too long ago: not a wake the
// caller can mean.
func TestRestoreOnlyRecentWake(t *testing.T) {
	d, did := restoreDaemon(t, history.Off)
	if got := call(d, admin, "POST", "/v1/restore", restoreAt(110*time.Minute, ""), ""); got != http.StatusConflict {
		t.Errorf("came up 50 min later: %d", got)
	}
	d.cfg.Restore.MaxAge = time.Hour
	if got := call(d, admin, "POST", "/v1/restore", restoreAt(wake, ""), ""); got != http.StatusConflict {
		t.Errorf("too long ago: %d", got)
	}
	none(t, did)
}

func TestRestoreRetriesWhenBlocked(t *testing.T) {
	d, _ := restoreDaemon(t, history.Asleep)
	tried := make(chan bool)
	d.powerDo = func(power.Action, bool, string) error {
		tried <- true
		return &power.BlockedError{Why: "music is playing"}
	}
	call(d, admin, "POST", "/v1/restore", restoreAt(wake, ""), "")
	wait := func(p RestorePhase) RestoreStatus {
		for range 200 {
			if st := d.restoreStatus(); st.Phase == p {
				return st
			}
			time.Sleep(5 * time.Millisecond)
		}
		t.Fatalf("not %s: %+v", p, d.restoreStatus())
		return RestoreStatus{}
	}
	d.stepRestore(time.Now().Add(2 * time.Minute))
	if _, err := d.reg.AddDetached("x", "", time.Hour, nil); err != nil {
		t.Fatal(err)
	}
	if got := call(d, admin, "POST", "/v1/workloads", `{"tag":"late","detached":true}`, ""); got != http.StatusServiceUnavailable {
		t.Fatalf("a job started on a machine going down: %d", got)
	}
	d.reg.Remove(d.reg.Leases()[0].ID)
	<-tried
	if st := wait(RestorePending); st.Detail != "music is playing" || st.ActsAt == nil {
		t.Fatalf("%+v", st)
	}
	d.restoreMu.Lock()
	d.restore.blockedSince = time.Now().Add(-blockedMax - time.Minute)
	d.restoreMu.Unlock()
	d.stepRestore(time.Now().Add(4 * time.Minute))
	<-tried
	wait(RestoreFailed)
}
