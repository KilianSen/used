package sense

import (
	"time"

	"github.com/shirou/gopsutil/v4/process"
)

// foreground follows the app in front: how often it changes, and whether it
// is busy. Only its PID is used, never its name or title.
type foreground struct {
	pid  int
	cpu  float64 // seconds used when last measured
	at   time.Time
	busy bool
}

const (
	foregroundEvery = 5 * time.Second
	foregroundBusy  = 0.2 // of one core
)

func cpuSeconds(pid int) (float64, bool) {
	p, err := process.NewProcess(int32(pid))
	if err != nil {
		return 0, false
	}
	t, err := p.Times()
	if err != nil {
		return 0, false
	}
	return t.User + t.System, true
}

// observe takes the PID in front (0 = none) and returns evidence if it's busy.
func (f *foreground) observe(pid int, now time.Time, in *rhythm, cpu func(int) (float64, bool)) []Evidence {
	switch {
	case pid != f.pid:
		if f.pid != 0 && pid != 0 {
			in.add(inputWindow, 1, now)
		}
		f.pid, f.busy, f.at = pid, false, now
		if pid != 0 {
			f.cpu, _ = cpu(pid)
		}
	case pid != 0 && now.Sub(f.at) >= foregroundEvery:
		used, ok := cpu(pid)
		f.busy = ok && (used-f.cpu)/now.Sub(f.at).Seconds() >= foregroundBusy
		f.cpu, f.at = used, now
	}
	if !f.busy {
		return nil
	}
	return []Evidence{{Kind: KindForeground, PID: pid}}
}
