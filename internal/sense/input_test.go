package sense

import (
	"testing"
	"time"
)

var t0 = time.Date(2026, 12, 21, 12, 0, 0, 0, time.UTC)

func TestRhythm(t *testing.T) {
	var c rhythm
	c.add(inputKey, 1, t0)
	c.add(inputKey, 1, t0.Add(100*time.Millisecond))
	for i := range 200 { // one second of a fast mouse
		c.add(inputMotion, 1, t0.Add(5*time.Second+time.Duration(i)*time.Millisecond))
	}
	c.add(inputWindow, 1, t0.Add(6*time.Second)) // not input
	if in := c.last(t0.Add(10 * time.Second)); *in != (Input{Keys: 2, MotionSeconds: 1, ActiveSeconds: 2, WindowSwitches: 1}) {
		t.Fatalf("%+v", *in)
	}
	if in := c.last(t0.Add(62 * time.Second)); in.Keys != 0 || in.MotionSeconds != 1 {
		t.Fatalf("after a minute: %+v", *in)
	}
	if in := c.last(t0.Add(time.Hour)); *in != (Input{}) {
		t.Fatalf("after an hour: %+v", *in)
	}
}

func TestPadIgnoresDrift(t *testing.T) {
	var p pad
	if p.button(1) || p.axis(0, 32768, 65535) {
		t.Fatal("the first reading isn't input")
	}
	for i := range int64(100) { // noise and slow drift around rest
		if p.axis(0, 32768+i*20-1000, 65535) {
			t.Fatal("drift counted")
		}
	}
	if !p.axis(0, 60000, 65535) || p.axis(0, 60100, 65535) || !p.axis(0, 32768, 65535) {
		t.Fatal("a push and its release count once each")
	}
	if !p.button(3) || p.button(3) {
		t.Fatal("a button counts when it changes")
	}
}

func TestForeground(t *testing.T) {
	var f foreground
	var in rhythm
	used := map[int]float64{1: 10, 2: 50}
	cpu := func(pid int) (float64, bool) { return used[pid], true }
	see := func(pid int, sec float64) int {
		return len(f.observe(pid, t0.Add(time.Duration(sec*float64(time.Second))), &in, cpu))
	}
	if see(1, 0) != 0 || see(2, 1) != 0 {
		t.Fatal("busy before it was measured")
	}
	used[2] += 3
	if see(2, 7) != 1 || see(2, 8) != 1 {
		t.Fatal("half a core isn't busy")
	}
	if see(2, 13) != 0 {
		t.Fatal("idle app still busy")
	}
	if got := in.last(t0.Add(14 * time.Second)).WindowSwitches; got != 1 {
		t.Fatalf("%d switches", got)
	}
}

func TestArrivals(t *testing.T) {
	ids := []string{"hub", "keyboard"}
	a := arrivals{kind: KindBluetooth, list: func() ([]string, bool) { return ids, true }}
	at := func(sec int) int { return len(a.evidence(t0.Add(time.Duration(sec) * time.Second))) }
	run := func(from, to int) (n int) {
		for s := from; s <= to; s += 5 {
			n = at(s)
		}
		return n
	}
	if run(0, 60) != 0 {
		t.Fatal("what was there at the start isn't new")
	}
	ids = append(ids, "phone")
	if run(65, 70) != 1 {
		t.Fatal("a new device wasn't noticed")
	}
	if run(75, 300) != 0 {
		t.Fatal("counts for too long")
	}
	ids = ids[:2]
	run(305, 400)
	ids = append(ids, "phone")
	if run(405, 500) != 0 {
		t.Fatal("a device at the edge of range counted again")
	}
	ids = append(ids, "dock")
	if at(500+8*3600) != 0 || run(505+8*3600, 520+8*3600) != 0 {
		t.Fatal("devices turning up at a wake counted")
	}
}
