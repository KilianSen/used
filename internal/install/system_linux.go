package install

import (
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
)

const (
	systemUnit     = "/etc/systemd/system/used.service"
	agentAutostart = "/etc/xdg/autostart/used-agent.desktop"
	oldAgentUnit   = "/etc/systemd/user/used-agent.service" // v0.3.0
)

func systemBinary() string { return "/usr/local/bin/used" }

func isAdmin() bool { return os.Geteuid() == 0 }

func systemInstalled() bool { _, err := os.Stat(systemUnit); return err == nil }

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

// installAgent registers `used agent` for every graphical login via XDG
// autostart, which GNOME, KDE, Xfce, MATE, Cinnamon and LXQt all run; the
// agent then starts inside the session it reports. (Tiling WMs need their
// own autostart, e.g. `dex -a`.) Sessions already open get it at next login.
func installAgent(exe string) (string, error) {
	removeOldAgentUnit()
	entry := fmt.Sprintf(`[Desktop Entry]
Type=Application
Name=used agent
Comment=Reports this session to the used system daemon
Exec="%s" agent
NoDisplay=true
Terminal=false
X-GNOME-Autostart-enabled=true
`, strings.ReplaceAll(exe, `"`, `\\"`))
	if err := write(agentAutostart, entry); err != nil {
		return "", err
	}
	return "agent " + agentAutostart + " (every graphical login; open sessions get it at next login)", nil
}

// removeOldAgentUnit cleans up v0.3.0's systemd user unit for the agent.
func removeOldAgentUnit() {
	if _, err := os.Stat(oldAgentUnit); err == nil {
		_ = run("systemctl", "--global", "disable", "used-agent.service")
		_ = os.Remove(oldAgentUnit)
	}
}

func uninstallSystem() (string, error) {
	_ = os.Remove(agentAutostart)
	removeOldAgentUnit()
	stopped := stopAgents(systemBinary())
	_ = run("systemctl", "disable", "--now", "used.service")
	if err := os.Remove(systemUnit); err != nil && !os.IsNotExist(err) {
		return "", err
	}
	_ = run("systemctl", "daemon-reload")
	return fmt.Sprintf("removed %s and %s (stopped %d session agent(s))", systemUnit, agentAutostart, stopped), nil
}

// stopAgents asks every `used agent` running exe to exit (SIGTERM: it says
// goodbye to the daemon first).
func stopAgents(exe string) int {
	n := 0
	procs, _ := filepath.Glob("/proc/[0-9]*")
	for _, dir := range procs {
		target, err := os.Readlink(dir + "/exe")
		if err != nil || strings.TrimSuffix(target, " (deleted)") != exe {
			continue
		}
		args, _ := os.ReadFile(dir + "/cmdline")
		if parts := strings.Split(string(args), "\x00"); len(parts) < 2 || parts[1] != "agent" {
			continue
		}
		if pid, err := strconv.Atoi(filepath.Base(dir)); err == nil && syscall.Kill(pid, syscall.SIGTERM) == nil {
			n++
		}
	}
	return n
}

func startSystem() error   { return run("systemctl", "start", "used.service") }
func stopSystem() error    { return run("systemctl", "stop", "used.service") }
func restartSystem() error { return run("systemctl", "restart", "used.service") }

// userInstallHint: a per-user install of the user who ran sudo is now
// redundant, but its systemd user unit is theirs to remove.
// userInstallHint removes the invoking user's per-user install (it would
// only step aside for the service at every login) or says how to.
func userInstallHint() string {
	dir := invokingUserConfigDir()
	user := os.Getenv("SUDO_USER")
	unit := dir + "/systemd/user/used.service"
	if dir == "" || user == "" {
		return ""
	}
	if _, err := os.Stat(unit); err != nil {
		return ""
	}
	_ = run("systemctl", "--user", "-M", user+"@", "disable", "--now", "used.service") // systemd 248+
	if err := os.Remove(unit); err != nil {
		return "\n  note  a per-user install exists too; remove it with `used uninstall` (without sudo)"
	}
	_ = run("systemctl", "--user", "-M", user+"@", "daemon-reload")
	return "\n  removed " + user + "'s per-user install (" + unit + ")"
}
