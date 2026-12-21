package sense

import (
	"strings"
	"unsafe"

	"golang.org/x/sys/windows"
	"golang.org/x/sys/windows/registry"
)

// Windows notes in the registry which app uses the camera (what the privacy
// indicator shows): a start time without a stop time. A crashed app leaves
// that behind, so it counts only while the app runs.

const consentStore = `Software\Microsoft\Windows\CurrentVersion\CapabilityAccessManager\ConsentStore\webcam`

var pGetPackageFamilyName = kernel32.NewProc("GetPackageFamilyName")

func cameras() []Evidence {
	packaged := camerasIn(consentStore)
	var paths []string
	for _, k := range camerasIn(consentStore + `\NonPackaged`) {
		paths = append(paths, strings.ReplaceAll(k, "#", `\`))
	}
	if len(packaged)+len(paths) == 0 {
		return nil // the usual case: no need to look at processes
	}
	var out []Evidence
	eachProcess(func(pid uint32, h windows.Handle) {
		path, family := imagePath(h), ""
		if len(packaged) > 0 {
			family = packageFamily(h)
		}
		if containsFold(paths, path) || containsFold(packaged, family) {
			out = append(out, Evidence{Kind: KindCamera, PID: int(pid), Detail: "camera"})
		}
	})
	return out
}

func containsFold(list []string, s string) bool {
	for _, l := range list {
		if s != "" && strings.EqualFold(l, s) {
			return true
		}
	}
	return false
}

// camerasIn lists the apps under key that are using the camera.
func camerasIn(key string) []string {
	k, err := registry.OpenKey(registry.CURRENT_USER, key, registry.ENUMERATE_SUB_KEYS)
	if err != nil {
		return nil
	}
	defer k.Close()
	names, _ := k.ReadSubKeyNames(-1)
	var out []string
	for _, n := range names {
		app, err := registry.OpenKey(k, n, registry.QUERY_VALUE)
		if err != nil {
			continue
		}
		start, _, err1 := app.GetIntegerValue("LastUsedTimeStart")
		stop, _, err2 := app.GetIntegerValue("LastUsedTimeStop")
		app.Close()
		if err1 == nil && err2 == nil && start != 0 && stop == 0 {
			out = append(out, n)
		}
	}
	return out
}

func eachProcess(fn func(pid uint32, h windows.Handle)) {
	snap, err := windows.CreateToolhelp32Snapshot(windows.TH32CS_SNAPPROCESS, 0)
	if err != nil {
		return
	}
	defer windows.CloseHandle(snap)
	e := windows.ProcessEntry32{Size: uint32(unsafe.Sizeof(windows.ProcessEntry32{}))}
	for err = windows.Process32First(snap, &e); err == nil; err = windows.Process32Next(snap, &e) {
		if h, err := windows.OpenProcess(windows.PROCESS_QUERY_LIMITED_INFORMATION, false, e.ProcessID); err == nil {
			fn(e.ProcessID, h)
			windows.CloseHandle(h)
		}
	}
}

func imagePath(h windows.Handle) string {
	buf := make([]uint16, 1024)
	n := uint32(len(buf))
	if windows.QueryFullProcessImageName(h, 0, &buf[0], &n) != nil {
		return ""
	}
	return windows.UTF16ToString(buf[:n])
}

func packageFamily(h windows.Handle) string {
	buf := make([]uint16, 256)
	n := uint32(len(buf))
	if r, _, _ := pGetPackageFamilyName.Call(uintptr(h), uintptr(unsafe.Pointer(&n)), uintptr(unsafe.Pointer(&buf[0]))); r != 0 {
		return "" // not a packaged app
	}
	return windows.UTF16ToString(buf)
}
