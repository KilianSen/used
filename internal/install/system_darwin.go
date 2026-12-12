package install

import (
	"fmt"
	"html"
	"os"
	"path/filepath"

	"github.com/KilianSen/used/internal/osession"
)

const (
	systemPlist = "/Library/LaunchDaemons/" + label + ".plist"
	agentLabel  = label + ".agent"
	agentPlist  = "/Library/LaunchAgents/" + agentLabel + ".plist" // every user's GUI session
)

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
	if err := write(agentPlist, agentPlistXML(exe)); err != nil {
		return "", err
	}
	for _, s := range osession.List() { // start it in the session that's already open
		domain := fmt.Sprintf("gui/%d", s.UID)
		_ = run("launchctl", "bootout", domain+"/"+agentLabel)
		_ = run("launchctl", "bootstrap", domain, agentPlist)
	}
	return fmt.Sprintf("LaunchDaemon %s (starts at boot)\n  runs  %s daemon --system\n  logs  %s\n  agent %s (every GUI session)%s",
		systemPlist, exe, systemLog(), agentPlist, userInstallHint()), nil
}

func agentPlistXML(exe string) string {
	return fmt.Sprintf(`<?xml version="1.0" encoding="UTF-8"?>
<!DOCTYPE plist PUBLIC "-//Apple//DTD PLIST 1.0//EN" "http://www.apple.com/DTDs/PropertyList-1.0.dtd">
<plist version="1.0">
<dict>
	<key>Label</key><string>%s</string>
	<key>ProgramArguments</key>
	<array><string>%s</string><string>agent</string></array>
	<key>LimitLoadToSessionType</key><string>Aqua</string>
	<key>RunAtLoad</key><true/>
	<key>KeepAlive</key><true/>
	<key>ThrottleInterval</key><integer>10</integer>
</dict>
</plist>
`, agentLabel, html.EscapeString(exe))
}

func uninstallSystem() (string, error) {
	for _, s := range osession.List() {
		_ = run("launchctl", "bootout", fmt.Sprintf("gui/%d/%s", s.UID, agentLabel))
	}
	_ = os.Remove(agentPlist)
	_ = run("launchctl", "bootout", "system/"+label)
	if err := os.Remove(systemPlist); err != nil && !os.IsNotExist(err) {
		return "", err
	}
	return "removed LaunchDaemon " + systemPlist + " and LaunchAgent " + agentPlist, nil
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
