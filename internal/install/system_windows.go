package install

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"
	"unsafe"

	"golang.org/x/sys/windows"
	"golang.org/x/sys/windows/svc"
	"golang.org/x/sys/windows/svc/mgr"

	"github.com/KilianSen/used/internal/config"
)

const serviceName = "used" // must match cmd/used's svc.Run name

func systemBinary() string {
	dir := os.Getenv("ProgramFiles")
	if dir == "" {
		dir = `C:\Program Files`
	}
	return filepath.Join(dir, "used", "used.exe")
}

func systemLog() string { return filepath.Join(config.SystemDir(), "used.log") }

func isAdmin() bool { return windows.GetCurrentProcessToken().IsElevated() }

func systemInstalled() bool {
	m, err := mgr.Connect()
	if err != nil {
		return false
	}
	defer m.Disconnect()
	s, err := m.OpenService(serviceName)
	if err != nil {
		return false
	}
	s.Close()
	return true
}

func installSystem(exe string) (string, error) {
	m, err := mgr.Connect()
	if err != nil {
		return "", err
	}
	defer m.Disconnect()
	args := []string{"daemon", "--system", "--log", systemLog()}
	const (
		display = "used (presence detection)"
		about   = "Reports whether someone is using this machine. https://github.com/KilianSen/used"
	)
	s, err := m.OpenService(serviceName)
	if err == nil {
		// Reinstall: change the existing config. UpdateConfig sends every
		// field, so start from the current one (a zero ServiceType is invalid).
		var cfg mgr.Config
		if cfg, err = s.Config(); err == nil {
			cfg.BinaryPathName = syscallQuote(exe, args)
			cfg.StartType, cfg.DisplayName, cfg.Description = mgr.StartAutomatic, display, about
			err = s.UpdateConfig(cfg)
		}
		if err != nil {
			s.Close()
			return "", err
		}
	} else if s, err = m.CreateService(serviceName, exe, mgr.Config{
		StartType: mgr.StartAutomatic, DisplayName: display, Description: about,
	}, args...); err != nil {
		return "", err
	}
	defer s.Close()
	restart := mgr.RecoveryAction{Type: mgr.ServiceRestart, Delay: 5 * time.Second}
	if err := s.SetRecoveryActions([]mgr.RecoveryAction{restart, restart, restart}, 24*60*60); err != nil {
		return "", err
	}
	// Restart also when the daemon exits with an error, not only on a crash:
	// svc.Run always reports SERVICE_STOPPED, which by default skips recovery.
	if err := s.SetRecoveryActionsOnNonCrashFailures(true); err != nil {
		return "", err
	}
	if err := s.Start(); err != nil {
		return "", err
	}
	removed := ""
	if installed() { // the per-user autostart is now redundant
		if _, err := uninstall(); err == nil {
			removed = "\n  removed this user's autostart (HKCU Run); the per-user daemon stops at logoff"
		}
	}
	return fmt.Sprintf("Windows service %q (automatic, LocalSystem)\n  runs  %s\n  logs  %s%s",
		serviceName, syscallQuote(exe, args), systemLog(), removed), nil
}

func syscallQuote(exe string, args []string) string {
	var s strings.Builder
	s.WriteString(windows.EscapeArg(exe))
	for _, a := range args {
		s.WriteString(" " + windows.EscapeArg(a))
	}
	return s.String()
}

func uninstallSystem() (string, error) {
	m, err := mgr.Connect()
	if err != nil {
		return "", err
	}
	defer m.Disconnect()
	s, err := m.OpenService(serviceName)
	if err != nil {
		return "", fmt.Errorf("service %q is not installed", serviceName)
	}
	_ = stop(s)
	err = s.Delete()
	s.Close()
	if err != nil {
		return "", err
	}
	// Deletion completes once every handle is closed (services.msc may hold
	// one): wait, so an immediate reinstall doesn't hit "marked for deletion".
	for range 40 {
		t, err := m.OpenService(serviceName)
		if err != nil {
			break
		}
		t.Close()
		time.Sleep(250 * time.Millisecond)
	}
	n := stopAgents(systemBinary())
	_ = os.Remove(systemBinary() + ".old") // left by `used update`
	return fmt.Sprintf("removed Windows service %q (stopped %d session agent(s))", serviceName, n), nil
}

// stopAgents ends every process running exe (the session agents the service
// started), so the binary can be deleted: Windows can't remove a running exe.
func stopAgents(exe string) int {
	enableDebugPrivilege() // other users' processes deny PROCESS_TERMINATE to admins otherwise
	snap, err := windows.CreateToolhelp32Snapshot(windows.TH32CS_SNAPPROCESS, 0)
	if err != nil {
		return 0
	}
	defer windows.CloseHandle(snap)
	n := 0
	e := windows.ProcessEntry32{Size: uint32(unsafe.Sizeof(windows.ProcessEntry32{}))}
	for err = windows.Process32First(snap, &e); err == nil; err = windows.Process32Next(snap, &e) {
		if e.ProcessID == uint32(os.Getpid()) {
			continue
		}
		h, err := windows.OpenProcess(windows.PROCESS_QUERY_LIMITED_INFORMATION|windows.PROCESS_TERMINATE|windows.SYNCHRONIZE, false, e.ProcessID)
		if err != nil {
			continue
		}
		buf := make([]uint16, windows.MAX_LONG_PATH)
		size := uint32(len(buf))
		if windows.QueryFullProcessImageName(h, 0, &buf[0], &size) == nil &&
			strings.EqualFold(windows.UTF16ToString(buf[:size]), exe) &&
			windows.TerminateProcess(h, 0) == nil {
			// Terminating is asynchronous; the exe stays locked until it's done.
			_, _ = windows.WaitForSingleObject(h, 5000)
			n++
		}
		windows.CloseHandle(h)
	}
	return n
}

func startSystem() error {
	return withService(func(s *mgr.Service) error { return s.Start() })
}

func stopSystem() error { return withService(stop) }

func restartSystem() error {
	_ = stopSystem()
	return startSystem()
}

func withService(fn func(*mgr.Service) error) error {
	m, err := mgr.Connect()
	if err != nil {
		return err
	}
	defer m.Disconnect()
	s, err := m.OpenService(serviceName)
	if err != nil {
		return err
	}
	defer s.Close()
	return fn(s)
}

// stop asks the service to stop and waits until it has, so its binary can
// be replaced.
func stop(s *mgr.Service) error {
	st, err := s.Control(svc.Stop)
	if err != nil {
		return err
	}
	for deadline := time.Now().Add(15 * time.Second); st.State != svc.Stopped; {
		if time.Now().After(deadline) {
			return errors.New("service did not stop within 15s")
		}
		time.Sleep(200 * time.Millisecond)
		if st, err = s.Query(); err != nil {
			return err
		}
	}
	return nil
}

// enableDebugPrivilege turns on SeDebugPrivilege, which elevated admins hold
// but have disabled.
func enableDebugPrivilege() {
	var tok windows.Token
	if windows.OpenProcessToken(windows.CurrentProcess(), windows.TOKEN_ADJUST_PRIVILEGES|windows.TOKEN_QUERY, &tok) != nil {
		return
	}
	defer tok.Close()
	var luid windows.LUID
	name, _ := windows.UTF16PtrFromString("SeDebugPrivilege")
	if windows.LookupPrivilegeValue(nil, name, &luid) != nil {
		return
	}
	tp := windows.Tokenprivileges{PrivilegeCount: 1}
	tp.Privileges[0] = windows.LUIDAndAttributes{Luid: luid, Attributes: windows.SE_PRIVILEGE_ENABLED}
	_ = windows.AdjustTokenPrivileges(tok, false, &tp, 0, nil, nil)
}
