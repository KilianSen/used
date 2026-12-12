package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"os"
	"os/signal"
	"syscall"
	"time"

	"github.com/KilianSen/used/internal/config"
	"github.com/KilianSen/used/internal/daemon"
	"github.com/KilianSen/used/internal/sense"
)

// giveUp: with no system daemon for this long the agent exits (e.g. after
// `used uninstall --system`). launchd or the Windows service start it again
// if a daemon comes back; on Linux the next login does.
const giveUp = 10 * time.Minute

// reexecEnv marks an agent that already restarted for a version mismatch,
// so a mismatch that a restart can't fix doesn't loop.
const reexecEnv = "USED_AGENT_REEXEC"

// cmdAgent runs in a login session and streams what it sees there (input,
// lock, fullscreen, audio) to the system daemon, which can't see inside
// sessions itself.
func cmdAgent(cfg config.Config, args []string) error {
	fs := flags("agent")
	_ = fs.Parse(args)
	log := slog.New(slog.NewTextHandler(os.Stderr, nil))

	probe, err := sense.New(sense.Options{})
	if err != nil {
		return err
	}
	defer probe.Close()

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	sys := cfg
	sys.System, sys.Socket = true, "" // the system daemon's endpoint only
	c := dial(sys)

	failingSince := time.Time{}
	backoff := time.Second
	for {
		connected, err := streamReadings(ctx, c, probe)
		if ctx.Err() != nil {
			return nil
		}
		var se *statusErr
		if errors.As(err, &se) {
			switch se.code {
			case daemon.AgentDuplicate: // this session already has an agent
				log.Info("another agent reports this session; exiting")
				return nil
			case daemon.AgentOutdated: // the daemon was updated; we're the old binary
				if os.Getenv(reexecEnv) != "" {
					return err
				}
				log.Info("daemon was updated; restarting from the current binary")
				return restartAgent()
			case http.StatusGone: // dropped after a stall: reconnect now
				continue
			}
		}
		if connected {
			failingSince, backoff = time.Time{}, time.Second
		} else if failingSince.IsZero() {
			failingSince = time.Now()
		}
		if !failingSince.IsZero() && time.Since(failingSince) > giveUp {
			return fmt.Errorf("no system daemon at %s: %w", config.SystemSocket(), err)
		}
		log.Warn("not connected to the system daemon", "err", err, "retry_in", backoff)
		select {
		case <-ctx.Done():
			return nil
		case <-time.After(backoff):
		}
		backoff = min(backoff*2, 30*time.Second)
	}
}

// streamReadings sends a reading every second until ctx ends (then "bye")
// or the daemon goes away. connected reports whether the stream lasted long
// enough to count as a working connection.
func streamReadings(ctx context.Context, c *client, probe sense.Probe) (connected bool, err error) {
	start := time.Now()
	defer func() { connected = time.Since(start) > 5*time.Second }()
	pr, pw := io.Pipe()
	done := make(chan error, 1)
	go func() {
		resp, err := c.sendBody("POST", "/v1/agent", pr, daemon.VersionHeader, version)
		if err == nil {
			resp.Body.Close()
		}
		pr.CloseWithError(errors.New("daemon closed the stream"))
		done <- err
	}()
	enc := json.NewEncoder(pw)
	tick := time.NewTicker(time.Second)
	defer tick.Stop()
	for {
		r, rerr := probe.Read()
		if rerr == nil {
			if err := enc.Encode(daemon.AgentMsg{Reading: &r}); err != nil {
				pw.Close()
				return false, <-done
			}
		}
		select {
		case <-ctx.Done():
			_ = enc.Encode(daemon.AgentMsg{Bye: true})
			pw.Close()
			<-done
			return false, nil
		case err := <-done:
			pw.Close()
			if err == nil {
				err = errors.New("daemon ended the stream")
			}
			return false, err
		case <-tick.C:
		}
	}
}
