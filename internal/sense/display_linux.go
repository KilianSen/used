//go:build linux

package sense

import (
	"path/filepath"
	"strings"
	"time"

	"github.com/godbus/dbus/v5"
)

// screen reads the state of the displays and the lid.
type screen struct {
	lid     bool // the machine has one
	checked time.Time
}

const (
	swLid    = 0
	lidCheck = time.Minute // its driver may load after us
)

// connector is a display output, as in /sys/class/drm/card0-HDMI-A-1.
type connector struct {
	name      string // "HDMI-A-1"
	connected bool
	dpms      string // On | Off | …, "" = can't be trusted
}

// internal: a laptop's own panel.
func (c connector) internal() bool {
	return strings.HasPrefix(c.name, "eDP") || strings.HasPrefix(c.name, "LVDS") || strings.HasPrefix(c.name, "DSI")
}

// displayState: off when no connected display is on. Behind a closed lid
// nobody sees the panel, whatever it says.
func displayState(all []connector, lid string) string {
	connected, off := 0, 0
	for _, c := range all {
		if !c.connected || lid == "closed" && c.internal() {
			continue
		}
		connected++
		switch c.dpms {
		case "On":
			return onOff(true)
		case "Off":
			off++
		}
	}
	switch {
	case len(all) == 0: // a driver that doesn't list its outputs
		return ""
	case connected == 0 && lid == "closed", connected > 0 && off == connected:
		return onOff(false)
	}
	return ""
}

func connectors() []connector {
	dirs, _ := filepath.Glob("/sys/class/drm/card*-*")
	var out []connector
	for _, d := range dirs {
		_, name, _ := strings.Cut(filepath.Base(d), "-")
		c := connector{name: name, connected: readString(d+"/status") == "connected"}
		if c.connected {
			c.dpms = readString(d + "/dpms")
			// Nvidia's X driver goes around the kernel, which then thinks
			// that nothing is shown.
			if c.dpms == "Off" && readString(d+"/enabled") == "disabled" {
				if drv, _ := filepath.EvalSymlinks(d + "/device/device/driver"); filepath.Base(drv) == "nvidia" {
					c.dpms = ""
				}
			}
		}
		out = append(out, c)
	}
	return out
}

func (s *screen) read(bus *dbus.Conn, now time.Time, r *Reading) {
	if !s.lid && now.Sub(s.checked) >= lidCheck {
		s.lid, s.checked = hasLid(), now
	}
	if s.lid && bus != nil {
		// Without a lid logind says "open", hence the check.
		v, err := bus.Object("org.freedesktop.login1", "/org/freedesktop/login1").
			GetProperty("org.freedesktop.login1.Manager.LidClosed")
		if closed, ok := v.Value().(bool); err == nil && ok {
			r.Lid = openClosed(!closed)
		}
	}
	r.Display = displayState(connectors(), r.Lid)
}

func hasLid() bool {
	if acpi, _ := filepath.Glob("/proc/acpi/button/lid/*"); len(acpi) > 0 {
		return true
	}
	devices, _ := filepath.Glob("/sys/class/input/event*/device/capabilities/sw")
	for _, d := range devices {
		if hasBit(readString(d), swLid) {
			return true
		}
	}
	return false
}
