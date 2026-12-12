//go:build !windows

package daemon

// spawnAgents: on Linux and macOS the session manager starts agents (a
// global systemd user unit / a LaunchAgent) and restarts them.
func (d *Daemon) spawnAgents() {}
