// Package config loads used's TOML config. A preset supplies defaults; any
// key set in the file overrides it.
package config

import (
	"crypto/rand"
	"errors"
	"fmt"
	"io/fs"
	"net"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"time"

	"github.com/BurntSushi/toml"

	"github.com/KilianSen/used/internal/mqtt"
	"github.com/KilianSen/used/internal/notify"
	"github.com/KilianSen/used/internal/presence"
	"github.com/KilianSen/used/internal/sense"
	"github.com/KilianSen/used/internal/sysdir"
	"github.com/KilianSen/used/internal/webhook"
	"github.com/KilianSen/used/internal/workload"
)

type Config struct {
	// System: loaded for the system daemon (`used daemon --system`), which
	// uses the system paths below instead of the user's.
	System bool `toml:"-"`

	Socket   string `toml:"socket"`
	Presence struct {
		Preset           string             `toml:"preset"`
		IdleAfter        time.Duration      `toml:"idle_after"`
		UnusedAfter      time.Duration      `toml:"unused_after"`
		PresentMax       time.Duration      `toml:"present_max"`
		EvidenceHold     time.Duration      `toml:"evidence_hold"`
		LockIsUnused     bool               `toml:"lock_is_unused"`
		CountRemoteInput bool               `toml:"count_remote_input"`
		CountSSHInput    bool               `toml:"count_ssh_input"`
		FilterMotion     bool               `toml:"filter_motion"`
		LinuxRawInput    bool               `toml:"linux_raw_input"`
		LogonIsInput     string             `toml:"logon_is_input"` // system daemon on Windows: auto | always | never
		Signals          map[string]float64 `toml:"signals"`        // evidence kind → weight, 0 disables
		Unattributed     float64            `toml:"unattributed"`
	} `toml:"presence"`
	Ignore    []workload.Rule `toml:"ignore"`
	Workloads struct {
		MaxTTL time.Duration `toml:"max_ttl"`
		// AllowUserLeases lets any local user register workloads with the
		// system daemon (by default: root/admin or the token only).
		AllowUserLeases bool `toml:"allow_user_leases"`
	} `toml:"workloads"`
	Report struct {
		Heartbeat time.Duration     `toml:"heartbeat"`
		AppNames  bool              `toml:"app_names"`
		Labels    map[string]string `toml:"labels"`
		// Absolute adds machine units (cores busy, bytes) next to every
		// load fraction in the payload's metrics.
		Absolute bool `toml:"absolute"`
	} `toml:"report"`
	// API opens the system daemon's API on TCP, for containers and other
	// machines (tokens: `used token create`). Off by default.
	API struct {
		Listen []string `toml:"listen"` // host:port; TLS unless a loopback IP
	} `toml:"api"`
	// Restore: what POST /v1/restore may do. Nothing by default.
	Restore struct {
		Allow  []string      `toml:"allow"`   // shutdown, sleep (includes hibernate)
		Grace  time.Duration `toml:"grace"`   // warning before it acts; a request can only lengthen it
		MaxAge time.Duration `toml:"max_age"` // how far back a request may go
		Force  bool          `toml:"force"`   // override apps and inhibitors that object
	} `toml:"restore"`
	// Record keeps a detailed log of what the daemon saw, to try new ways
	// of telling whether someone is there (`used learn eval`). Off by default.
	Record struct {
		Enabled bool          `toml:"enabled"`
		Keep    time.Duration `toml:"keep"` // days older than this are deleted
	} `toml:"record"`
	Webhook []webhook.Config `toml:"webhook"`
	MQTT    mqtt.Config      `toml:"mqtt"`
	Notify  notify.Config    `toml:"notify"`
}

// Default returns the config for a preset: strict, balanced (default) or lenient.
func Default(preset string) (Config, error) {
	var c Config
	p := &c.Presence
	p.Preset = preset
	p.IdleAfter, p.UnusedAfter, p.PresentMax = 2*time.Minute, 10*time.Minute, 45*time.Minute
	p.EvidenceHold = 30 * time.Second
	p.LockIsUnused, p.FilterMotion = true, true
	p.LogonIsInput = "auto"
	p.Signals = map[string]float64{
		sense.KindFullscreen: 1.0,
		sense.KindCamera:     1.0,
		sense.KindAudio:      0.7,
		sense.KindAssertion:  0.6,
		sense.KindDevice:     0.3,
		sense.KindBluetooth:  0.3,
		sense.KindForeground: 0, // a busy app in front proves little; lenient counts it
	}
	c.Workloads.MaxTTL = 24 * time.Hour
	c.Report.Heartbeat = time.Minute
	c.MQTT.QoS = 1
	c.Restore.Grace, c.Restore.MaxAge = time.Minute, 24*time.Hour
	c.Record.Keep = 30 * 24 * time.Hour

	switch preset {
	case "", "balanced":
		p.Preset = "balanced"
	case "strict": // hardware input only: no evidence, no grace
		p.UnusedAfter, p.PresentMax = p.IdleAfter, p.IdleAfter
		p.Signals = map[string]float64{}
	case "lenient":
		p.PresentMax = 2 * time.Hour
		p.Unattributed = 0.5
		p.Signals[sense.KindForeground] = 0.4
	default:
		return c, fmt.Errorf("unknown preset %q (strict, balanced, lenient)", preset)
	}
	return c, nil
}

// Path is $USED_CONFIG or <user config dir>/used/config.toml.
func Path() string {
	if p := os.Getenv("USED_CONFIG"); p != "" {
		return p
	}
	dir, err := os.UserConfigDir()
	if err != nil {
		return "config.toml"
	}
	return filepath.Join(dir, "used", "config.toml")
}

// Load reads path; a missing file yields the balanced defaults.
func Load(path string) (Config, error) {
	var head struct {
		Presence struct{ Preset string } `toml:"presence"`
	}
	_, err := toml.DecodeFile(path, &head)
	if errors.Is(err, fs.ErrNotExist) {
		return Default("")
	}
	if err != nil {
		return Config{}, fmt.Errorf("%s: %w", path, err)
	}
	c, err := Default(head.Presence.Preset)
	if err != nil {
		return c, err
	}
	md, err := toml.DecodeFile(path, &c)
	if err != nil {
		return c, fmt.Errorf("%s: %w", path, err)
	}
	if undec := md.Undecoded(); len(undec) > 0 {
		return c, fmt.Errorf("%s: unknown keys %v", path, undec)
	}
	return c, c.validate()
}

func (c Config) validate() error {
	p := c.Presence
	if p.IdleAfter <= 0 || p.UnusedAfter < p.IdleAfter || p.PresentMax < p.UnusedAfter {
		return errors.New("presence: need 0 < idle_after <= unused_after <= present_max")
	}
	switch p.LogonIsInput {
	case "auto", "always", "never":
	default:
		return fmt.Errorf("presence.logon_is_input: want auto, always or never, got %q", p.LogonIsInput)
	}
	if c.Report.Heartbeat < time.Second {
		return errors.New("report.heartbeat must be at least 1s")
	}
	if c.Restore.Grace < 10*time.Second {
		return errors.New("restore.grace must be at least 10s")
	}
	if c.Restore.MaxAge <= 0 {
		return errors.New("restore.max_age must be positive")
	}
	for _, a := range c.Restore.Allow {
		if a != "shutdown" && a != "sleep" {
			return fmt.Errorf("restore.allow: want shutdown or sleep, got %q", a)
		}
	}
	if c.Record.Keep < 24*time.Hour || c.Record.Keep > 90*24*time.Hour {
		return errors.New("record.keep must be between 24h and 90 days (2160h)")
	}
	for _, a := range c.API.Listen {
		if _, port, err := net.SplitHostPort(a); err != nil || port == "" {
			return fmt.Errorf("api.listen: want host:port, got %q", a)
		}
	}
	return nil
}

// LoopbackAddr reports whether host:port is reachable from this machine
// only. Names don't count, not even localhost: they could resolve to anything.
func LoopbackAddr(addr string) bool {
	host, _, err := net.SplitHostPort(addr)
	ip := net.ParseIP(host)
	return err == nil && ip != nil && ip.IsLoopback()
}

// PresenceConfig maps the file config to the state machine's config.
func (c Config) PresenceConfig() presence.Config {
	p := c.Presence
	return presence.Config{
		IdleAfter: p.IdleAfter, UnusedAfter: p.UnusedAfter, PresentMax: p.PresentMax,
		EvidenceHold: p.EvidenceHold, LockIsUnused: p.LockIsUnused,
		CountRemoteInput: p.CountRemoteInput, CountSSHInput: p.CountSSHInput, FilterMotion: p.FilterMotion,
		Weights: p.Signals, Unattributed: p.Unattributed,
	}
}

// SystemDir holds the system daemon's config and machine ID
// ($USED_SYSTEM_DIR overrides it, for tests).
func SystemDir() string {
	if d := os.Getenv("USED_SYSTEM_DIR"); d != "" {
		return d
	}
	switch runtime.GOOS {
	case "windows":
		dir := os.Getenv("ProgramData")
		if dir == "" {
			dir = `C:\ProgramData`
		}
		return filepath.Join(dir, "used")
	case "darwin":
		return "/Library/Application Support/used"
	}
	return "/etc/used"
}

// SystemPath is $USED_CONFIG or the system config file.
func SystemPath() string {
	if p := os.Getenv("USED_CONFIG"); p != "" {
		return p
	}
	return filepath.Join(SystemDir(), "config.toml")
}

// TokenPath holds the system daemon's API token: whoever can read it (root,
// administrators) may register workloads and set overrides from anywhere,
// e.g. a scheduler running as a service account.
func TokenPath() string { return filepath.Join(SystemDir(), "token") }

// LoadSystem loads the system daemon's config.
func LoadSystem() (Config, error) {
	c, err := Load(SystemPath())
	c.System = true
	return c, err
}

// SystemSocket is where the system daemon listens; reachable by every local
// user. On Windows it is a named pipe: AF_UNIX there can't tell who's calling.
func SystemSocket() string {
	if p := os.Getenv("USED_SYSTEM_SOCKET"); p != "" {
		return p
	}
	switch runtime.GOOS {
	case "windows":
		return `\\.\pipe\used`
	case "darwin":
		return "/var/run/used/used.sock"
	}
	return "/run/used/used.sock"
}

// SocketPath is where this config's daemon listens: the system socket, or a
// private per-user one.
func (c Config) SocketPath() string {
	if c.Socket != "" {
		return c.Socket
	}
	if c.System {
		return SystemSocket()
	}
	if p := os.Getenv("USED_SOCKET"); p != "" {
		return p
	}
	if dir := os.Getenv("XDG_RUNTIME_DIR"); dir != "" {
		return filepath.Join(dir, "used.sock")
	}
	if runtime.GOOS == "linux" {
		return fmt.Sprintf("/tmp/used-%d.sock", os.Getuid())
	}
	return filepath.Join(os.TempDir(), "used.sock") // per-user on macOS and Windows
}

// UserMachineIDPath is where a per-user daemon keeps the machine ID.
func UserMachineIDPath() string {
	dir, err := os.UserConfigDir()
	if err != nil {
		return ""
	}
	return filepath.Join(dir, "used", "machine-id")
}

// MachineID returns a stable random ID, created on first use. The system
// daemon keeps its own; `used install --system` seeds it from the user's so
// the ID survives the switch.
func (c Config) MachineID() string {
	path := UserMachineIDPath()
	if c.System {
		path = filepath.Join(SystemDir(), "machine-id")
	}
	if path == "" {
		return "unknown"
	}
	if b, err := os.ReadFile(path); err == nil && len(b) > 0 {
		return string(b)
	}
	id := strings.ToLower(rand.Text())
	if c.System {
		_ = sysdir.Write(path, []byte(id)) // the dir was checked at start
		return id
	}
	_ = os.MkdirAll(filepath.Dir(path), 0o755)
	_ = os.WriteFile(path, []byte(id), 0o644)
	return id
}
