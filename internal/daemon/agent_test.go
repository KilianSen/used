package daemon

import (
	"bufio"
	"context"
	"encoding/json"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/KilianSen/used/internal/osession"
	"github.com/KilianSen/used/internal/sense"
)

// An agent gets its options first, then notifications on the same request.
func TestAgentStreamTwoWay(t *testing.T) {
	d := systemDaemon(t, false)
	d.cfg.Presence.LinuxRawInput = true
	srv := httptest.NewUnstartedServer(d.routes())
	srv.EnableHTTP2 = false
	srv.Config.ConnContext = func(ctx context.Context, _ net.Conn) context.Context {
		return context.WithValue(ctx, peerKey{}, conn{
			peer: Peer{PID: 1, UID: -1}, session: osession.Info{ID: "s1", User: "u", UID: -1}, inSession: true,
		})
	}
	srv.Start()
	defer srv.Close()

	pr, pw := io.Pipe()
	defer pw.Close()
	req, _ := http.NewRequest(http.MethodPost, srv.URL+"/v1/agent", pr)
	req.Header.Set(VersionHeader, Version)
	go func() {
		enc := json.NewEncoder(pw)
		for range 50 {
			if enc.Encode(AgentMsg{Reading: &sense.Reading{Source: sense.SourceHID}}) != nil {
				return
			}
			time.Sleep(50 * time.Millisecond)
		}
	}()
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("status %d", resp.StatusCode)
	}
	lines := bufio.NewScanner(resp.Body)
	next := func() DaemonMsg {
		t.Helper()
		if !lines.Scan() {
			t.Fatalf("stream ended: %v", lines.Err())
		}
		var m DaemonMsg
		if err := json.Unmarshal(lines.Bytes(), &m); err != nil {
			t.Fatal(err)
		}
		return m
	}
	if m := next(); m.Options == nil || !m.Options.LinuxRawInput {
		t.Fatalf("first message: %+v", m)
	}
	_ = d.notifyAgents("Welcome back", "a job is running here")
	if m := next(); m.Notify == nil || m.Notify.Title != "Welcome back" {
		t.Fatalf("notification: %+v", m)
	}
	if !d.engine.HasAgent("s1") {
		t.Fatal("agent not registered")
	}
}
