package main

import (
	"fmt"
	"strings"
	"time"

	"github.com/KilianSen/used/internal/config"
	"github.com/KilianSen/used/internal/daemon"
	"github.com/KilianSen/used/internal/history"
)

const restoreUsage = "usage: used restore --at T [--grace D] [--reason R] [--dry-run], or used restore status|cancel"

// cmdRestore asks the system daemon to put the machine back into the state
// it had at --at, e.g. before a wake packet (DESIGN.md §6.9).
func cmdRestore(cfg config.Config, args []string) error {
	verb := ""
	if len(args) > 0 && (args[0] == "status" || args[0] == "cancel") {
		verb, args = args[0], args[1:]
	}
	fs := flags("restore")
	at := fs.String("at", "", "restore the state at this time: RFC 3339, or a duration ago (2h)")
	grace := fs.Duration("grace", 0, "warning time (default and minimum: restore.grace)")
	reason := fs.String("reason", "", "shown to whoever is at the machine")
	dry := fs.Bool("dry-run", false, "only say what would happen")
	asJSON := fs.Bool("json", false, "print JSON")
	_ = fs.Parse(args)
	if fs.NArg() > 0 {
		return badUsage(restoreUsage, fmt.Sprintf("unexpected argument %q", fs.Arg(0)))
	}
	var when time.Time
	if verb == "" {
		if *at == "" {
			return badUsage(restoreUsage, "")
		}
		var err error
		if when, err = history.ParseSince(*at, time.Now()); err != nil {
			return badUsage(restoreUsage, "--at: "+strings.TrimPrefix(err.Error(), "since: "))
		}
	}

	c := dial(cfg)
	var st daemon.RestoreStatus
	switch verb {
	case "cancel":
		if err := c.delete("/v1/restore"); err != nil {
			return err
		}
		fallthrough
	case "status":
		if err := c.get("/v1/restore", &st); err != nil {
			return err
		}
	default:
		req := daemon.RestoreRequest{At: when, Reason: *reason, DryRun: *dry}
		if *grace > 0 {
			req.Grace = grace.String()
		}
		if err := c.post("/v1/restore", req, &st); err != nil {
			return err
		}
	}
	return show(*asJSON, st, func() { printRestore(st) })
}

func printRestore(st daemon.RestoreStatus) {
	switch {
	case st.Phase == daemon.RestoreNone:
		fmt.Println("no restore requested")
	case st.Phase == daemon.RestoreNothing:
		fmt.Printf("nothing to do: the machine was running then (%s)\n", st.StateAt)
	case st.DryRun:
		fmt.Printf("would %s: the machine was %s then and nobody used it since\n", st.Action, st.StateAt)
	default:
		fmt.Printf("%s: %s (it was %s)\n", st.Phase, st.Action, st.StateAt)
	}
	if st.ActsAt != nil {
		row("acts", "in "+time.Until(*st.ActsAt).Round(time.Second).String())
	}
	if st.Detail != "" {
		row("detail", st.Detail)
	}
}
