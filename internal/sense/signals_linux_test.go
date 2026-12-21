//go:build linux

package sense

import (
	"os"
	"path/filepath"
	"slices"
	"testing"

	"github.com/godbus/dbus/v5"
)

func TestDisplayState(t *testing.T) {
	panel := func(dpms string) connector { return connector{"eDP-1", true, dpms} }
	ext := func(dpms string) connector { return connector{"HDMI-A-1", true, dpms} }
	empty := connector{name: "DP-1"}
	for _, tc := range []struct {
		name string
		all  []connector
		lid  string
		want string
	}{
		{"on", []connector{panel("On"), empty}, "open", "on"},
		{"off", []connector{panel("Off"), empty}, "open", "off"},
		{"one of two on", []connector{panel("Off"), ext("On")}, "open", "on"},
		{"both off", []connector{panel("Off"), ext("Off")}, "", "off"},
		{"one unknown", []connector{panel("Off"), ext("")}, "", ""},
		{"nothing connected", []connector{empty}, "", ""},
		{"no outputs listed", nil, "closed", ""},
		{"lid closed", []connector{panel("On"), empty}, "closed", "off"},
		{"lid closed, docked", []connector{panel("Off"), ext("On")}, "closed", "on"},
		{"lid closed, docked, blank", []connector{panel("On"), ext("Off")}, "closed", "off"},
	} {
		if got := displayState(tc.all, tc.lid); got != tc.want {
			t.Errorf("%s: got %q, want %q", tc.name, got, tc.want)
		}
	}
}

func TestUSBDevices(t *testing.T) {
	root := t.TempDir()
	for path, content := range map[string]string{
		"usb1/idVendor": "1d6b", "1-0:1.0/bInterfaceClass": "09",
		"1-1/idVendor": "046d\n", "1-1/idProduct": "c52b\n",
		"1-1:1.0/bInterfaceClass": "03",
		"1-2.4/idVendor":          "0781", "1-2.4/idProduct": "5581", "1-2.4/serial": "4C53\n",
	} {
		p := filepath.Join(root, path)
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte(content), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	got, ok := usbDevicesIn(root)
	if want := []string{"046d:c52b @1-1", "0781:5581 4C53"}; !ok || !slices.Equal(got, want) {
		t.Errorf("got %q %t, want %q", got, ok, want)
	}
	if _, ok := usbDevicesIn(root + "/none"); ok {
		t.Error("ok without a USB bus")
	}
}

func TestBluetooth(t *testing.T) {
	device := func(addr string, on bool) map[string]map[string]dbus.Variant {
		return map[string]map[string]dbus.Variant{"org.bluez.Device1": {
			"Address": dbus.MakeVariant(addr), "Connected": dbus.MakeVariant(on),
		}}
	}
	got := bluezConnected(map[dbus.ObjectPath]map[string]map[string]dbus.Variant{
		"/org/bluez/hci0":       {"org.bluez.Adapter1": {"Address": dbus.MakeVariant("00:00")}},
		"/org/bluez/hci0/dev_1": device("AA:01", true),
		"/org/bluez/hci0/dev_2": device("AA:02", false),
	})
	if want := []string{"AA:01"}; !slices.Equal(got, want) {
		t.Errorf("BlueZ: got %q, want %q", got, want)
	}
	got = kernelConnected([]string{"hci0", "hci0:256", "hci0:3585", "hci1", "hci1:11"})
	if want := []string{"hci0#1", "hci0#2", "hci1#1"}; !slices.Equal(got, want) {
		t.Errorf("kernel: got %q, want %q", got, want)
	}
}

func TestCameraUsers(t *testing.T) {
	names := map[int]string{1: "wireplumber", 2: "pipewire", 3: "zoom"}
	comm := func(pid int) string { return names[pid] }
	v0 := []string{"/dev/video0"}
	for _, tc := range []struct {
		name    string
		holders map[int][]string
		want    []int
	}{
		{"idle, libcamera", map[int][]string{1: v0, 2: v0}, nil},
		{"streaming through PipeWire", map[int][]string{2: v0}, []int{2}},
		{"another camera through PipeWire", map[int][]string{1: v0, 2: {"/dev/video0", "/dev/video2"}}, []int{2}},
		{"an app itself", map[int][]string{1: v0, 2: v0, 3: v0}, []int{3}},
	} {
		if got := cameraUsers(tc.holders, comm); !slices.Equal(got, tc.want) {
			t.Errorf("%s: got %v, want %v", tc.name, got, tc.want)
		}
	}
}

func TestCanCapture(t *testing.T) {
	for udev, want := range map[string]bool{
		"I:1\nE:ID_V4L_CAPABILITIES=:capture:\nE:X=1": true,
		"E:ID_V4L_CAPABILITIES=:\n":                   false, // a webcam's metadata, a codec
		"E:ID_V4L_CAPABILITIES=:video_output:\n":      false,
		"":                                            true,
	} {
		if got := canCapture(udev); got != want {
			t.Errorf("canCapture(%q) = %t", udev, got)
		}
	}
}

func TestOpenFiles(t *testing.T) {
	f, err := os.Create(filepath.Join(t.TempDir(), "video0"))
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	if got := openFiles(os.Getpid(), []string{f.Name()}); !slices.Equal(got, []string{f.Name()}) {
		t.Errorf("got %q", got)
	}
}

func TestXProperties(t *testing.T) {
	if got := card32s([]byte{1, 0, 0, 0, 0, 1, 0, 0, 9}); !slices.Equal(got, []uint32{1, 256}) {
		t.Errorf("card32s: got %v", got)
	}
	for _, tc := range []struct {
		a, b string
		want bool
	}{{"", "pc", true}, {"PC\x00", "pc.lan", true}, {"pc.lan", "pc", true}, {"other", "pc", false}} {
		if got := sameHost(tc.a, tc.b); got != tc.want {
			t.Errorf("sameHost(%q, %q) = %t", tc.a, tc.b, got)
		}
	}
}
