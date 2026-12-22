//go:build linux

package sense

import (
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"time"
)

// cameras finds the processes that have a camera open: our own, or everyone's
// as root.
type cameras struct {
	at     time.Time
	cached []Evidence
}

// cameraEvery: looking through every open file of every process adds up. Must
// stay below presence.evidence_hold (30 s), or a call would flicker.
const cameraEvery = 15 * time.Second

func (c *cameras) evidence(now time.Time) []Evidence {
	if !c.at.IsZero() && now.Sub(c.at) < cameraEvery {
		return c.cached
	}
	c.at, c.cached = now, nil
	devices := cameraDevices()
	if len(devices) == 0 {
		return nil // the usual case on a desktop: no need to look at processes
	}
	holders := map[int][]string{}
	for _, pid := range pids() {
		if held := openFiles(pid, devices); len(held) > 0 {
			holders[pid] = held
		}
	}
	for _, pid := range cameraUsers(holders, func(pid int) string {
		return readString("/proc/" + strconv.Itoa(pid) + "/comm")
	}) {
		c.cached = append(c.cached, Evidence{Kind: KindCamera, PID: pid, Detail: "camera"})
	}
	return c.cached
}

// cameraUsers drops the sound and video daemons that keep cameras open while
// nobody uses them. WirePlumber only looks for cameras and never streams.
// PipeWire streams for apps, but with libcamera both hold on to the camera
// all the time, so PipeWire counts only on its own.
func cameraUsers(holders map[int][]string, comm func(int) string) []int {
	var watched []string
	names := map[int]string{}
	for pid, devices := range holders {
		names[pid] = comm(pid)
		if names[pid] == "wireplumber" {
			watched = append(watched, devices...)
		}
	}
	var out []int
	for pid, devices := range holders {
		switch names[pid] {
		case "wireplumber":
			continue
		case "pipewire":
			if !slices.ContainsFunc(devices, func(d string) bool { return !slices.Contains(watched, d) }) {
				continue
			}
		}
		out = append(out, pid)
	}
	slices.Sort(out)
	return out
}

// cameraDevices leaves out video devices that can't record, like the
// decoders of a Raspberry Pi. udev knows; asking the device would wake it.
func cameraDevices() []string {
	paths, _ := filepath.Glob("/dev/video*")
	return slices.DeleteFunc(paths, func(path string) bool {
		dev := readString("/sys/class/video4linux/" + filepath.Base(path) + "/dev")
		return dev != "" && !canCapture(readString("/run/udev/data/c"+dev))
	})
}

func canCapture(udev string) bool {
	for line := range strings.Lines(udev) {
		if caps, ok := strings.CutPrefix(line, "E:ID_V4L_CAPABILITIES="); ok {
			return strings.Contains(caps, ":capture:")
		}
	}
	return true // udev didn't look
}

func openFiles(pid int, wanted []string) []string {
	dir := "/proc/" + strconv.Itoa(pid) + "/fd"
	d, err := os.Open(dir)
	if err != nil {
		return nil
	}
	defer d.Close()
	fds, _ := d.Readdirnames(-1)
	var out []string
	for _, fd := range fds {
		if to, err := os.Readlink(dir + "/" + fd); err == nil && slices.Contains(wanted, to) {
			out = append(out, to)
		}
	}
	return out
}
