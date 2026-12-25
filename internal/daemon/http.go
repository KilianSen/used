package daemon

import (
	"encoding/json"
	"net/http"
	"time"

	"github.com/KilianSen/used/internal/history"
	"github.com/KilianSen/used/internal/workload"
)

// Explain is everything that went into the current decision.
type Explain struct {
	Snapshot
	Leases []workload.Lease `json:"leases"`
	Rules  []workload.Rule  `json:"rules"`
	Config any              `json:"config"`
	// Learned: the shadow model's estimates, with [record] on. Advice only.
	// On the system daemon for admins and the token only: the model is
	// made from recordings only they may read.
	Learned *Learned `json:"learned,omitempty"`
	// LearnedHidden: there may be a model, but this caller may not see it.
	LearnedHidden bool `json:"learned_hidden,omitempty"`
}

// LeaseRequest registers a workload. PID 0 means "the caller": the daemon
// uses the socket peer's PID, which is correct even from inside a container.
type LeaseRequest struct {
	Tag  string            `json:"tag"`
	PID  int               `json:"pid"`
	TTL  string            `json:"ttl,omitempty"`
	Meta map[string]string `json:"meta,omitempty"`
	// Detached: no process on this machine; ends on DELETE or after TTL.
	// Always so over TCP, where PID is ignored.
	Detached bool `json:"detached,omitempty"`
}

type OverrideRequest struct {
	Mode   string `json:"mode"` // hold | release | none
	For    string `json:"for,omitempty"`
	Sticky bool   `json:"sticky,omitempty"`
}

func (d *Daemon) routes() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("GET /v1/status", func(w http.ResponseWriter, r *http.Request) {
		reply(w, http.StatusOK, d.event("status", nil))
	})
	mux.HandleFunc("GET /v1/explain", func(w http.ResponseWriter, r *http.Request) {
		d.mu.RLock()
		snap := d.last
		d.mu.RUnlock()
		ex := Explain{Snapshot: snap, Leases: d.reg.Leases(), Rules: d.cfg.Ignore, Config: d.cfg.Presence}
		if !d.cfg.System || d.privileged(r) {
			ex.Learned = d.learnedNow(snap)
		} else {
			ex.LearnedHidden = d.cfg.Record.Enabled
		}
		reply(w, http.StatusOK, ex)
	})
	mux.HandleFunc("GET /v1/events", d.stream)
	mux.HandleFunc("POST /v1/agent", d.agentStream)
	mux.HandleFunc("GET /v1/history", func(w http.ResponseWriter, r *http.Request) {
		now := time.Now().UTC()
		since, err := history.ParseSince(r.URL.Query().Get("since"), now)
		if err != nil {
			fail(w, http.StatusBadRequest, err.Error())
			return
		}
		reply(w, http.StatusOK, d.hist.Query(since, now))
	})
	mux.HandleFunc("POST /v1/shutdown", func(w http.ResponseWriter, r *http.Request) {
		if d.cfg.System {
			// Every local user can reach the system socket; stopping the
			// service is for the service manager.
			fail(w, http.StatusForbidden, "this is the system daemon: stop it with the service manager (or `used uninstall --system`)")
			return
		}
		d.log.Info("shutdown requested")
		w.WriteHeader(http.StatusNoContent)
		go d.stop()
	})
	mux.HandleFunc("POST /v1/workloads", d.addLease)
	mux.HandleFunc("DELETE /v1/workloads/{id}", func(w http.ResponseWriter, r *http.Request) {
		l, ok := d.lease(w, r)
		if !ok {
			return
		}
		if l, ok = d.reg.Remove(l.ID); !ok {
			fail(w, http.StatusNotFound, "no such workload")
			return
		}
		d.publish("workload.ended", &l)
		w.WriteHeader(http.StatusNoContent)
	})
	mux.HandleFunc("PUT /v1/workloads/{id}", func(w http.ResponseWriter, r *http.Request) {
		l, ok := d.lease(w, r)
		if !ok {
			return
		}
		var req LeaseRequest
		ttl, ok := decode(w, r, &req, func() string { return req.TTL })
		if !ok {
			return
		}
		if l, ok = d.reg.Renew(l.ID, ttl); !ok {
			fail(w, http.StatusNotFound, "no such workload")
			return
		}
		reply(w, http.StatusOK, l)
	})
	mux.HandleFunc("GET /v1/restore", func(w http.ResponseWriter, r *http.Request) {
		reply(w, http.StatusOK, d.restoreStatus())
	})
	mux.HandleFunc("POST /v1/restore", d.postRestore)
	mux.HandleFunc("DELETE /v1/restore", d.deleteRestore)
	mux.HandleFunc("POST /v1/override", func(w http.ResponseWriter, r *http.Request) {
		if err := d.mayOverride(r); err != nil {
			fail(w, http.StatusForbidden, err.Error())
			return
		}
		var req OverrideRequest
		dur, ok := decode(w, r, &req, func() string { return req.For })
		if !ok {
			return
		}
		if err := d.engine.SetOverride(req.Mode, dur, req.Sticky); err != nil {
			fail(w, http.StatusBadRequest, err.Error())
			return
		}
		d.step() // apply now, not on the next tick
		d.publish("override.changed", nil)
		reply(w, http.StatusOK, d.event("status", nil))
	})
	return mux
}

// lease finds the workload in the path if the caller may change it, else it
// answers the request. A token sees only its own.
func (d *Daemon) lease(w http.ResponseWriter, r *http.Request) (workload.Lease, bool) {
	l, ok := d.reg.Get(r.PathValue("id"))
	name, remote := remoteName(r)
	if !ok || remote && (l.PID != 0 || l.Owner != name) {
		fail(w, http.StatusNotFound, "no such workload")
		return l, false
	}
	if !remote {
		if err := d.mayLease(r, l.PID); err != nil {
			fail(w, http.StatusForbidden, err.Error())
			return l, false
		}
	}
	return l, true
}

func (d *Daemon) addLease(w http.ResponseWriter, r *http.Request) {
	var req LeaseRequest
	ttl, ok := decode(w, r, &req, func() string { return req.TTL })
	if !ok {
		return
	}
	name, remote := remoteName(r)
	detached := remote || req.Detached
	switch {
	case detached:
		req.PID = 0
	case req.PID == 0:
		req.PID = peerPID(r.Context())
	}
	if !remote { // remote: the token's scope was checked
		if err := d.mayLease(r, req.PID); err != nil {
			fail(w, http.StatusForbidden, err.Error())
			return
		}
	}
	// Under the lock that starts the action: a job is either seen by it or
	// refused.
	d.restoreMu.Lock()
	if d.restore.Phase == RestoreExecuting {
		d.restoreMu.Unlock()
		fail(w, http.StatusServiceUnavailable, "this machine is going down")
		return
	}
	var l workload.Lease
	var err error
	if detached {
		l, err = d.reg.AddDetached(req.Tag, name, ttl, req.Meta)
	} else {
		l, err = d.reg.Add(req.Tag, req.PID, ttl, req.Meta)
	}
	d.restoreMu.Unlock()
	if err != nil {
		fail(w, http.StatusBadRequest, err.Error())
		return
	}
	d.log.Info("workload registered", "tag", l.Tag, "pid", l.PID, "expires", l.Expires.Format(time.RFC3339))
	d.publish("workload.started", &l)
	reply(w, http.StatusCreated, l)
}

// stream writes events as NDJSON until the client goes away.
func (d *Daemon) stream(w http.ResponseWriter, r *http.Request) {
	_ = http.NewResponseController(w).SetReadDeadline(time.Time{}) // the TCP server's is for requests
	ch, stop := d.bus.Subscribe(64)
	defer stop()
	w.Header().Set("Content-Type", "application/x-ndjson")
	flush := func() {
		if f, ok := w.(http.Flusher); ok {
			f.Flush()
		}
	}
	first, _ := json.Marshal(d.event("status", nil))
	_, _ = w.Write(append(first, '\n'))
	flush()
	for {
		select {
		case <-r.Context().Done():
			return
		case m, ok := <-ch:
			if !ok {
				return
			}
			if c := connFrom(r.Context()); c.remote && !c.valid() {
				return // the token was revoked meanwhile
			}
			if _, err := w.Write(append(m.Body, '\n')); err != nil {
				return
			}
			flush()
		}
	}
}

// decode reads a JSON body and parses the duration field it points at.
func decode(w http.ResponseWriter, r *http.Request, v any, dur func() string) (time.Duration, bool) {
	r.Body = http.MaxBytesReader(w, r.Body, maxBody) // any local user can send this
	if err := json.NewDecoder(r.Body).Decode(v); err != nil {
		fail(w, http.StatusBadRequest, "bad json: "+err.Error())
		return 0, false
	}
	if dur() == "" {
		return 0, true
	}
	d, err := time.ParseDuration(dur())
	if err != nil {
		fail(w, http.StatusBadRequest, err.Error())
		return 0, false
	}
	return d, true
}

// maxBody bounds request bodies (leases, overrides): they're tiny.
const maxBody = 64 << 10

func reply(w http.ResponseWriter, code int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(code)
	_ = json.NewEncoder(w).Encode(v)
}

func fail(w http.ResponseWriter, code int, msg string) {
	reply(w, code, map[string]string{"error": msg})
}
