// Command used detects whether a human is using this machine and reports it.
package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io/fs"
	"log/slog"
	"net/url"
	"os"
	"os/signal"
	"path/filepath"
	"syscall"
	"time"

	"github.com/BurntSushi/toml"

	"github.com/KilianSen/used/internal/config"
	"github.com/KilianSen/used/internal/daemon"
	"github.com/KilianSen/used/internal/history"
	"github.com/KilianSen/used/internal/install"
	"github.com/KilianSen/used/internal/sysdir"
)

var version = "dev" // set by -ldflags "-X main.version=…"

type command struct {
	usage string
	run   func(cfg config.Config, args []string) error
}

var commands = map[string]command{
	"status":    {"[--json]                 current state (asks the daemon, else reads once)", cmdStatus},
	"watch":     {"[--json]                 follow state changes", cmdWatch},
	"history":   {"[--since D] [--exit-code] was it used since D? (exit 0 no, 3 yes, 4 unknown)", cmdHistory},
	"explain":   {"                         why the machine is in its current state", cmdExplain},
	"daemon":    {"[--system]               run in the foreground: probe, API, webhooks", cmdDaemon},
	"agent":     {"                         report this login session to the system daemon (started for you)", cmdAgent},
	"restore":   {"--at T [--dry-run]       back to the state at T if nobody used it since; or status, cancel", cmdRestore},
	"learn":     {"eval [--dir D] [--json]   would the signals have guessed breaks better? ([record] on)", cmdLearn},
	"token":     {"create|list|revoke       API tokens for containers and other machines (admin)", cmdToken},
	"exec":      {"--tag T [--ttl D] -- cmd run cmd as a workload `used` ignores", cmdExec},
	"hold":      {"[--for D]                force `present` (I'm here, don't schedule)", override("hold")},
	"release":   {"[--for D] [--sticky]     force `unused` (I'm off, go ahead)", override("release")},
	"auto":      {"                         clear hold/release", override("none")},
	"tray":      {"[--background]           menu-bar / tray icon with hold and release", cmdTray},
	"install":   {"[--system]               start the daemon at login (per user), or --system: at boot (admin)", cmdInstall},
	"update":    {"[--check] [--version vX] update to the latest release, restart the daemon", cmdUpdate},
	"uninstall": {"[--system]               stop the daemon and remove autostart (or the system service)", cmdUninstall},
	"config":    {"                         show config path and effective config", cmdConfig},
	"version":   {"                         print version", func(config.Config, []string) error { fmt.Println("used", version); return nil }},
}

var order = []string{"status", "watch", "history", "explain", "learn", "exec", "restore", "token", "hold", "release", "auto", "daemon", "agent", "tray", "install", "update", "uninstall", "config", "version"}

func main() {
	daemon.Version = version
	if len(os.Args) < 2 || os.Args[1] == "-h" || os.Args[1] == "--help" || os.Args[1] == "help" {
		usage()
		return
	}
	cmd, ok := commands[os.Args[1]]
	if !ok {
		fmt.Fprintf(os.Stderr, "used: unknown command %q\n\n", os.Args[1])
		usage()
		os.Exit(2)
	}
	cfg, err := config.Load(config.Path())
	if err == nil {
		err = cmd.run(cfg, os.Args[2:])
	}
	if err != nil {
		if exit, ok := errors.AsType[exitCode](err); ok {
			os.Exit(int(exit))
		}
		fmt.Fprintln(os.Stderr, "used:", err)
		os.Exit(1)
	}
}

func usage() {
	fmt.Println("used — is anyone using this machine?\n\nUsage:")
	for _, name := range order {
		fmt.Printf("  used %-9s %s\n", name, commands[name].usage)
	}
	fmt.Printf("\nConfig: %s\n", config.Path())
}

// exitCode lets a command exit with a specific status (used exec passes the child's through).
type exitCode int

func (e exitCode) Error() string { return fmt.Sprintf("exit %d", int(e)) }

// badUsage prints what is wrong, if anything, and the usage to stderr, and
// exits 2 (DESIGN.md §6.7).
func badUsage(usage, problem string) error {
	if problem != "" {
		fmt.Fprintln(os.Stderr, "used:", problem)
	}
	fmt.Fprintln(os.Stderr, usage)
	return exitCode(2)
}

func flags(name string) *flag.FlagSet { return flag.NewFlagSet("used "+name, flag.ExitOnError) }

func cmdStatus(cfg config.Config, args []string) error {
	fs := flags("status")
	asJSON := fs.Bool("json", false, "print JSON")
	_ = fs.Parse(args)

	c := dial(cfg)
	var ev daemon.Event
	if err := c.get("/v1/status", &ev); err == nil {
		return show(*asJSON, ev, func() { printStatus(ev.Presence, ev.Metrics, ev.Workloads) })
	} else if remoteAPI() {
		return err // a reading of this machine would answer for the wrong one
	}
	snap, err := oneShot(cfg)
	if err != nil {
		return err
	}
	return show(*asJSON, snap.Status, func() {
		printStatus(snap.Status, nil, nil)
		fmt.Println(dim("  (no daemon running: one-shot reading, no history or metrics)"))
	})
}

func cmdWatch(cfg config.Config, args []string) error {
	fs := flags("watch")
	asJSON := fs.Bool("json", false, "print raw NDJSON events")
	_ = fs.Parse(args)

	if err := dial(cfg).stream("/v1/events", func(line []byte) {
		if *asJSON {
			fmt.Println(string(line))
		} else {
			printEventLine(line)
		}
	}); !errors.Is(err, errNoDaemon) {
		return err
	}

	// No daemon: run the engine locally and print transitions.
	engine, _, err := daemon.Build(cfg)
	if err != nil {
		return err
	}
	fmt.Fprintln(os.Stderr, dim("no daemon running — watching locally (ctrl-c to stop)"))
	for {
		snap := engine.Tick()
		if snap.Changed {
			if *asJSON {
				printJSON(snap.Status)
			} else {
				printTransition(time.Now(), snap.Status)
			}
		}
		time.Sleep(time.Second)
	}
}

func cmdHistory(cfg config.Config, args []string) error {
	fs := flags("history")
	since := fs.String("since", "", "window start: a duration (2h) or RFC 3339 time; default: as far back as recorded")
	asJSON := fs.Bool("json", false, "print JSON")
	code := fs.Bool("exit-code", false, "exit 0 if nobody used the machine, 3 if someone did, 4 if the history doesn't cover the window")
	_ = fs.Parse(args)

	var rep history.Report
	if err := dial(cfg).get("/v1/history?since="+url.QueryEscape(*since), &rep); err != nil {
		return err
	}
	_ = show(*asJSON, rep, func() { printHistory(rep) })
	switch {
	case !*code:
		return nil
	case rep.Used:
		return exitCode(3)
	case !rep.Complete:
		return exitCode(4)
	}
	return nil
}

func cmdExplain(cfg config.Config, args []string) error {
	fs := flags("explain")
	asJSON := fs.Bool("json", false, "print JSON")
	_ = fs.Parse(args)

	var ex daemon.Explain
	if err := dial(cfg).get("/v1/explain", &ex); err != nil {
		if remoteAPI() {
			return err
		}
		snap, err := oneShot(cfg)
		if err != nil {
			return err
		}
		ex = daemon.Explain{Snapshot: snap, Rules: cfg.Ignore, Config: cfg.Presence}
	}
	return show(*asJSON, ex, func() { printExplain(ex) })
}

func cmdDaemon(cfg config.Config, args []string) error {
	fs := flags("daemon")
	logPath := fs.String("log", "", "append logs to this file instead of stderr")
	bg := fs.Bool("background", false, "detach from the console (Windows autostart)")
	system := fs.Bool("system", false, "run as the system daemon (root / LocalSystem, from boot): system config, shared socket")
	_ = fs.Parse(args)
	service := isService()
	if *bg {
		background()
	}
	if *system || service {
		// Runs as root/SYSTEM and trusts what's in the system dir: refuse a
		// dir others can write, and keep the config (secrets) admin-only.
		if err := sysdir.Ensure(config.SystemDir()); err != nil {
			return err
		}
		if err := sysdir.MakePrivate(config.SystemPath()); err != nil {
			return err
		}
		var err error
		if cfg, err = config.LoadSystem(); err != nil {
			return err
		}
	} else if daemon.SystemRunning() {
		// Exit 0: a per-user autostart (systemd Restart=on-failure, launchd
		// KeepAlive on failure) must not keep restarting next to the service.
		fmt.Fprintln(os.Stderr, "used: the system daemon is running; a per-user daemon isn't needed")
		return nil
	} else if userClient(cfg).get("/v1/status", &daemon.Event{}) == nil {
		return errors.New("a used daemon is already running for you; see `used status`")
	}
	out := os.Stderr
	if *logPath != "" {
		_ = os.MkdirAll(filepath.Dir(*logPath), 0o755)
		f, err := os.OpenFile(*logPath, os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o644)
		if err != nil {
			return err
		}
		defer f.Close()
		out = f
	}
	log := slog.New(slog.NewTextHandler(out, nil))
	d, err := daemon.New(cfg, log)
	if err != nil {
		return err
	}
	if service {
		return runService(d.Run)
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	return d.Run(ctx)
}

func override(mode string) func(config.Config, []string) error {
	return func(cfg config.Config, args []string) error {
		fs := flags(mode)
		dur := fs.Duration("for", 0, "how long (default: until cleared)")
		sticky := fs.Bool("sticky", false, "release survives new input")
		_ = fs.Parse(args)

		req := daemon.OverrideRequest{Mode: mode, Sticky: *sticky}
		if *dur > 0 {
			req.For = dur.String()
		}
		var ev daemon.Event
		if err := dial(cfg).post("/v1/override", req, &ev); err != nil {
			return err
		}
		printStatus(ev.Presence, ev.Metrics, ev.Workloads)
		return nil
	}
}

func cmdInstall(cfg config.Config, args []string) error {
	fs := flags("install")
	system := fs.Bool("system", false, "install the system service: runs from boot, before anyone logs in (needs admin/root)")
	_ = fs.Parse(args)
	if *system {
		return installSystem(cfg)
	}
	if install.SystemInstalled() {
		return errors.New("the system service is installed (`used install --system`); a per-user daemon isn't needed")
	}
	return reinstall(cfg)
}

func installSystem(cfg config.Config) error {
	summary, err := install.InstallSystem()
	if err != nil {
		return err
	}
	_ = userClient(cfg).post("/v1/shutdown", nil, nil) // a per-user daemon is now redundant
	fmt.Println(badge("active") + " installed system service\n  " + summary)
	return waitForDaemon(cfg)
}

// userClient talks to this user's own daemon only, never the system one.
func userClient(cfg config.Config) *client {
	if cfg.Socket == "" {
		cfg.Socket = cfg.SocketPath()
	}
	return dialLocal(cfg)
}

// reinstall registers autostart and (re)starts the daemon from this binary.
func reinstall(cfg config.Config) error {
	_ = userClient(cfg).post("/v1/shutdown", nil, nil) // replace a running daemon (e.g. after upgrade)
	summary, err := install.Install()
	if err != nil {
		return err
	}
	fmt.Println(badge("active") + " installed\n  " + summary)
	return waitForDaemon(cfg)
}

func cmdUninstall(cfg config.Config, args []string) error {
	fs := flags("uninstall")
	system := fs.Bool("system", false, "remove the system service (needs admin/root)")
	_ = fs.Parse(args)
	if *system {
		summary, err := install.UninstallSystem()
		if err != nil {
			return err
		}
		fmt.Println(summary)
		return nil
	}
	summary, err := install.Uninstall()
	if err != nil {
		return err
	}
	_ = userClient(cfg).post("/v1/shutdown", nil, nil)
	fmt.Println(summary)
	return nil
}

// waitForDaemon confirms the freshly registered daemon answers.
func waitForDaemon(cfg config.Config) error {
	c := dialLocal(cfg)
	for range 50 {
		var ev daemon.Event
		if c.get("/v1/status", &ev) == nil {
			fmt.Println()
			printStatus(ev.Presence, ev.Metrics, ev.Workloads)
			return nil
		}
		time.Sleep(100 * time.Millisecond)
	}
	return errors.New("installed, but the daemon did not come up within 5s; check the logs")
}

// cmdConfig prints the effective config: the system daemon's when the
// system service is installed (it's the one that runs), else this user's.
func cmdConfig(cfg config.Config, _ []string) error {
	if install.SystemInstalled() {
		fmt.Println("# system daemon:", config.SystemPath())
		fmt.Println("# socket:", config.SystemSocket(), "· token:", config.TokenPath())
		sys, err := config.LoadSystem()
		if errors.Is(err, fs.ErrPermission) {
			fmt.Println("# (readable by root/administrators only: it may hold secrets)")
			return nil
		}
		if err != nil {
			return err
		}
		fmt.Println()
		return toml.NewEncoder(os.Stdout).Encode(sys)
	}
	fmt.Println("#", config.Path())
	fmt.Println("# socket:", cfg.SocketPath())
	fmt.Println("# a system install would use", config.SystemPath())
	fmt.Println()
	return toml.NewEncoder(os.Stdout).Encode(cfg)
}

// oneShot reads the machine once without a daemon.
func oneShot(cfg config.Config) (daemon.Snapshot, error) {
	engine, _, err := daemon.Build(cfg)
	if err != nil {
		return daemon.Snapshot{}, err
	}
	return engine.Tick(), nil
}
