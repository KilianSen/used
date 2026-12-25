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
	"github.com/KilianSen/used/internal/sysdir"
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
	copied, err := CopyBinary(exe, systemBinary())
	if err != nil {
		return "", err
	}
	seeded, err := seedSystemDir()
	if err != nil {
		return "", err
	}
	if copied { // so uninstall removes only a binary we put there
		if err := sysdir.Write(binaryMarker(), []byte(systemBinary()+"\n")); err != nil {
			return "", err
		}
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
	// %ProgramFiles%\used is ours alone; /usr/local/bin is shared.
	switch _, marked := os.Stat(binaryMarker()); {
	case marked != nil && runtime.GOOS != "windows":
		summary += "\n  kept " + systemBinary() + " (it was there before `used install --system`)"
	default:
		if err := removeRetry(systemBinary()); err != nil && !os.IsNotExist(err) {
			summary += fmt.Sprintf("\n  couldn't remove %s (%v); delete it by hand", systemBinary(), err)
		} else {
			summary += "\n  removed " + systemBinary()
			_ = os.Remove(binaryMarker())
		}
	}
	summary += "\n  kept " + config.SystemDir() + " (config, machine-id)"
	if _, err := os.Stat(filepath.Join(config.SystemDir(), "record")); err == nil {
		summary += "\n  kept recordings in " + filepath.Join(config.SystemDir(), "record") + "; delete them by hand"
	}
	return summary, nil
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
func RestartSystem() error { return restartSystem() }

// binaryMarker records that the system binary is our copy.
func binaryMarker() string { return filepath.Join(config.SystemDir(), "installed-binary") }

// CopyBinary installs src at dst (atomically; works while dst runs).
// copied is false when src already is dst.
func CopyBinary(src, dst string) (copied bool, err error) {
	if same, _ := samePath(src, dst); same {
		return false, nil
	}
	bin, err := os.ReadFile(src)
	if err != nil {
		return false, err
	}
	if err := os.MkdirAll(filepath.Dir(dst), 0o755); err != nil {
		return false, err
	}
	return true, update.Replace(dst, bin)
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
	if err := sysdir.Ensure(dir); err != nil {
		return nil, err
	}
	userDir := invokingUserConfigDir()
	if userDir == "" {
		return nil, nil
	}
	var copied []string
	for _, f := range []struct {
		name    string
		private bool
	}{{"config.toml", true}, {"machine-id", false}} { // config may hold secrets
		dst := filepath.Join(dir, f.name)
		if _, err := os.Stat(dst); err == nil {
			continue
		}
		b, err := os.ReadFile(filepath.Join(userDir, "used", f.name))
		if err != nil {
			continue
		}
		write := sysdir.Write
		if f.private {
			write = sysdir.WritePrivate
		}
		if err := write(dst, b); err != nil {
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
