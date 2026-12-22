package sense

import (
	"sync"
	"time"
)

// Input is how input came in over the last minute: enough to tell someone
// working from a desk that was bumped, and nothing about what was typed.
type Input struct {
	Keys           int `json:"keys"`           // key presses
	Clicks         int `json:"clicks"`         // buttons, wheel, touch
	Controller     int `json:"controller"`     // game controller buttons and sticks
	MotionSeconds  int `json:"motion_seconds"` // seconds with pointer movement
	ActiveSeconds  int `json:"active_seconds"` // seconds with any input
	WindowSwitches int `json:"window_switches"`
}

// Deliberate: something a bump or a jittery mouse doesn't do.
func (i Input) Deliberate() bool { return i.Keys+i.Clicks+i.Controller > 0 }

type inputKind int

const (
	inputKey inputKind = iota
	inputClick
	inputController
	inputMotion
	inputWindow // a window switch: not input itself
	inputKinds
)

// rhythm counts input per second over the last minute.
type rhythm struct {
	mu   sync.Mutex
	secs [60]struct {
		sec int64
		n   [inputKinds]int
	}
}

//nolint:unparam // macOS counts several at once
func (c *rhythm) add(k inputKind, n int, now time.Time) {
	if n <= 0 {
		return
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	s := now.Unix()
	b := &c.secs[s%60]
	if b.sec != s {
		b.sec, b.n = s, [inputKinds]int{}
	}
	b.n[k] += n
}

func (c *rhythm) last(now time.Time) *Input {
	c.mu.Lock()
	defer c.mu.Unlock()
	var in Input
	for _, b := range c.secs {
		if age := now.Unix() - b.sec; age < 0 || age >= 60 {
			continue
		}
		in.Keys += b.n[inputKey]
		in.Clicks += b.n[inputClick]
		in.Controller += b.n[inputController]
		in.WindowSwitches += b.n[inputWindow]
		if b.n[inputMotion] > 0 {
			in.MotionSeconds++
		}
		if b.n[inputKey]+b.n[inputClick]+b.n[inputController]+b.n[inputMotion] > 0 {
			in.ActiveSeconds++
		}
	}
	return &in
}

// pad follows one game controller. Sticks never rest quite still, so an axis
// counts only once it has moved an eighth of its range.
type pad struct {
	known   bool
	buttons uint32
	axes    map[int]int64
}

func (p *pad) button(state uint32) (moved bool) {
	moved = p.known && state != p.buttons
	p.buttons, p.known = state, true
	return moved
}

//nolint:unparam // not used on macOS yet
func (p *pad) axis(id int, value, span int64) (moved bool) {
	if p.axes == nil {
		p.axes = map[int]int64{}
	}
	ref, ok := p.axes[id]
	if d := value - ref; ok && d <= span/8 && d >= -span/8 {
		return false
	}
	p.axes[id] = value
	return ok
}
