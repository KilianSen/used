package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"os"
	"os/signal"
	"syscall"
	"time"

	"github.com/KilianSen/used/internal/config"
	"github.com/KilianSen/used/internal/daemon"
	"github.com/KilianSen/used/internal/sense"
)

// giveUp: with no system daemon for this long the agent exits. The session
// manager (systemd, launchd) or the Windows service starts it again.
const giveUp = time.Minute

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
		resp, err := c.sendBody("POST", "/v1/agent", pr)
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
