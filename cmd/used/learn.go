package main

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"time"

	"github.com/KilianSen/used/internal/config"
	"github.com/KilianSen/used/internal/daemon"
	"github.com/KilianSen/used/internal/history"
	"github.com/KilianSen/used/internal/install"
	"github.com/KilianSen/used/internal/learn"
	"github.com/KilianSen/used/internal/record"
)

const learnUsage = "usage: used learn eval [--dir D] [--json]"

// cmdLearn evaluates the fusion model on this machine's recordings
// ([record] enabled = true): would it have guessed better than how long the
// break had lasted and the time of day alone?
func cmdLearn(cfg config.Config, args []string) error {
	if len(args) == 0 || args[0] != "eval" {
		fmt.Fprintln(os.Stderr, learnUsage)
		return exitCode(2)
	}
	system := install.SystemInstalled()
	if system {
		if sys, err := config.LoadSystem(); err == nil {
			cfg = sys
		} else {
			fmt.Fprintf(os.Stderr, "can't read the system config (%v): using idle_after = %s from %s\n", err, cfg.Presence.IdleAfter, config.Path())
		}
	}
	def, err := daemon.RecordDir(system)
	if err != nil {
		return err
	}
	fl := flags("learn eval")
	dir := fl.String("dir", def, "the recordings")
	asJSON := fl.Bool("json", false, "print JSON")
	_ = fl.Parse(args[1:])

	// When the machine slept or was off: gaps in the recording then are
	// time nobody gave input. Next to the recordings, as the daemon keeps it.
	histPath := filepath.Join(filepath.Dir(*dir), "history.jsonl")
	if *dir == def && !system {
		if d, err := os.UserConfigDir(); err == nil {
			histPath = filepath.Join(d, "used", "history.jsonl") // not next to them on Windows
		}
	}
	trans, err := history.ReadFile(histPath)
	if err != nil {
		fmt.Fprintf(os.Stderr, "no history (%v): gaps in the recording are left out, also while the machine slept\n", err)
	}

	b := learn.NewBuilder(time.Local, cfg.Presence.IdleAfter, learn.Horizon, learn.Down(trans))
	lines := 0
	var last time.Time
	err = record.Read(*dir, func(l record.Line) error {
		b.Add(l)
		lines++
		last = l.At
		return nil
	})
	switch {
	case errors.Is(err, fs.ErrNotExist) && lines == 0:
		return fmt.Errorf("no recordings in %s: set [record] enabled = true and restart the daemon", *dir)
	case errors.Is(err, fs.ErrPermission) && lines == 0 && filepath.Clean(*dir) == filepath.Join(config.SystemDir(), "record"):
		return fmt.Errorf("the recordings are readable by admins only: use sudo or an elevated terminal (%w)", err)
	case err != nil && lines == 0:
		return err
	case err != nil:
		fmt.Fprintln(os.Stderr, "skipped:", err)
	}
	samples, censored := b.Finish()
	score := learn.Replay(samples, time.Local)
	score.Censored = censored
	var model *learn.Model // as of the end of the recording: by now old data would count for little
	if lines > 0 {
		model = learn.Fit(samples, last)
	}
	out := struct {
		Score learn.Score  `json:"score"`
		Model *learn.Model `json:"model"`
	}{score, model}
	return show(*asJSON, out, func() { printLearn(*dir, lines, score, model) })
}

func printLearn(dir string, lines int, s learn.Score, m *learn.Model) {
	fmt.Printf("%s: %d lines\n", dir, lines)
	if c := s.Censored; c.Samples > 0 {
		fmt.Println(dim(fmt.Sprintf("  %d moments of %d breaks left out: the recording stopped meanwhile, or a hold or release", c.Samples, c.Breaks)))
	}
	if s.Samples == 0 {
		fmt.Printf("not enough yet: scoring starts once a model has %d breaks to learn from\n", learn.MinBreaks)
		return
	}
	fmt.Printf("\n%s within %s, %.0f breaks scored (input came back after %.0f%% of moments)\n",
		bold("back"), learn.Horizon, s.Breaks, 100*s.Happened)
	fmt.Printf("  %-30s %8s %9s\n", "", "brier", "log loss")
	for _, r := range []struct {
		name string
		e    learn.Errors
	}{{"all signals", s.Model}, {"break length and time of day", s.Baseline}, {"past average", s.Rate}} {
		fmt.Printf("  %-30s %8.4f %9.4f\n", r.name, r.e.Brier, r.e.LogLoss)
	}
	if better := 1 - s.Model.Brier/s.Baseline.Brier; better > 0 {
		fmt.Printf("  the signals cut the error of break length and time of day by %.0f%%\n", 100*better)
	} else {
		fmt.Println("  the signals don't help yet")
	}
	if m == nil {
		return
	}
	fmt.Printf("\n%s %s\n", bold("weights"), dim("(log-odds, at the end of the recording; evidence can't go below 0)"))
	for j, f := range m.Features {
		if m.Weights[j] != 0 {
			fmt.Printf("  %-30s %+.2f\n", f, m.Weights[j])
		}
	}
}
