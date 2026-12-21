package power

import (
	"fmt"
	"regexp"
	"time"
	"unsafe"

	"golang.org/x/sys/windows"
)

var (
	kernelbase      = windows.NewLazySystemDLL("kernelbase.dll")
	pInterrupt      = kernelbase.NewProc("QueryInterruptTime")
	pUnbiased       = kernelbase.NewProc("QueryUnbiasedInterruptTime")
	pGetTickCount64 = kernelbase.NewProc("GetTickCount64")

	wevtapi    = windows.NewLazySystemDLL("wevtapi.dll")
	pEvtQuery  = wevtapi.NewProc("EvtQuery")
	pEvtNext   = wevtapi.NewProc("EvtNext")
	pEvtRender = wevtapi.NewProc("EvtRender")
	pEvtClose  = wevtapi.NewProc("EvtClose")
)

// Slept is the total time asleep or hibernated since the last cold boot
// (Fast Startup counts as hibernation).
func Slept() time.Duration {
	if pInterrupt.Find() != nil || pUnbiased.Find() != nil {
		return 0
	}
	var total, awake uint64                                   // 100 ns units
	_, _, _ = pUnbiased.Call(uintptr(unsafe.Pointer(&awake))) // stops during sleep; read first
	_, _, _ = pInterrupt.Call(uintptr(unsafe.Pointer(&total)))
	if total < awake {
		return 0
	}
	return time.Duration(total-awake) * 100
}

// BootTime is when Windows last started cold, in wall-clock time.
func BootTime() time.Time {
	ms, _, _ := pGetTickCount64.Call()
	return time.Now().Round(0).Add(-time.Duration(ms) * time.Millisecond)
}

// shuttingDown: the service manager tells us (ErrShutdown).
func shuttingDown() bool { return false }

// WentDownAt: the service manager told us at the time.
func WentDownAt(time.Time) bool { return false }

var bootType = regexp.MustCompile(`Name=['"]BootType['"]>(\d+)<`)

// WokeFrom reads what the kernel logged when it came back from the sleep
// that began at since: event 27 has the boot type, and a plain suspend logs
// none. The event can appear a few seconds after waking.
func WokeFrom(since time.Time) Sleep {
	switch n, ok := bootTypeSince(since); {
	case ok && n == "1":
		return FastStartup
	case ok && n == "2":
		return Hibernated
	}
	return Suspended
}

func bootTypeSince(since time.Time) (string, bool) {
	xml, ok := newestEvent(fmt.Sprintf(
		"*[System[Provider[@Name='Microsoft-Windows-Kernel-Boot'] and EventID=27 and TimeCreated[@SystemTime>='%s']]]", eventTime(since)))
	m := bootType.FindStringSubmatch(xml)
	if !ok || m == nil {
		return "", false
	}
	return m[1], true
}

// RanAfter reports whether the System log has entries from between last and
// the boot, with some margin: then the machine outlived the daemon.
func RanAfter(last, boot time.Time) bool {
	from, to := last.Add(2*time.Minute), boot.Add(-time.Minute)
	if !from.Before(to) {
		return false
	}
	_, ok := newestEvent(fmt.Sprintf("*[System[TimeCreated[@SystemTime>='%s' and @SystemTime<='%s']]]", eventTime(from), eventTime(to)))
	return ok
}

func eventTime(t time.Time) string { return t.UTC().Format("2006-01-02T15:04:05.000Z") }

// newestEvent returns the newest event of the System log that matches.
func newestEvent(xpath string) (string, bool) {
	const channelPath, reverse, renderXML = 0x1, 0x200, 1
	channel, _ := windows.UTF16PtrFromString("System")
	query, _ := windows.UTF16PtrFromString(xpath)
	if pEvtQuery.Find() != nil {
		return "", false
	}
	res, _, _ := pEvtQuery.Call(0, uintptr(unsafe.Pointer(channel)), uintptr(unsafe.Pointer(query)), channelPath|reverse)
	if res == 0 {
		return "", false
	}
	defer pEvtClose.Call(res)
	var ev uintptr
	var n uint32
	if ok, _, _ := pEvtNext.Call(res, 1, uintptr(unsafe.Pointer(&ev)), 1000, 0, uintptr(unsafe.Pointer(&n))); ok == 0 || n == 0 {
		return "", false
	}
	defer pEvtClose.Call(ev)
	buf := make([]uint16, 16<<10)
	var size, props uint32
	if ok, _, _ := pEvtRender.Call(0, ev, renderXML, uintptr(len(buf)*2), uintptr(unsafe.Pointer(&buf[0])),
		uintptr(unsafe.Pointer(&size)), uintptr(unsafe.Pointer(&props))); ok == 0 {
		return "", true // there is one, too long to read
	}
	return windows.UTF16ToString(buf), true
}
