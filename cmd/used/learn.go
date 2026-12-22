package main

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"time"

	"github.com/KilianSen/used/internal/config"
	"github.com/KilianSen/used/internal/daemon"
	"github.com/KilianSen/used/internal/install"
	"github.com/KilianSen/used/internal/learn"
	"github.com/KilianSen/used/internal/record"
)

// cmdLearn evaluates the fusion model on this machine's recordings
// ([record] enabled = true): would it have guessed better than how long the
// break had lasted alone?
func cmdLearn(cfg config.Config, args []string) error {
	if len(args) == 0 || args[0] != "eval" {
		return errors.New("usage: used learn eval [--dir D] [--json]")
	}
	system := install.SystemInstalled()
	if system {
		if sys, err := config.LoadSystem(); err == nil {
			cfg = sys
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

	var lines []record.Line
	err = record.Read(*dir, func(l record.Line) error { lines = append(lines, l); return nil })
	switch {
	case errors.Is(err, fs.ErrNotExist):
		return fmt.Errorf("no recordings in %s: set [record] enabled = true and restart the daemon", *dir)
	case errors.Is(err, fs.ErrPermission):
		return fmt.Errorf("the recordings are readable by admins only: use sudo or an elevated terminal (%w)", err)
	case err != nil && len(lines) == 0:
		return err
	case err != nil:
		fmt.Fprintln(os.Stderr, "skipped:", err)
	}
	samples := learn.Samples(lines, time.Local, cfg.Presence.IdleAfter, learn.Horizon)
	score := learn.Replay(samples, time.Local)
	var model *learn.Model // as of the end of the recording: by now old data would count for little
	if n := len(lines); n > 0 {
		model = learn.Fit(samples, lines[n-1].At)
	}
	out := struct {
		Score learn.Score  `json:"score"`
		Model *learn.Model `json:"model"`
	}{score, model}
	return show(*asJSON, out, func() { printLearn(*dir, len(lines), score, model) })
}

func printLearn(dir string, lines int, s learn.Score, m *learn.Model) {
	fmt.Printf("%s: %d lines\n", dir, lines)
	if s.Samples == 0 {
		fmt.Printf("not enough yet: scoring starts once a model has %d breaks to learn from\n", learn.MinBreaks)
		return
	}
	fmt.Printf("\n%s within %s, %.0f breaks scored (input came back after %.0f%% of moments)\n",
		bold("back"), learn.Horizon, s.Breaks, 100*s.Happened)
	fmt.Printf("  %-20s %8s %9s\n", "", "brier", "log loss")
	for _, r := range []struct {
		name string
		e    learn.Errors
	}{{"all signals", s.Model}, {"break length only", s.IdleOnly}, {"past average", s.Rate}} {
		fmt.Printf("  %-20s %8.4f %9.4f\n", r.name, r.e.Brier, r.e.LogLoss)
	}
	if better := 1 - s.Model.Brier/s.IdleOnly.Brier; better > 0 {
		fmt.Printf("  the signals cut the error by %.0f%%\n", 100*better)
	} else {
		fmt.Println("  the signals don't help yet")
	}
	if m == nil {
		return
	}
	fmt.Printf("\n%s %s\n", bold("weights"), dim("(log-odds, at the end of the recording; evidence can't go below 0)"))
	for j, f := range m.Features {
		if m.Weights[j] != 0 {
			fmt.Printf("  %-20s %+.2f\n", f, m.Weights[j])
		}
	}
}
