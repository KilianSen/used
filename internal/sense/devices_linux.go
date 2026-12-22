//go:build linux

package sense

import (
	"context"
	"os"
	"strconv"
	"strings"
	"time"

	"github.com/godbus/dbus/v5"
)

const usbRoot = "/sys/bus/usb/devices"

// usbDevices lists the USB devices plugged in now.
func usbDevices() ([]string, bool) { return usbDevicesIn(usbRoot) }

func usbDevicesIn(root string) ([]string, bool) {
	entries, err := os.ReadDir(root)
	if err != nil {
		return nil, false
	}
	var ids []string
	for _, e := range entries {
		name := e.Name()
		if strings.HasPrefix(name, "usb") || strings.Contains(name, ":") {
			continue // root hubs, and the functions of a device
		}
		dir := root + "/" + name
		id := readString(dir+"/idVendor") + ":" + readString(dir+"/idProduct")
		if id == ":" {
			continue // unplugged just now
		}
		if serial := readString(dir + "/serial"); serial != "" {
			id += " " + serial
		} else {
			id += " @" + name // the port it's in
		}
		ids = append(ids, id)
	}
	return ids, true
}

// bluetooth lists connected Bluetooth devices: from BlueZ, or if that never
// answered from the kernel, which only tells how many there are.
type bluetooth struct {
	bus   *dbus.Conn
	bluez bool // BlueZ has answered before
}

const bluezTimeout = time.Second

func (b *bluetooth) list() ([]string, bool) {
	if b.bus != nil {
		ctx, cancel := context.WithTimeout(context.Background(), bluezTimeout)
		defer cancel()
		var objects map[dbus.ObjectPath]map[string]map[string]dbus.Variant
		if b.bus.Object("org.bluez", "/").CallWithContext(ctx, "org.freedesktop.DBus.ObjectManager.GetManagedObjects",
			dbus.FlagNoAutoStart).Store(&objects) == nil {
			b.bluez = true
			return bluezConnected(objects), true
		}
	}
	if b.bluez {
		return nil, false // restarting; other ids would look like new devices
	}
	entries, err := os.ReadDir("/sys/class/bluetooth")
	if err != nil {
		return nil, false
	}
	var names []string
	for _, e := range entries {
		names = append(names, e.Name())
	}
	return kernelConnected(names), true
}

func bluezConnected(objects map[dbus.ObjectPath]map[string]map[string]dbus.Variant) []string {
	var ids []string
	for _, ifaces := range objects {
		dev := ifaces["org.bluez.Device1"]
		on, _ := dev["Connected"].Value().(bool)
		if addr, _ := dev["Address"].Value().(string); on && addr != "" {
			ids = append(ids, addr)
		}
	}
	return ids
}

// kernelConnected numbers the connections (hci0:HANDLE) of each adapter. A
// device gets another handle each time it connects, so the handle would make
// every reconnect look new. One more connection than lately is new.
func kernelConnected(names []string) []string {
	n := map[string]int{}
	var ids []string
	for _, name := range names {
		if adapter, _, ok := strings.Cut(name, ":"); ok {
			n[adapter]++
			ids = append(ids, adapter+"#"+strconv.Itoa(n[adapter]))
		}
	}
	return ids
}
