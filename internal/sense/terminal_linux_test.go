//go:build linux

package sense

import (
	"slices"
	"testing"
	"time"
)

func TestParseStat(t *testing.T) {
	const tail = " 0 0 0 0 0 0 0 20 0 1 0 4711 1 2 3\n"
	for _, tc := range []struct {
		name, in string
		want     proc
		ok       bool
	}{
		{"shell", "812 (bash) S 811 812 812 34817 900 4194304" + " 1" + tail, proc{812, 811, 812, 900, "bash", 1, 4711}, true},
		{"odd name", "5 (a) b (c) d) R 1 5 5 0 -1 0 1" + tail, proc{5, 1, 5, -1, "a) b (c) d", -1, 4711}, true},
		{"virtual console", "9 (agetty) S 1 9 9 1025 9 0 1" + tail, proc{9, 1, 9, 9, "agetty", -1, 4711}, true},
		{"pts/300", "9 (sh) S 1 9 9 1083436 9 0 1" + tail, proc{9, 1, 9, 9, "sh", 300, 4711}, true},
		{"cut short", "9 (sh) S 1 9", proc{}, false},
		{"empty", "", proc{}, false},
	} {
		if got, ok := parseStat([]byte(tc.in)); got != tc.want || ok != tc.ok {
			t.Errorf("%s: got %+v %t, want %+v %t", tc.name, got, ok, tc.want, tc.ok)
		}
	}
}

func TestRemoteShells(t *testing.T) {
	procs := []proc{
		{pid: 1, comm: "systemd", pts: -1},
		{pid: 10, ppid: 1, comm: "sshd", pts: -1},
		{pid: 11, ppid: 10, comm: "sshd-session", pts: -1},
		{pid: 12, ppid: 11, comm: "bash", pts: 1}, // the login
		{pid: 13, ppid: 12, comm: "sudo", pts: 1},
		{pid: 14, ppid: 13, comm: "bash", pts: 2}, // sudo's own terminal
		{pid: 20, ppid: 11, comm: "bash", pts: -1},
		{pid: 21, ppid: 20, comm: "script", pts: -1},
		{pid: 22, ppid: 21, comm: "sh", pts: 3}, // a job with a terminal nobody sees
		{pid: 30, ppid: 1, comm: "gnome-terminal-", pts: -1},
		{pid: 31, ppid: 30, comm: "bash", pts: 4}, // local
		{pid: 32, ppid: 31, comm: "sshd", pts: 4}, // run by hand
		{pid: 33, ppid: 32, comm: "sshd", pts: 4},
		{pid: 40, ppid: 1, comm: "mosh-server", pts: -1},
		{pid: 41, ppid: 40, comm: "zsh", pts: 5},
		{pid: 50, ppid: 1, comm: "tailscaled", pts: -1},
		{pid: 51, ppid: 50, comm: "tailscaled", pts: 6},
		{pid: 52, ppid: 51, comm: "bash", pts: 6},
		{pid: 60, ppid: 99, comm: "bash", pts: 7}, // its parent is hidden
	}
	var got []int
	for _, p := range remoteShells(procs) {
		got = append(got, p.pid)
	}
	if want := []int{12, 41, 51}; !slices.Equal(got, want) {
		t.Errorf("got %v, want %v", got, want)
	}
}

func TestTerminalsLook(t *testing.T) {
	boot := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	at := func(s int) time.Time { return boot.Add(time.Duration(s) * time.Second) }
	reads := map[int]time.Time{}
	read := func(p proc) (time.Time, bool) { t, ok := reads[p.pts]; return t, ok }
	shell := func(pts, start, foreground int) proc {
		return proc{pid: pts, group: pts, foreground: foreground, pts: pts, start: uint64(start) * userHz}
	}
	var c terminals
	check := func(step string, typed, opened int) {
		t.Helper()
		for _, x := range []struct {
			got  time.Time
			want int
		}{{c.typed, typed}, {c.opened, opened}} {
			if x.want == 0 && !x.got.IsZero() || x.want != 0 && !x.got.Equal(at(x.want)) {
				t.Errorf("%s: typed %v opened %v, want %d and %d", step, c.typed, c.opened, typed, opened)
			}
		}
	}
	reads[1] = at(101)
	c.look([]proc{shell(1, 100, 1), shell(9, 90, 9)}, boot, at(105), read) // 9 can't be read
	check("opened, not typed in", 0, 100)
	reads[1] = at(120)
	c.look([]proc{shell(1, 100, 55)}, boot, at(125), read)
	check("typed a command", 120, 100)
	reads[1] = at(500)
	c.look([]proc{shell(1, 100, 1)}, boot, at(505), read)
	check("the command ended, the script's next line was read", 120, 100)
	reads[1] = at(520)
	c.look([]proc{shell(1, 100, 1)}, boot, at(525), read)
	check("typed again", 520, 100)
	c.look(nil, boot, at(530), read)
	check("logged out", 520, 100)
	c.look(nil, boot, at(300), read)
	check("the clock was set back", 0, 0)
}

func TestInContainer(t *testing.T) {
	for status, want := range map[string]bool{
		"Name:\tsh\nNSpid:\t812\nVmPeak:\t1": false, "Name:\tsh\nNSpid:\t812\t7\n": true, "": false,
	} {
		if got := inContainer(status); got != want {
			t.Errorf("inContainer(%q) = %t", status, got)
		}
	}
}
