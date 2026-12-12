package install

import (
	"errors"
	"fmt"
	"os"
	"os/exec"
	"strings"

	"github.com/KilianSen/used/internal/osession"
)

const (
	systemUnit = "/etc/systemd/system/used.service"
	agentUnit  = "/etc/systemd/user/used-agent.service" // every user's graphical session
)

func systemBinary() string { return "/usr/local/bin/used" }

func isAdmin() bool { return os.Geteuid() == 0 }

func systemInstalled() bool { _, err := os.Stat(systemUnit); return err == nil }

func protectDir(dir string) error { return os.Chmod(dir, 0o755) }

func installSystem(exe string) (string, error) {
	if _, err := exec.LookPath("systemctl"); err != nil {
		return "", errors.New("systemd not found: run `used daemon --system` from your init system instead")
	}
	unit := fmt.Sprintf(`[Unit]
Description=used: presence detection and reporting (system daemon)
Wants=systemd-logind.service
After=systemd-logind.service

[Service]
ExecStart="%s" daemon --system
Restart=always
RestartSec=5
RuntimeDirectory=used

[Install]
WantedBy=multi-user.target
`, strings.ReplaceAll(exe, `"`, `\"`))
	if err := write(systemUnit, unit); err != nil {
		return "", err
	}
	for _, args := range [][]string{
		{"daemon-reload"},
		{"enable", "used.service"},
		{"restart", "used.service"},
	} {
		if err := run("systemctl", args...); err != nil {
			return "", err
		}
	}
	agent, err := installAgent(exe)
	if err != nil {
		return "", err
	}
	return fmt.Sprintf("systemd unit %s (starts at boot)\n  runs  %s daemon --system\n  logs  journalctl -u used\n  %s%s",
		systemUnit, exe, agent, userInstallHint()), nil
}

// installAgent enables `used agent` in every user's graphical session and
// starts it in the sessions that are already open.
func installAgent(exe string) (string, error) {
	unit := fmt.Sprintf(`[Unit]
Description=used session agent: reports this session to the used system daemon
PartOf=graphical-session.target
After=graphical-session.target

[Service]
ExecStart="%s" agent
Restart=always
RestartSec=10

[Install]
WantedBy=graphical-session.target
`, strings.ReplaceAll(exe, `"`, `\"`))
	if err := write(agentUnit, unit); err != nil {
		return "", err
	}
	if err := run("systemctl", "--global", "enable", "used-agent.service"); err != nil {
		return "", err
	}
	for _, s := range osession.List() {
		_ = run("systemctl", "--user", "-M", s.User+"@", "daemon-reload")
		_ = run("systemctl", "--user", "-M", s.User+"@", "restart", "used-agent.service")
	}
	return "agent " + agentUnit + " (every graphical session; logs journalctl --user -u used-agent)", nil
}

func uninstallSystem() (string, error) {
	_ = run("systemctl", "--global", "disable", "used-agent.service")
	for _, s := range osession.List() {
		_ = run("systemctl", "--user", "-M", s.User+"@", "stop", "used-agent.service")
	}
	_ = os.Remove(agentUnit)
	_ = run("systemctl", "disable", "--now", "used.service")
	if err := os.Remove(systemUnit); err != nil && !os.IsNotExist(err) {
		return "", err
	}
	_ = run("systemctl", "daemon-reload")
	return "removed systemd units " + systemUnit + ", " + agentUnit, nil
}

func startSystem() error { return run("systemctl", "start", "used.service") }
func stopSystem() error  { return run("systemctl", "stop", "used.service") }

// userInstallHint: a per-user install of the user who ran sudo is now
// redundant, but its systemd user unit is theirs to remove.
func userInstallHint() string {
	dir := invokingUserConfigDir()
	if dir == "" {
		return ""
	}
	if _, err := os.Stat(dir + "/systemd/user/used.service"); err != nil {
		return ""
	}
	return "\n  note  a per-user install exists too; remove it with `used uninstall` (without sudo)"
}
