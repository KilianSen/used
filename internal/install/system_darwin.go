package install

import (
	"fmt"
	"html"
	"os"
	"path/filepath"
	"time"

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

func installSystem(exe string) (string, error) {
	bootout("system/" + label)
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
		bootout(domain + "/" + agentLabel)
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
	<key>KeepAlive</key><dict><key>SuccessfulExit</key><false/></dict>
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
func stopSystem() error  { bootout("system/" + label); return nil }

// restartSystem: kickstart -k restarts the loaded job in place; bootout +
// bootstrap races launchd tearing the old job down ("Bootstrap failed: 5").
func restartSystem() error { return run("launchctl", "kickstart", "-k", "system/"+label) }

// bootout unloads a job and waits until launchd has let go of it.
func bootout(target string) {
	if run("launchctl", "bootout", target) != nil {
		return // wasn't loaded
	}
	for range 50 {
		if run("launchctl", "print", target) != nil {
			return
		}
		time.Sleep(100 * time.Millisecond)
	}
}

// userInstallHint removes the invoking user's per-user install (it would
// only step aside for the service at every login) or says how to.
func userInstallHint() string {
	dir := invokingUserConfigDir() // …/Library/Application Support
	uid := os.Getenv("SUDO_UID")
	if dir == "" || uid == "" {
		return ""
	}
	agent := filepath.Join(filepath.Dir(filepath.Dir(dir)), "Library", "LaunchAgents", label+".plist")
	if _, err := os.Stat(agent); err != nil {
		return ""
	}
	bootout("gui/" + uid + "/" + label)
	if err := os.Remove(agent); err != nil {
		return "\n  note  a per-user install exists too; remove it with `used uninstall` (without sudo)"
	}
	return "\n  removed your per-user install (" + agent + ")"
}
