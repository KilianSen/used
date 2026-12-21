package power

import (
	"testing"
	"unsafe"

	"golang.org/x/sys/windows"
)

func TestPowerCaps(t *testing.T) {
	var c powerCaps
	if s, a, h := unsafe.Sizeof(c), unsafe.Offsetof(c.AoAc), unsafe.Offsetof(c.HiberFileType); s != 76 || a != 20 || h != 22 {
		t.Fatalf("layout: size %d, AoAc at %d, HiberFileType at %d", s, a, h)
	}
	for _, x := range []struct {
		name             string
		c                powerCaps
		sleep, hibernate bool
	}{
		{"desktop", powerCaps{S3: 1, S4: 1, HiberFilePresent: 1, HiberFileType: 2}, true, true},
		{"Fast Startup only", powerCaps{S3: 1, S4: 1, HiberFilePresent: 1, HiberFileType: 1}, true, false},
		{"Modern Standby", powerCaps{AoAc: 1, S4: 1, HiberFilePresent: 1, HiberFileType: 2}, false, true},
		{"no hiberfile", powerCaps{S3: 1, S4: 1}, true, false},
		{"VM", powerCaps{S5: 1}, false, false},
	} {
		if s, h := canCaps(ActSleep, x.c), canCaps(ActHibernate, x.c); (s == nil) != x.sleep || (h == nil) != x.hibernate {
			t.Errorf("%s: sleep %v, hibernate %v", x.name, s, h)
		}
	}
}

func TestAwakeRequest(t *testing.T) {
	for state, blocked := range map[uint32]bool{0: false, 0x4: false, 0x1: true, 0x2: true, 0x40: true} { // 0x4: ES_USER_PRESENT
		if err := awakeRequest(ActSleep, state); (err != nil) != blocked {
			t.Errorf("%#x: %v", state, err)
		}
	}
	state, err := executionState()
	if err != nil {
		t.Fatal(err)
	}
	t.Logf("execution state %#x", state)
}

func TestShutdownError(t *testing.T) {
	if shutdownError(nil) != nil {
		t.Error("success read as an error")
	}
	for _, e := range []error{windows.ERROR_MACHINE_LOCKED, windows.ERROR_SHUTDOWN_USERS_LOGGED_ON, windows.ERROR_ACCESS_DENIED} {
		t.Log(shutdownError(e))
	}
}
