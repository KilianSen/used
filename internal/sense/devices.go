package sense

import "time"

// arrivals notices devices being plugged in, or connecting over Bluetooth
// (a phone or watch coming into range, a headset switched on): usually a
// person. Devices that come back within deviceForget (a flaky cable, a KVM
// switch, the edge of radio range) and whatever turns up around a start or a
// wake don't count.
type arrivals struct {
	kind   string // KindDevice or KindBluetooth
	seen   map[string]time.Time
	at     time.Time // last look
	quiet  time.Time // nothing counts until then
	latest time.Time
	list   func() ([]string, bool)
}

const (
	deviceEvery  = 5 * time.Second
	deviceQuiet  = 30 * time.Second
	deviceForget = 10 * time.Minute
	deviceCounts = 2 * time.Minute // how long an arrival is evidence
)

func (a *arrivals) evidence(now time.Time) []Evidence {
	if now.Round(0).Before(a.at) {
		a.at, a.latest = time.Time{}, time.Time{} // the clock was set back: start over
	}
	// Wall clock: Go's other clock stops during sleep.
	if gap := now.Round(0).Sub(a.at); gap >= deviceEvery {
		if ids, ok := a.list(); ok {
			if gap > deviceQuiet {
				a.quiet = now.Round(0).Add(deviceQuiet)
			}
			a.look(ids, now.Round(0))
		}
	}
	if a.latest.IsZero() || now.Round(0).Sub(a.latest) > deviceCounts {
		return nil
	}
	return []Evidence{{Kind: a.kind}}
}

func (a *arrivals) look(ids []string, now time.Time) {
	if a.seen == nil {
		a.seen = map[string]time.Time{}
	}
	for _, id := range ids {
		if _, known := a.seen[id]; !known && !now.Before(a.quiet) {
			a.latest = now
		}
		a.seen[id] = now
	}
	for id, t := range a.seen {
		if now.Sub(t) > deviceForget {
			delete(a.seen, id)
		}
	}
	a.at = now
}
