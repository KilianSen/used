//go:build darwin

package sense

import "time"

// The window server counts hardware events per type. Counting needs no
// permission; seeing the events would.
var cgEvents = [...]struct {
	event uint32 // CGEventType
	kind  inputKind
}{
	{10, inputKey},   // keyDown, without repeats
	{12, inputKey},   // flagsChanged: a modifier, down or up
	{1, inputClick},  // leftMouseDown
	{3, inputClick},  // rightMouseDown
	{25, inputClick}, // otherMouseDown
	{22, inputClick}, // scrollWheel
	{5, inputMotion}, // mouseMoved
	{6, inputMotion}, // leftMouseDragged
	{7, inputMotion}, // rightMouseDragged
	{27, inputMotion},
	// Letting go is input, but not another press.
	{11, inputMotion}, // keyUp
	{2, inputMotion},  // leftMouseUp
	{4, inputMotion},  // rightMouseUp
	{26, inputMotion}, // otherMouseUp
}

// inputCounters turns the counters into a rhythm.
type inputCounters struct {
	prev   [len(cgEvents)]uint32
	polled time.Time
	works  bool      // they have moved at least once
	missed time.Time // last input they didn't show (volume keys, gestures, …)
}

// poll adds what came in since the last call. It returns nil while the
// counters don't tell the whole story: zeros would make real input look like
// a bump. lastInput comes from the idle time, read before the counters.
func (c *inputCounters) poll(cur [len(cgEvents)]uint32, lastInput, now time.Time, in *rhythm) *Input {
	first := c.polled.IsZero()
	moved := false
	for i, e := range cgEvents {
		n := int(int32(cur[i] - c.prev[i])) // right across a wraparound; negative after a reset
		if first || n <= 0 {
			continue
		}
		moved = true
		in.add(e.kind, n, now)
	}
	if !first && !moved && lastInput.After(c.polled) {
		c.missed = now
	}
	c.prev, c.polled = cur, now
	c.works = c.works || moved
	if !c.works || !c.missed.IsZero() && now.Sub(c.missed) < time.Minute {
		return nil
	}
	return in.last(now)
}
