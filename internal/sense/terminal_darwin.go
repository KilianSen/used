//go:build darwin

package sense

import (
	"fmt"
	"time"

	"golang.org/x/sys/unix"
)

// ttyProc is what we need to know about a process to find remote shells.
type ttyProc struct {
	pid, parent       int32
	group, foreground int32 // its process group, and the one its terminal listens to
	tty               int32 // device number of the controlling terminal, noTTY = none
	name              string
	start             time.Time
}

const (
	noTTY         = -1 // NODEV
	terminalEvery = 5 * time.Second
	// A shell reads its terminal once at the start, typed or not; a command
	// given to `ssh -tt` does no more than that.
	terminalStart = 3 * time.Second
)

var remoteServers = map[string]bool{"sshd": true, "sshd-session": true, "mosh-server": true, "tailscaled": true}

// remoteShells picks the first process on each terminal a remote server
// opened. A server started by hand shares its terminal with its children;
// that one is local.
func remoteShells(procs []ttyProc) (shells []ttyProc) {
	byPID := make(map[int32]ttyProc, len(procs))
	for _, p := range procs {
		byPID[p.pid] = p
	}
	for _, p := range procs {
		if parent, ok := byPID[p.parent]; ok && p.tty != noTTY && parent.tty != p.tty && remoteServers[parent.name] {
			shells = append(shells, p)
		}
	}
	return shells
}

// terminals follows the typing in remote shells by when their terminal was
// last read, as `w` does.
type terminals struct {
	at     time.Time
	typed  time.Time
	opened time.Time // start of the newest shell
	shells map[int32]shellState
}

type shellState struct {
	busy   bool      // a command has the terminal
	prompt time.Time // the read that came with the prompt, not from typing
}

// read returns when someone last typed, and when the newest shell was
// opened; nil = never seen.
func (t *terminals) read(now time.Time) (typed, opened *time.Time) {
	if wall := now.Round(0); wall.Sub(t.at) >= terminalEvery || wall.Before(t.at) {
		t.at = wall
		if procs, err := processes(); err == nil {
			t.look(remoteShells(procs), ttyRead, wall)
		}
	}
	return known(t.typed), known(t.opened)
}

func (t *terminals) look(shells []ttyProc, lastRead func(tty int32) (time.Time, bool), now time.Time) {
	if t.typed.After(now) || t.opened.After(now) {
		t.typed, t.opened = time.Time{}, time.Time{} // the clock was set back
	}
	states := make(map[int32]shellState, len(shells))
	for _, p := range shells {
		if p.start.After(t.opened) && !p.start.After(now) {
			t.opened = p.start
		}
		s := t.shells[p.pid]
		at, ok := lastRead(p.tty)
		busy := p.foreground != p.group
		if s.busy && !busy {
			// A command ended, maybe one left running overnight: the shell
			// reads the terminal again without anyone typing.
			s.prompt = at
		}
		s.busy = busy
		states[p.pid] = s
		if ok && at.After(p.start.Add(terminalStart)) && at.After(s.prompt) && at.After(t.typed) && !at.After(now.Add(time.Second)) {
			t.typed = at
		}
	}
	t.shells = states
}

func processes() ([]ttyProc, error) {
	all, err := unix.SysctlKinfoProcSlice("kern.proc.all")
	if err != nil {
		return nil, err
	}
	out := make([]ttyProc, len(all))
	for i := range all {
		p, e := &all[i].Proc, &all[i].Eproc
		out[i] = ttyProc{
			pid: p.P_pid, parent: e.Ppid, group: e.Pgid, foreground: e.Tpgid, tty: e.Tdev,
			name:  unix.ByteSliceToString(p.P_comm[:]),
			start: time.Unix(p.P_starttime.Unix()),
		}
	}
	return out, nil
}

// ttyRead is when a terminal was last read. The kernel names them ttysNNN by
// minor number; anything else fails the check and is left alone.
func ttyRead(tty int32) (time.Time, bool) {
	var st unix.Stat_t
	name := fmt.Sprintf("/dev/ttys%03d", unix.Minor(uint64(uint32(tty))))
	if unix.Stat(name, &st) != nil || st.Mode&unix.S_IFMT != unix.S_IFCHR || st.Rdev != tty {
		return time.Time{}, false
	}
	return time.Unix(st.Atim.Unix()), true
}
