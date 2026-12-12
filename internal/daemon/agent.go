package daemon

import (
	"bufio"
	"encoding/json"
	"net/http"

	"github.com/KilianSen/used/internal/osession"
	"github.com/KilianSen/used/internal/sense"
)

// AgentMsg is one NDJSON line a session agent sends on POST /v1/agent: a
// reading every second, and "bye" when it exits on purpose (logout,
// shutdown). A stream that ends without "bye" while the session still
// exists is reported as agent.lost.
type AgentMsg struct {
	Reading *sense.Reading `json:"reading,omitempty"`
	Bye     bool           `json:"bye,omitempty"`
}

// agentStream accepts readings for the caller's own session only: the
// session is looked up from the peer PID the OS reports, and on unix the
// peer must be that session's user.
func (d *Daemon) agentStream(w http.ResponseWriter, r *http.Request) {
	if !d.cfg.System {
		fail(w, http.StatusNotFound, "session agents connect to the system daemon (`used install --system`)")
		return
	}
	peer := peerFrom(r.Context())
	info, ok := osession.OfPID(peer.PID)
	if !ok {
		fail(w, http.StatusForbidden, "caller is not in an interactive session")
		return
	}
	if info.UID >= 0 && peer.UID != info.UID && !peer.Admin {
		fail(w, http.StatusForbidden, "an agent must run as its session's user")
		return
	}
	gen := d.engine.AgentConnect(info)
	d.log.Info("agent connected", "session", info.ID, "pid", peer.PID, "remote", info.Remote)

	clean := false
	sc := bufio.NewScanner(r.Body)
	sc.Buffer(make([]byte, 0, 64<<10), 1<<20)
	for sc.Scan() {
		var m AgentMsg
		if json.Unmarshal(sc.Bytes(), &m) != nil {
			continue
		}
		if m.Bye {
			clean = true
			break
		}
		if m.Reading != nil {
			d.engine.AgentReading(info.ID, gen, *m.Reading)
		}
	}
	if d.engine.AgentGone(info.ID, gen) {
		if clean {
			d.log.Info("agent disconnected", "session", info.ID)
		} else {
			d.agentLost(info, "disconnected")
		}
	}
	w.WriteHeader(http.StatusNoContent)
}

// agentLost publishes agent.lost, unless the session itself is gone (a
// logout kills the agent without a goodbye).
func (d *Daemon) agentLost(info osession.Info, why string) {
	if !osession.Alive(info.ID) {
		d.log.Info("agent gone with its session", "session", info.ID)
		return
	}
	d.log.Warn("agent lost", "session", info.ID, "why", why)
	d.publishEv("agent.lost", nil, &SessionRef{ID: info.ID, UserHash: d.engine.hash(info.User)})
}
