package power

import (
	"errors"
	"fmt"
	"strings"
	"unsafe"

	"golang.org/x/sys/windows"
)

var (
	powrprof         = windows.NewLazySystemDLL("powrprof.dll")
	pGetPwrCaps      = powrprof.NewProc("GetPwrCapabilities")
	pPowerInfo       = powrprof.NewProc("CallNtPowerInformation")
	pSetSuspendState = powrprof.NewProc("SetSuspendState")

	advapi32          = windows.NewLazySystemDLL("advapi32.dll")
	pAdjustPrivileges = advapi32.NewProc("AdjustTokenPrivileges")
	pInitiateShutdown = advapi32.NewProc("InitiateShutdownW")
)

// powerCaps is SYSTEM_POWER_CAPABILITIES; BOOLEANs are single bytes.
type powerCaps struct {
	_                [3]byte // buttons, lid
	S1, S2, S3, S4   byte
	S5               byte
	HiberFilePresent byte
	_                [11]byte
	AoAc             byte // Modern Standby (S0 low power idle)
	_                byte
	HiberFileType    byte
	_                [53]byte
}

func can(a Action) error {
	if a == ActShutdown {
		return nil
	}
	if err := pGetPwrCaps.Find(); err != nil {
		return err
	}
	var c powerCaps
	if ok, _, err := pGetPwrCaps.Call(uintptr(unsafe.Pointer(&c))); byte(ok) == 0 {
		return fmt.Errorf("can't read the power capabilities: %w", err)
	}
	return canCaps(a, c)
}

func canCaps(a Action, c powerCaps) error {
	const reduced = 1 // HIBERFILE_TYPE_REDUCED
	switch {
	case a == ActHibernate && c.S4 == 0:
		return errors.New("this machine doesn't support hibernation")
	case a == ActHibernate && c.HiberFilePresent == 0:
		return errors.New("hibernation is turned off (powercfg /hibernate on)")
	case a == ActHibernate && c.HiberFileType == reduced:
		return errors.New("the hibernation file is only big enough for Fast Startup (powercfg /hibernate /type full)")
	case a == ActSleep && c.S1|c.S2|c.S3 == 0 && c.AoAc != 0:
		return errors.New("this machine only has Modern Standby (S0), which programs can't start; use hibernate or shutdown")
	case a == ActSleep && c.S1|c.S2|c.S3 == 0:
		return errors.New("this machine doesn't support sleep")
	}
	return nil
}

func do(a Action, force bool, reason string) error {
	if err := enableShutdownPrivilege(); err != nil {
		return err
	}
	if a == ActShutdown {
		return shutdown(force, reason)
	}
	if err := pSetSuspendState.Find(); err != nil {
		return err
	}
	if !force {
		state, err := executionState()
		if err != nil {
			return fmt.Errorf("can't tell whether something blocks %s: %w", a, err)
		}
		if err := awakeRequest(a, state); err != nil {
			return err
		}
	}
	var hibernate uintptr
	if a == ActHibernate {
		hibernate = 1
	}
	// Wake events stay on, or nothing could wake it again. Returns after waking.
	if ok, _, err := pSetSuspendState.Call(hibernate, 0, 0); byte(ok) == 0 {
		return fmt.Errorf("the system refused to %s: %w", a, err)
	}
	return nil
}

// executionState is what running programs ask of the machine (ES_* flags).
// SetSuspendState itself doesn't care.
func executionState() (uint32, error) {
	const systemExecutionState = 16
	if err := pPowerInfo.Find(); err != nil {
		return 0, err
	}
	var state uint32
	if st, _, _ := pPowerInfo.Call(systemExecutionState, 0, 0, uintptr(unsafe.Pointer(&state)), unsafe.Sizeof(state)); uint32(st) != 0 {
		return 0, windows.NTStatus(uint32(st))
	}
	return state, nil
}

func awakeRequest(a Action, state uint32) error {
	const system, display, awayMode = 0x1, 0x2, 0x40
	var what []string
	if state&(system|awayMode) != 0 {
		what = append(what, "the machine")
	}
	if state&display != 0 {
		what = append(what, "the display")
	}
	if what == nil {
		return nil
	}
	return blocked("%s is blocked: a program keeps %s awake (powercfg /requests tells which)", a, strings.Join(what, " and "))
}

// Off for good: a hybrid (Fast Startup) shutdown often ignores Wake-on-LAN.
// Both calls do a full one unless told otherwise.
func shutdown(force bool, reason string) error {
	const (
		forceOthers, forceSelf, powerOff = 0x1, 0x2, 0x8
		why                              = windows.SHTDN_REASON_FLAG_PLANNED // "other", planned
	)
	msg, err := windows.UTF16PtrFromString(reason)
	if err != nil {
		return err
	}
	if err := pInitiateShutdown.Find(); err != nil {
		return err
	}
	initiate := func(flags uintptr) error {
		if st, _, _ := pInitiateShutdown.Call(0, uintptr(unsafe.Pointer(msg)), 0, flags, why); uint32(st) != 0 {
			return shutdownError(windows.Errno(uint32(st)))
		}
		return nil
	}
	if force {
		return initiate(forceOthers | forceSelf | powerOff)
	}
	// InitiateShutdown refuses whenever anyone is logged on, even an idle
	// auto-logon desktop; this one lets their apps object instead.
	err = windows.InitiateSystemShutdownEx(nil, msg, 0, false, false, why)
	if errors.Is(err, windows.ERROR_NOT_READY) { // may mean that nobody is logged on
		return initiate(powerOff)
	}
	return shutdownError(err)
}

func shutdownError(err error) error {
	switch {
	case err == nil:
		return nil
	case errors.Is(err, windows.ERROR_MACHINE_LOCKED):
		return blocked("shutdown is blocked: a user is logged on and the screen is locked (restore.force overrides that)")
	case errors.Is(err, windows.ERROR_SHUTDOWN_USERS_LOGGED_ON):
		return blocked("shutdown is blocked: users are logged on")
	}
	return fmt.Errorf("the system refused to shut down: %w", err)
}

// enableShutdownPrivilege: LocalSystem and administrators have it, but
// turned off.
func enableShutdownPrivilege() error {
	var token windows.Token
	if err := windows.OpenProcessToken(windows.CurrentProcess(), windows.TOKEN_ADJUST_PRIVILEGES|windows.TOKEN_QUERY, &token); err != nil {
		return fmt.Errorf("open the process token: %w", err)
	}
	defer token.Close()
	name, _ := windows.UTF16PtrFromString("SeShutdownPrivilege")
	p := windows.Tokenprivileges{PrivilegeCount: 1}
	p.Privileges[0].Attributes = windows.SE_PRIVILEGE_ENABLED
	if err := windows.LookupPrivilegeValue(nil, name, &p.Privileges[0].Luid); err != nil {
		return fmt.Errorf("look up the shutdown privilege: %w", err)
	}
	// It succeeds without giving us the privilege, and only GetLastError
	// says so, which the x/sys wrapper drops.
	ok, _, err := pAdjustPrivileges.Call(uintptr(token), 0, uintptr(unsafe.Pointer(&p)), 0, 0, 0)
	if uint32(ok) == 0 || errors.Is(err, windows.ERROR_NOT_ALL_ASSIGNED) {
		return fmt.Errorf("not allowed to shut down this machine: %w", err)
	}
	return nil
}
