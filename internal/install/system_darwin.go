package install

import (
	"fmt"
	"os"
	"path/filepath"
)

const systemPlist = "/Library/LaunchDaemons/" + label + ".plist"

func systemBinary() string { return "/usr/local/bin/used" }

func systemLog() string { return "/Library/Logs/used.log" }

func isAdmin() bool { return os.Geteuid() == 0 }

func systemInstalled() bool { _, err := os.Stat(systemPlist); return err == nil }

func protectDir(dir string) error { return os.Chmod(dir, 0o755) }

func installSystem(exe string) (string, error) {
	_ = run("launchctl", "bootout", "system/"+label)
	if err := write(systemPlist, plist(exe, systemLog(), "daemon", "--system")); err != nil {
		return "", err
	}
	if err := run("launchctl", "bootstrap", "system", systemPlist); err != nil {
		return "", err
	}
	return fmt.Sprintf("LaunchDaemon %s (starts at boot)\n  runs  %s daemon --system\n  logs  %s%s",
		systemPlist, exe, systemLog(), userInstallHint()), nil
}

func uninstallSystem() (string, error) {
	_ = run("launchctl", "bootout", "system/"+label)
	if err := os.Remove(systemPlist); err != nil && !os.IsNotExist(err) {
		return "", err
	}
	return "removed LaunchDaemon " + systemPlist, nil
}

func startSystem() error { return run("launchctl", "bootstrap", "system", systemPlist) }
func stopSystem() error  { return run("launchctl", "bootout", "system/"+label) }

func userInstallHint() string {
	dir := invokingUserConfigDir() // …/Library/Application Support
	if dir == "" {
		return ""
	}
	agent := filepath.Join(filepath.Dir(filepath.Dir(dir)), "Library", "LaunchAgents", label+".plist")
	if _, err := os.Stat(agent); err != nil {
		return ""
	}
	return "\n  note  a per-user install exists too; remove it with `used uninstall` (without sudo)"
}
