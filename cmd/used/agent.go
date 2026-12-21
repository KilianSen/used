package main

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"os"
	"os/signal"
	"syscall"
	"time"

	"github.com/KilianSen/used/internal/config"
	"github.com/KilianSen/used/internal/daemon"
	"github.com/KilianSen/used/internal/notify"
	"github.com/KilianSen/used/internal/sense"
)

// reexecEnv marks an agent that already restarted for a version mismatch,
// so a mismatch that a restart can't fix doesn't loop.
const reexecEnv = "USED_AGENT_REEXEC"

// refusedRetry: how often an agent the daemon won't take (a session in the
// background on macOS, …) asks again. It never gives up: the session may
// come to the front, and nothing would start a new agent then.
const refusedRetry = time.Minute

// cmdAgent runs in a login session and streams what it sees there (input,
// lock, fullscreen, audio) to the system daemon, which can't see inside
// sessions itself. The daemon answers on the same request with the probe
// options and with notifications to show here. The agent runs until its
// session ends or uninstall stops it; when the daemon is away it keeps
// retrying.
func cmdAgent(cfg config.Config, args []string) error {
	fs := flags("agent")
	_ = fs.Parse(args)
	log := slog.New(slog.NewTextHandler(os.Stderr, nil))

	a := &agentState{log: log}
	if err := a.setOptions(daemon.AgentOptions{}); err != nil {
		return err
	}
	defer a.probe.Close()

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	sys := cfg
	sys.System, sys.Socket = true, "" // the system daemon's endpoint only
	c := dial(sys)

	backoff := time.Second
	for {
		connected, err := a.stream(ctx, c)
		if ctx.Err() != nil {
			return nil
		}
		wait := backoff
		var se *statusErr
		switch {
		case errors.As(err, &se) && se.code == daemon.AgentDuplicate:
			log.Info("another agent reports this session; exiting")
			return nil
		case errors.As(err, &se) && se.code == daemon.AgentOutdated:
			if os.Getenv(reexecEnv) != "" {
				return err
			}
			log.Info("daemon was updated; restarting from the current binary")
			return restartAgent()
		case errors.As(err, &se) && se.code == http.StatusForbidden:
			wait = refusedRetry // e.g. not the session on the console
		case err == nil: // the daemon asked us to reconnect
			wait = 0
		}
		if connected {
			backoff = time.Second
		} else {
			backoff = min(backoff*2, time.Minute)
		}
		if wait > 0 {
			log.Warn("not connected to the system daemon", "err", err, "retry_in", wait)
		}
		select {
		case <-ctx.Done():
			return nil
		case <-time.After(wait):
		}
	}
}

type agentState struct {
	log   *slog.Logger
	probe sense.Probe
	opts  daemon.AgentOptions
}

// setOptions (re)creates the probe when the daemon's options change it.
func (a *agentState) setOptions(o daemon.AgentOptions) error {
	if a.probe != nil && o == a.opts {
		return nil
	}
	p, err := sense.New(sense.Options{RawInput: o.LinuxRawInput})
	if err != nil {
		return err
	}
	if a.probe != nil {
		a.probe.Close()
	}
	a.probe, a.opts = p, o
	return nil
}

// stream sends a reading every second until ctx ends (then "bye") or the
// stream ends, and handles what the daemon sends back. err is nil when the
// daemon asked for a reconnect. connected reports whether the stream lasted
// long enough to count as a working connection.
func (a *agentState) stream(ctx context.Context, c *client) (connected bool, err error) {
	start := time.Now()
	defer func() { connected = time.Since(start) > 5*time.Second }()
	pr, pw := io.Pipe()
	defer pw.Close()
	opts := make(chan daemon.AgentOptions, 1)
	done := make(chan error, 1)
	go func() {
		resp, err := c.sendBody("POST", "/v1/agent", pr, daemon.VersionHeader, version)
		if err == nil {
			err = a.read(resp.Body, opts)
			resp.Body.Close()
		}
		pr.CloseWithError(errors.New("stream ended"))
		done <- err
	}()
	enc := json.NewEncoder(pw)
	tick := time.NewTicker(time.Second)
	defer tick.Stop()
	for {
		if r, rerr := a.probe.Read(); rerr == nil {
			if enc.Encode(daemon.AgentMsg{Reading: &r}) != nil {
				return false, <-done
			}
		}
		select {
		case <-ctx.Done():
			_ = enc.Encode(daemon.AgentMsg{Bye: true})
			pw.Close()
			<-done //nolint:errcheck // over either way
			return false, nil
		case err := <-done:
			return false, err
		case o := <-opts:
			if err := a.setOptions(o); err != nil {
				a.log.Warn("probe options", "err", err)
			}
		case <-tick.C:
		}
	}
}

// read handles the daemon's lines until the stream ends. nil = the daemon
// asked us to reconnect; an error otherwise.
func (a *agentState) read(body io.Reader, opts chan<- daemon.AgentOptions) error {
	sc := bufio.NewScanner(body)
	for sc.Scan() {
		var m daemon.DaemonMsg
		if json.Unmarshal(sc.Bytes(), &m) != nil {
			continue
		}
		switch {
		case m.Reconnect:
			return nil
		case m.Options != nil:
			select {
			case opts <- *m.Options:
			default:
			}
		case m.Notify != nil:
			if err := notify.Show(m.Notify.Title, m.Notify.Body); err != nil {
				a.log.Warn("notification", "err", err)
			}
		}
	}
	if err := sc.Err(); err != nil {
		return err
	}
	return errors.New("the daemon ended the stream")
}
