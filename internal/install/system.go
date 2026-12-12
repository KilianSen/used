package install

import (
	"errors"
	"fmt"
	"os"
	"os/user"
	"path/filepath"
	"runtime"
	"strings"
	"time"

	"github.com/KilianSen/used/internal/config"
	"github.com/KilianSen/used/internal/update"
)

// The system install runs `used daemon --system` as a boot-time service
// (systemd system unit, LaunchDaemon, Windows service) as root/LocalSystem.
// The binary is copied to a root-owned location first: a service must never
// run a file an ordinary user can replace.

// SystemInstalled reports whether the system service is registered.
func SystemInstalled() bool { return systemInstalled() }

// SystemBinary is where the system install keeps the binary.
func SystemBinary() string { return systemBinary() }

// InstallSystem copies this binary to SystemBinary, seeds the system config
// and machine ID from the invoking user's, and registers and starts the
// service. Needs root / an elevated prompt.
func InstallSystem() (string, error) {
	if !isAdmin() {
		return "", errors.New(adminHint("used install --system"))
	}
	exe, err := Executable()
	if err != nil {
		return "", err
	}
	_ = stopSystem() // replacing a running install
	if err := CopyBinary(exe, systemBinary()); err != nil {
		return "", err
	}
	seeded, err := seedSystemDir()
	if err != nil {
		return "", err
	}
	summary, err := installSystem(systemBinary())
	if err != nil {
		return "", err
	}
	for _, s := range seeded {
		summary += "\n  copied " + s
	}
	return summary, nil
}

// UninstallSystem stops and unregisters the service and removes the system
// binary. Config and machine ID stay in config.SystemDir().
func UninstallSystem() (string, error) {
	if !isAdmin() {
		return "", errors.New(adminHint("used uninstall --system"))
	}
	summary, err := uninstallSystem()
	if err != nil {
		return "", err
	}
	if err := removeRetry(systemBinary()); err != nil && !os.IsNotExist(err) {
		summary += fmt.Sprintf("\n  couldn't remove %s (%v); delete it by hand", systemBinary(), err)
	} else {
		summary += "\n  removed " + systemBinary()
	}
	return summary + "\n  kept " + config.SystemDir() + " (config, machine-id)", nil
}

// removeRetry: on Windows a just-stopped process can hold its exe open for a
// moment longer.
func removeRetry(path string) error {
	var err error
	for range 20 {
		if err = os.Remove(path); err == nil || os.IsNotExist(err) {
			return err
		}
		time.Sleep(250 * time.Millisecond)
	}
	return err
}

// RestartSystem restarts the service, e.g. after `used update` replaced
// the system binary.
func RestartSystem() error {
	_ = stopSystem()
	return startSystem()
}

// CopyBinary installs src at dst (atomically; works while dst runs).
func CopyBinary(src, dst string) error {
	if same, _ := samePath(src, dst); same {
		return nil
	}
	bin, err := os.ReadFile(src)
	if err != nil {
		return err
	}
	if err := os.MkdirAll(filepath.Dir(dst), 0o755); err != nil {
		return err
	}
	return update.Replace(dst, bin)
}

func samePath(a, b string) (bool, error) {
	fa, err := os.Stat(a)
	if err != nil {
		return false, err
	}
	fb, err := os.Stat(b)
	if err != nil {
		return false, err
	}
	return os.SameFile(fa, fb), nil
}

// seedSystemDir creates the system dir (root/admin-writable only) and copies
// the invoking user's config and machine ID into it if it has none, so the
// machine keeps its ID and settings when it moves to the system daemon.
func seedSystemDir() ([]string, error) {
	dir := config.SystemDir()
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return nil, err
	}
	if err := protectDir(dir); err != nil {
		return nil, err
	}
	userDir := invokingUserConfigDir()
	if userDir == "" {
		return nil, nil
	}
	var copied []string
	for _, f := range []struct {
		name string
		mode os.FileMode
	}{{"config.toml", 0o600}, {"machine-id", 0o644}} { // config may hold secrets
		dst := filepath.Join(dir, f.name)
		if _, err := os.Stat(dst); err == nil {
			continue
		}
		b, err := os.ReadFile(filepath.Join(userDir, "used", f.name))
		if err != nil {
			continue
		}
		if err := os.WriteFile(dst, b, f.mode); err != nil {
			return copied, err
		}
		copied = append(copied, filepath.Join(userDir, "used", f.name)+" → "+dst)
	}
	return copied, nil
}

// invokingUserConfigDir is the config dir of the user who ran the install:
// under sudo that's $SUDO_USER, not root.
func invokingUserConfigDir() string {
	if name := os.Getenv("SUDO_USER"); name != "" && runtime.GOOS != "windows" {
		u, err := user.Lookup(name)
		if err != nil {
			return ""
		}
		if runtime.GOOS == "darwin" {
			return filepath.Join(u.HomeDir, "Library", "Application Support")
		}
		return filepath.Join(u.HomeDir, ".config")
	}
	dir, _ := os.UserConfigDir()
	return dir
}

func adminHint(cmd string) string {
	if runtime.GOOS == "windows" {
		return "the system install needs an elevated prompt: run `" + cmd + "` as Administrator"
	}
	if exe, err := os.Executable(); err == nil { // sudo may not search ~/.local/bin
		cmd = strings.Replace(cmd, "used", exe, 1)
	}
	return "the system install needs root: run `sudo " + cmd + "`"
}
