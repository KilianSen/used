package daemon

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"testing"
	"time"

	"github.com/KilianSen/used/internal/apitoken"

	"github.com/KilianSen/used/internal/learn"
	"github.com/KilianSen/used/internal/presence"
	"github.com/KilianSen/used/internal/sense"
)

// The shadow model answers for sources on a break, and only advises.
func TestLearnedNow(t *testing.T) {
	d := systemDaemon(t, false)
	if d.learnedNow(Snapshot{}) != nil {
		t.Fatal("a guess without a model")
	}
	w := make([]float64, len(learn.Features))
	for j, f := range learn.Features {
		switch f {
		case "bias":
			w[j] = -1
		case sense.KindAudio:
			w[j] = 2
		}
	}
	d.learned = &learn.Model{Features: learn.Features, Weights: w, Breaks: 100}
	now := time.Now()
	snap := Snapshot{Sources: []Source{
		{Reading: sense.Reading{At: now, Idle: time.Hour, Source: sense.SourceNone}},                                                                      // sees nothing
		{Session: "1", Reading: sense.Reading{At: now, Idle: 10 * time.Second, Source: sense.SourceHID}, Status: presence.Status{State: presence.Active}}, // working
		{Session: "2", Reading: sense.Reading{At: now, Idle: 5 * time.Minute, Source: sense.SourceHID,
			Evidence: []sense.Evidence{{Kind: sense.KindAudio, PID: 3}}}, Status: presence.Status{State: presence.Present}},
	}}
	l := d.learnedNow(snap)
	if l == nil || !l.Enough || len(l.Guesses) != 1 {
		t.Fatalf("%+v", l)
	}
	g := l.Guesses[0]
	if g.Session != "2" || g.Back != 0.73 || len(g.Why) != 1 || g.Why[0].Feature != sense.KindAudio {
		t.Errorf("%+v", g)
	}
}

// The learned model comes from admin-only recordings: on the system daemon
// explain shows it to admins and the token only, never over TCP.
func TestExplainLearnedForAdminsOnly(t *testing.T) {
	d := systemDaemon(t, false)
	d.cfg.Record.Enabled = true
	d.learned = &learn.Model{Features: learn.Features, Weights: make([]float64, len(learn.Features)), Breaks: 100}
	explain := func(h http.Handler, peer Peer, header string) Explain {
		t.Helper()
		r := httptest.NewRequest(http.MethodGet, "/v1/explain", nil)
		r = r.WithContext(context.WithValue(r.Context(), peerKey{}, conn{peer: peer}))
		if header != "" {
			r.Header.Set("Authorization", "Bearer "+header)
		}
		w := httptest.NewRecorder()
		h.ServeHTTP(w, r)
		var ex Explain
		if err := json.Unmarshal(w.Body.Bytes(), &ex); err != nil || w.Code != http.StatusOK {
			t.Fatalf("%d %s", w.Code, w.Body)
		}
		return ex
	}
	user, admin := Peer{PID: 0, UID: 1234}, Peer{UID: 0, Admin: true}
	if ex := explain(d.routes(), user, ""); ex.Learned != nil || !ex.LearnedHidden {
		t.Errorf("user: %+v hidden=%v", ex.Learned, ex.LearnedHidden)
	}
	for name, ex := range map[string]Explain{
		"admin": explain(d.routes(), admin, ""),
		"token": explain(d.routes(), user, testToken),
	} {
		if ex.Learned == nil || ex.LearnedHidden {
			t.Errorf("%s: %+v hidden=%v", name, ex.Learned, ex.LearnedHidden)
		}
	}

	// Over TCP: a read token is no admin, nor is the admin token behind it.
	path := filepath.Join(t.TempDir(), "tokens.json")
	secret, err := apitoken.Create(path, "read", []apitoken.Scope{apitoken.Read}, time.Now())
	if err != nil {
		t.Fatal(err)
	}
	if ex := explain(d.remoteRoutes(apitoken.NewStore(path)), admin, secret); ex.Learned != nil || !ex.LearnedHidden {
		t.Errorf("TCP: %+v hidden=%v", ex.Learned, ex.LearnedHidden)
	}
	r := httptest.NewRequest(http.MethodGet, "/v1/explain", nil)
	r = r.WithContext(context.WithValue(r.Context(), peerKey{}, conn{peer: Peer{UID: -1}, remote: true}))
	r.Header.Set("Authorization", "Bearer "+testToken)
	if d.privileged(r) {
		t.Error("a request over TCP is privileged")
	}

	// Without recording there is nothing to hide.
	d.cfg.Record.Enabled = false
	if ex := explain(d.routes(), user, ""); ex.LearnedHidden {
		t.Error("hidden without recording")
	}

	// The per-user daemon's socket is its user's own.
	d.cfg.System, d.cfg.Record.Enabled = false, true
	if ex := explain(d.routes(), user, ""); ex.Learned == nil || ex.LearnedHidden {
		t.Errorf("per-user: %+v hidden=%v", ex.Learned, ex.LearnedHidden)
	}
}
