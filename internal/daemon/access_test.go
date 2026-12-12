package daemon

import (
	"context"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"strconv"
	"strings"
	"testing"

	"github.com/KilianSen/used/internal/bus"
	"github.com/KilianSen/used/internal/config"
	"github.com/KilianSen/used/internal/history"
	"github.com/KilianSen/used/internal/osession"
)

const testToken = "0123456789abcdef0123456789abcdef"

func systemDaemon(t *testing.T, allowUserLeases bool) *Daemon {
	t.Helper()
	e, _ := newTestEngine(t)
	cfg, _ := config.Default("")
	cfg.System = true
	cfg.Workloads.AllowUserLeases = allowUserLeases
	return &Daemon{cfg: cfg, log: slog.New(slog.DiscardHandler), engine: e, reg: e.reg,
		bus: bus.New(), hist: history.New(0), token: testToken}
}

func call(d *Daemon, peer Peer, method, path, body, token string) int {
	req := httptest.NewRequest(method, path, strings.NewReader(body))
	ci := conn{peer: peer} // as withPeer builds it at accept
	if peer.PID > 0 {
		ci.session, ci.inSession = osession.OfPID(peer.PID)
	}
	req = req.WithContext(context.WithValue(req.Context(), peerKey{}, ci))
	if token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}
	w := httptest.NewRecorder()
	d.routes().ServeHTTP(w, req)
	return w.Code
}

func TestSystemAccess(t *testing.T) {
	stranger := Peer{PID: 0, UID: 1234} // no session (e.g. a service account)
	admin := Peer{PID: os.Getpid(), UID: 0, Admin: true}
	self := Peer{PID: os.Getpid(), UID: 1234}
	hold := `{"mode":"hold","for":"1m"}`
	leaseSelf := `{"tag":"job","pid":` + strconv.Itoa(os.Getpid()) + `}`

	d := systemDaemon(t, false)
	for _, c := range []struct {
		name               string
		peer               Peer
		method, path, body string
		token              string
		want               int
	}{
		{"read is open", stranger, "GET", "/v1/history", "", "", http.StatusOK},
		{"override without session", stranger, "POST", "/v1/override", hold, "", http.StatusForbidden},
		{"override with token", stranger, "POST", "/v1/override", hold, testToken, http.StatusOK},
		{"override with wrong token", stranger, "POST", "/v1/override", hold, strings.Repeat("x", 32), http.StatusForbidden},
		{"override as admin", admin, "POST", "/v1/override", `{"mode":"none"}`, "", http.StatusOK},
		{"lease as user", self, "POST", "/v1/workloads", leaseSelf, "", http.StatusForbidden},
		{"lease as admin", admin, "POST", "/v1/workloads", leaseSelf, "", http.StatusCreated},
		{"lease with token", stranger, "POST", "/v1/workloads", leaseSelf, testToken, http.StatusCreated},
		{"shutdown even as admin", admin, "POST", "/v1/shutdown", "", "", http.StatusForbidden},
	} {
		if got := call(d, c.peer, c.method, c.path, c.body, c.token); got != c.want {
			t.Errorf("%s: got %d, want %d", c.name, got, c.want)
		}
	}

	d = systemDaemon(t, true) // allow_user_leases
	if got := call(d, self, "POST", "/v1/workloads", leaseSelf, ""); got != http.StatusCreated {
		t.Errorf("own lease with allow_user_leases: %d", got)
	}
	other := `{"tag":"x","pid":1}`
	if got := call(d, self, "POST", "/v1/workloads", other, ""); got != http.StatusForbidden {
		t.Errorf("someone else's pid with allow_user_leases: %d", got)
	}
	l := d.reg.Leases()[0]
	if got := call(d, Peer{PID: 999999, UID: 1}, "DELETE", "/v1/workloads/"+l.ID, "", ""); got != http.StatusForbidden {
		t.Errorf("deleting another process's lease: %d", got)
	}
	if got := call(d, self, "DELETE", "/v1/workloads/"+l.ID, "", ""); got != http.StatusNoContent {
		t.Errorf("deleting own lease: %d", got)
	}
}

func TestOverrideFromLoginSession(t *testing.T) {
	if _, ok := osession.OfPID(os.Getpid()); !ok {
		t.Skip("test isn't running in a login session")
	}
	d := systemDaemon(t, false)
	me := Peer{PID: os.Getpid(), UID: os.Getuid()}
	if got := call(d, me, "POST", "/v1/override", `{"mode":"hold"}`, ""); got != http.StatusOK {
		t.Errorf("hold from a login session: %d", got)
	}
}

func TestBodyLimit(t *testing.T) {
	d := systemDaemon(t, true)
	huge := `{"tag":"` + strings.Repeat("A", 2*maxBody) + `"}`
	if got := call(d, Peer{PID: os.Getpid(), UID: 1}, "POST", "/v1/workloads", huge, ""); got != http.StatusBadRequest {
		t.Fatalf("oversized body: %d, want 400", got)
	}
}
