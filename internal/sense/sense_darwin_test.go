//go:build darwin

package sense

import (
	"os"
	"path/filepath"
	"slices"
	"testing"
	"time"

	"golang.org/x/sys/unix"

	"github.com/KilianSen/used/internal/macos"
)

// TestRead only checks what holds on a CI Mac: no input, maybe no display.
func TestRead(t *testing.T) {
	for _, system := range []bool{false, true} {
		p, err := New(Options{System: system})
		if err != nil {
			t.Fatal(err)
		}
		for range 5 {
			r, err := p.Read()
			if err != nil || r.At.IsZero() || r.Source == "" {
				t.Fatalf("system=%t: %+v, %v", system, r, err)
			}
			if !slices.Contains([]string{"", "on", "off"}, r.Display) || !slices.Contains([]string{"", "open", "closed"}, r.Lid) {
				t.Errorf("system=%t: display %q, lid %q", system, r.Display, r.Lid)
			}
			for _, e := range r.Evidence {
				if e.Kind == "" || e.PID < 0 {
					t.Errorf("system=%t: evidence %+v", system, e)
				}
			}
			t.Logf("system=%t: %+v input=%+v", system, r, r.Input)
			time.Sleep(200 * time.Millisecond)
		}
		if err := p.Close(); err != nil {
			t.Error(err)
		}
	}
}

func TestRegistry(t *testing.T) {
	if err := macos.Load(); err != nil {
		t.Fatal(err)
	}
	defer macos.Pool()()
	g := newRegistry()
	if g.power == 0 {
		t.Error("no IOPMrootDomain")
	}
	if g.service("NoSuchClassHere") != 0 {
		t.Error("found a class that doesn't exist")
	}
	n := 0
	if !g.each("IOService", func(uint32) { n++ }) && n == 0 {
		t.Error("no services")
	}
	usb, ok := g.usbDevices()
	t.Log("usb", len(usb), ok)
	bt, ok := g.bluetoothDevices()
	t.Log("bluetooth", len(bt), ok)
}

func TestProcesses(t *testing.T) {
	procs, err := processes()
	if err != nil {
		t.Fatal(err)
	}
	i := slices.IndexFunc(procs, func(p ttyProc) bool { return int(p.pid) == os.Getpid() })
	if i < 0 {
		t.Fatal("not in the process list")
	}
	me := procs[i]
	if int(me.parent) != os.Getppid() || int(me.group) != unix.Getpgrp() || me.name == "" {
		t.Errorf("%+v", me)
	}
	if age := time.Since(me.start); age < -time.Minute || age > time.Hour {
		t.Errorf("started %s ago", age)
	}
	if _, ok := cpuSeconds(os.Getpid()); !ok {
		t.Error("no CPU time")
	}

	ttys, _ := filepath.Glob("/dev/ttys[0-9][0-9][0-9]")
	for _, name := range ttys {
		var st unix.Stat_t
		if unix.Stat(name, &st) != nil {
			continue // closed meanwhile
		}
		at, ok := ttyRead(st.Rdev)
		t.Log(name, at, ok)
	}
	if _, ok := ttyRead(noTTY); ok {
		t.Error("found a terminal for none")
	}
}

func TestRemoteShells(t *testing.T) {
	const a, b = 0x10000001, 0x10000002
	for _, c := range []struct {
		name  string
		procs []ttyProc
		want  []int32
	}{
		{"nothing", nil, nil},
		{"ssh", []ttyProc{
			{pid: 1, tty: noTTY, name: "launchd"},
			{pid: 10, parent: 1, tty: noTTY, name: "sshd"},
			{pid: 11, parent: 10, tty: noTTY, name: "sshd-session"},
			{pid: 12, parent: 11, tty: a, name: "zsh"},
			{pid: 13, parent: 12, tty: a, name: "vim"},
		}, []int32{12}},
		{"command without a terminal", []ttyProc{
			{pid: 10, tty: noTTY, name: "sshd"}, {pid: 11, parent: 10, tty: noTTY, name: "rsync"},
		}, nil},
		{"local terminal", []ttyProc{
			{pid: 10, tty: noTTY, name: "Terminal"}, {pid: 11, parent: 10, tty: a, name: "login"}, {pid: 12, parent: 11, tty: a, name: "zsh"},
		}, nil},
		{"tmux keeps its own", []ttyProc{
			{pid: 10, tty: noTTY, name: "mosh-server"}, {pid: 11, parent: 10, tty: a, name: "zsh"}, {pid: 12, parent: 11, tty: a, name: "tmux"},
			{pid: 20, parent: 1, tty: noTTY, name: "tmux"}, {pid: 21, parent: 20, tty: b, name: "zsh"},
		}, []int32{11}},
		{"server run by hand", []ttyProc{
			{pid: 10, tty: a, name: "tailscaled"}, {pid: 11, parent: 10, tty: a, name: "helper"}, {pid: 12, parent: 10, tty: b, name: "login"},
		}, []int32{12}},
		{"parent gone", []ttyProc{{pid: 12, parent: 11, tty: a, name: "zsh"}}, nil},
	} {
		var got []int32
		for _, p := range remoteShells(c.procs) {
			got = append(got, p.pid)
		}
		if !slices.Equal(got, c.want) {
			t.Errorf("%s: %v, want %v", c.name, got, c.want)
		}
	}
}

func TestTerminals(t *testing.T) {
	t0 := time.Unix(1e9, 0)
	at := func(s int) time.Time { return t0.Add(time.Duration(s) * time.Second) }
	shell := ttyProc{pid: 12, tty: 7, group: 12, foreground: 12, start: t0}
	running := shell
	running.foreground = 13

	var c terminals
	for _, s := range []struct {
		name            string
		shells          []ttyProc
		now, read, want int // want 0 = nothing typed yet
	}{
		{"only its start", []ttyProc{shell}, 10, 2, 0},
		{"typed", []ttyProc{shell}, 20, 18, 18},
		{"command running", []ttyProc{running}, 30, 28, 28},
		{"command ended", []ttyProc{shell}, 900, 895, 28},
		{"still at the prompt", []ttyProc{shell}, 905, 895, 28},
		{"typed again", []ttyProc{shell}, 910, 907, 907},
		{"read in the future", []ttyProc{shell}, 920, 5000, 907},
		{"logged out", nil, 930, 0, 907},
	} {
		c.look(s.shells, func(int32) (time.Time, bool) { return at(s.read), true }, at(s.now))
		var want time.Time
		if s.want != 0 {
			want = at(s.want)
		}
		if !c.typed.Equal(want) {
			t.Errorf("%s: typed %v, want %v", s.name, c.typed, want)
		}
	}
	c.look(nil, nil, at(100))
	if !c.typed.IsZero() {
		t.Error("kept a time from before the clock was set back")
	}
}

func TestInputCounters(t *testing.T) {
	const key, click, move = 0, 2, 6
	t0 := time.Unix(1e9, 0)
	at := func(s float64) time.Time { return t0.Add(time.Duration(s * float64(time.Second))) }
	var c inputCounters
	var in rhythm
	var n [len(cgEvents)]uint32
	poll := func(now, lastInput float64) *Input { return c.poll(n, at(lastInput), at(now), &in) }

	n[key], n[click] = ^uint32(0), 500 // since the window server started
	if got := poll(1, 0.5); got != nil {
		t.Errorf("first poll: %+v", got)
	}
	n[key] += 3 // wraps around
	if got := poll(2, 1.5); got == nil || *got != (Input{Keys: 3, ActiveSeconds: 1}) {
		t.Errorf("wraparound: %+v", got)
	}
	n[move] += 40
	n[click]++
	if got := poll(3, 2.9); got == nil || *got != (Input{Keys: 3, Clicks: 1, MotionSeconds: 1, ActiveSeconds: 2}) {
		t.Errorf("movement: %+v", got)
	}
	if got := poll(4, 2.9); got == nil {
		t.Error("nothing new: want the last minute")
	}
	n[key], n[click] = 0, 0 // the counters started over
	if got := poll(5, 2.9); got == nil || got.Keys != 3 || got.Clicks != 1 {
		t.Errorf("reset: %+v", got)
	}
	if got := poll(6, 5.5); got != nil {
		t.Errorf("input the counters don't show: %+v", got)
	}
	if got := poll(30, 5.5); got != nil {
		t.Errorf("still within the minute: %+v", got)
	}
	if got := poll(67, 5.5); got == nil || *got != (Input{}) {
		t.Errorf("a minute later: %+v", got)
	}

	// Counters that never move.
	c, n = inputCounters{}, [len(cgEvents)]uint32{}
	for s := range 200 {
		if got := poll(float64(s), float64(s)-0.5); got != nil {
			t.Fatalf("dead counters: %+v", got)
		}
	}
}
