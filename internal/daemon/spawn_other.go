//go:build !windows

package daemon

// spawnAgents: on Linux and macOS the desktop starts agents at login (XDG
// autostart / a LaunchAgent, which also restarts a crashed one).
func (d *Daemon) spawnAgents() { _ = d.spawn }

type spawner struct{}
