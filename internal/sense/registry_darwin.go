//go:build darwin

package sense

import (
	"fmt"

	"github.com/KilianSen/used/internal/macos"
)

// registry reads the IORegistry: what the kernel knows about the hardware.
// Reading it (unlike opening a device) needs no permission.
type registry struct {
	matching         func(name string) uintptr
	matchingService  func(port uint32, match uintptr) uint32
	matchingServices func(port uint32, match uintptr, iter *uint32) int32
	next             func(iter uint32) uint32
	valid            func(iter uint32) int32
	release          func(object uint32) int32
	property         func(entry uint32, key, alloc uintptr, opts uint32) uintptr

	power uint32 // IOPMrootDomain, kept for the life of the process

	keyLid                                     uintptr
	keyVendor, keyProduct, keyPlace, keyPort   uintptr // USB
	keyTransport, keySerial                    uintptr // HID
	keyHIDVendor, keyHIDProduct, keyHIDAddress uintptr
}

// usbInternal is kIOUSBHostPortTypeInternal: part of the machine.
const usbInternal = 2

// How IOHIDDevice names a Bluetooth connection (IOHIDKeys.h); the spelling
// with spaces is what older systems use.
var bluetoothTransports = map[string]bool{
	"Bluetooth": true, "BluetoothLowEnergy": true, "Bluetooth Low Energy": true, "BT-AACP": true,
}

func newRegistry() *registry {
	g := &registry{}
	macos.Func(&g.matching, macos.IOKit, "IOServiceMatching")
	macos.Func(&g.matchingService, macos.IOKit, "IOServiceGetMatchingService")
	macos.Func(&g.matchingServices, macos.IOKit, "IOServiceGetMatchingServices")
	macos.Func(&g.next, macos.IOKit, "IOIteratorNext")
	macos.Func(&g.valid, macos.IOKit, "IOIteratorIsValid")
	macos.Func(&g.release, macos.IOKit, "IOObjectRelease")
	macos.Func(&g.property, macos.IOKit, "IORegistryEntryCreateCFProperty")
	g.keyLid = macos.Str("AppleClamshellState")
	g.keyVendor, g.keyProduct = macos.Str("idVendor"), macos.Str("idProduct")
	g.keyPlace, g.keyPort = macos.Str("locationID"), macos.Str("USBPortType")
	g.keyTransport, g.keySerial = macos.Str("Transport"), macos.Str("SerialNumber")
	g.keyHIDVendor, g.keyHIDProduct = macos.Str("VendorID"), macos.Str("ProductID")
	g.keyHIDAddress = macos.Str("LocationID")
	g.power = g.service("IOPMrootDomain")
	return g
}

// service finds the one object of a class, 0 if there is none.
func (g *registry) service(class string) uint32 {
	return g.matchingService(0, g.matching(class)) // consumes the matching dict
}

// each calls fn for every object of a class; false = the list isn't complete.
func (g *registry) each(class string, fn func(entry uint32)) bool {
	var iter uint32
	if g.matchingServices(0, g.matching(class), &iter) != 0 { // consumes the matching dict
		return false
	}
	if iter == 0 {
		return true // none
	}
	defer g.release(iter)
	for e := g.next(iter); e != 0; e = g.next(iter) {
		fn(e)
		g.release(e)
	}
	return g.valid(iter) != 0 // invalid: the registry changed meanwhile
}

func (g *registry) number(entry uint32, key uintptr) int64 {
	v := g.property(entry, key, 0, 0)
	defer macos.Release(v)
	return macos.Int(v)
}

func (g *registry) text(entry uint32, key uintptr) string {
	v := g.property(entry, key, 0, 0)
	defer macos.Release(v)
	return macos.String(v)
}

func (g *registry) lid() string {
	if g.power == 0 {
		return ""
	}
	closed := g.property(g.power, g.keyLid, 0, 0)
	if closed == 0 {
		return "" // no lid
	}
	defer macos.Release(closed)
	return openClosed(!macos.Bool(closed))
}

// usbDevices names devices by model and port: registry IDs change with every
// replug, so a flaky cable would look like new devices.
func (g *registry) usbDevices() (ids []string, ok bool) {
	ok = g.each("IOUSBHostDevice", func(e uint32) {
		if g.number(e, g.keyPort) != usbInternal {
			ids = append(ids, fmt.Sprintf("%x:%x@%x", g.number(e, g.keyVendor), g.number(e, g.keyProduct), g.number(e, g.keyPlace)))
		}
	})
	return ids, ok
}

// bluetoothDevices lists only what acts as an input device (mice, keyboards,
// controllers, some headsets). Phones and watches would need IOBluetooth,
// which asks for permission.
func (g *registry) bluetoothDevices() (ids []string, ok bool) {
	ok = g.each("IOHIDDevice", func(e uint32) {
		if !bluetoothTransports[g.text(e, g.keyTransport)] {
			return
		}
		id := g.text(e, g.keySerial) // the Bluetooth address, as a rule
		if id == "" {
			id = fmt.Sprintf("%x:%x@%x", g.number(e, g.keyHIDVendor), g.number(e, g.keyHIDProduct), g.number(e, g.keyHIDAddress))
		}
		ids = append(ids, id)
	})
	return ids, ok
}
