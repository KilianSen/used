//go:build linux

package sense

import (
	"bytes"
	"os"
	"strconv"
	"strings"
	"time"

	"golang.org/x/sys/unix"
)

// terminals finds out when someone last typed in a remote shell. The kernel
// notes when a terminal was last read from, which is when its shell (or an
// editor, or tmux) got a key press. Output doesn't count.
type terminals struct {
	at     time.Time
	typed  time.Time // kept after the shell is gone
	opened time.Time // start of the newest shell
	shells map[int]shellState
}

type shellState struct {
	busy   bool      // a command has the terminal
	prompt time.Time // the read that came with the prompt, not from typing
}

const (
	terminalEvery = 5 * time.Second
	// terminalSettle: programs read from a new terminal by themselves (its
	// answers to queries), and `ssh -tt host command` has one nobody uses.
	terminalSettle = 3 * time.Second
	ptsMajor       = 136
	userHz         = 100 // the unit of times in /proc, the same everywhere
)

// remoteServers give a remote shell its terminal. The kernel cuts names to
// 15 characters.
var remoteServers = map[string]bool{
	"sshd": true, "sshd-session": true, "dropbear": true, "mosh-server": true, "tailscaled": true,
}

// proc is what we need from /proc/PID/stat.
type proc struct {
	pid, ppid int
	// its process group, and the one its terminal listens to
	group, foreground int
	comm              string
	pts               int    // N of its terminal /dev/pts/N, -1 = none or another kind
	start             uint64 // ticks since boot
}

func parseStat(b []byte) (proc, bool) {
	// "12 (name) S 1 …": the name may contain spaces and parentheses.
	open, end := bytes.IndexByte(b, '('), bytes.LastIndexByte(b, ')')
	if open < 1 || end < open {
		return proc{}, false
	}
	rest := strings.Fields(string(b[end+1:])) // from field 3, the state
	if len(rest) < 20 {
		return proc{}, false
	}
	pid, err1 := strconv.Atoi(string(bytes.TrimSpace(b[:open])))
	ppid, err2 := strconv.Atoi(rest[1])
	group, _ := strconv.Atoi(rest[2])
	foreground, _ := strconv.Atoi(rest[5])
	tty, err3 := strconv.ParseInt(rest[4], 10, 64)
	start, err4 := strconv.ParseUint(rest[19], 10, 64)
	if err1 != nil || err2 != nil || err3 != nil || err4 != nil {
		return proc{}, false
	}
	p := proc{pid: pid, ppid: ppid, group: group, foreground: foreground, comm: string(b[open+1 : end]), pts: -1, start: start}
	if dev := uint32(tty); dev>>8&0xfff == ptsMajor {
		p.pts = int(dev&0xff | dev>>12&0xfff00)
	}
	return p, true
}

// remoteShells picks the processes a remote login server started on a
// terminal of their own. What they start in turn (tmux, sudo) either reads
// from that same terminal or isn't where the typing arrives.
func remoteShells(procs []proc) []proc {
	byPID := make(map[int]proc, len(procs))
	for _, p := range procs {
		byPID[p.pid] = p
	}
	var out []proc
	for _, p := range procs {
		// The same terminal: a server run by hand in a local one.
		if parent, ok := byPID[p.ppid]; ok && p.pts >= 0 && p.pts != parent.pts && remoteServers[parent.comm] {
			out = append(out, p)
		}
	}
	return out
}

// look updates typed and opened from the shells there are now.
func (c *terminals) look(shells []proc, boot, now time.Time, read func(proc) (time.Time, bool)) {
	if c.typed.After(now) || c.opened.After(now) {
		c.typed, c.opened = time.Time{}, time.Time{} // the clock was set back
	}
	states := make(map[int]shellState, len(shells))
	for _, p := range shells {
		started := boot.Add(time.Duration(p.start) * (time.Second / userHz))
		if started.After(c.opened) && !started.After(now) {
			c.opened = started
		}
		s := c.shells[p.pid]
		t, ok := read(p)
		busy := p.foreground != p.group
		if s.busy && !busy {
			// A command ended: a script fed to `ssh -tt` has its next line
			// read now, without anyone typing.
			s.prompt = t
		}
		s.busy = busy
		states[p.pid] = s
		if ok && t.After(started.Add(terminalSettle)) && t.After(s.prompt) && t.After(c.typed) && !t.After(now) {
			c.typed = t
		}
	}
	c.shells = states
}

// read returns when someone last typed, and when the newest shell was
// opened; nil = never seen.
func (c *terminals) read(now time.Time) (typed, opened *time.Time) {
	now = now.Round(0)
	if gap := now.Sub(c.at); gap >= terminalEvery || gap < 0 {
		c.at = now
		var up unix.Timespec
		if unix.ClockGettime(unix.CLOCK_BOOTTIME, &up) == nil {
			c.look(remoteShells(processes()), now.Add(-time.Duration(up.Nano())), now, terminalRead)
		}
	}
	return known(c.typed), known(c.opened)
}

func pids() []int {
	d, err := os.Open("/proc")
	if err != nil {
		return nil
	}
	defer d.Close()
	names, _ := d.Readdirnames(-1)
	var out []int
	for _, n := range names {
		if pid, err := strconv.Atoi(n); err == nil {
			out = append(out, pid)
		}
	}
	return out
}

func processes() []proc {
	var out []proc
	for _, pid := range pids() {
		b, err := os.ReadFile("/proc/" + strconv.Itoa(pid) + "/stat")
		if err != nil {
			continue
		}
		if p, ok := parseStat(b); ok {
			out = append(out, p)
		}
	}
	return out
}

func terminalRead(p proc) (time.Time, bool) {
	dir := "/proc/" + strconv.Itoa(p.pid)
	path := "/dev/pts/" + strconv.Itoa(p.pts)
	if inContainer(readString(dir + "/status")) {
		path = dir + "/root" + path // it has its own /dev/pts; only root can look
	}
	var st unix.Stat_t
	if unix.Stat(path, &st) != nil {
		return time.Time{}, false
	}
	return time.Unix(st.Atim.Unix()), true
}

// inContainer: the process has a PID of its own in a namespace below ours.
func inContainer(status string) bool {
	for line := range strings.Lines(status) {
		if ids, ok := strings.CutPrefix(line, "NSpid:"); ok {
			return len(strings.Fields(ids)) > 1
		}
	}
	return false
}
