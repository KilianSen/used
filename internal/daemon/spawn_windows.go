package daemon

import (
	"errors"
	"os"
	"strconv"
	"time"
	"unsafe"

	"golang.org/x/sys/windows"

	"github.com/KilianSen/used/internal/osession"
)

// On Windows the service starts the agents itself: one `used agent` per
// session with a user, launched into that session as that user. A session
// whose agent is missing (just logged in, or the agent died) gets one again
// after spawnRetry.

const spawnRetry = 30 * time.Second

// spawnGrace: after the service (re)starts, agents still running from
// before reconnect within a few seconds (their backoff starts at 1 s);
// wait this long before starting new ones, so sessions don't get two.
const spawnGrace = 10 * time.Second

// spawner is what spawnAgents remembers.
type spawner struct {
	last map[string]time.Time // when we last started an agent per session
	off  bool
}

func (d *Daemon) spawnAgents() {
	if d.spawn.off {
		return
	}
	if d.spawn.last == nil {
		// First run after (re)start: give agents from before the restart
		// spawnGrace to reconnect before starting new ones.
		d.spawn.last = map[string]time.Time{}
		for _, s := range osession.List() {
			d.spawn.last[s.ID] = time.Now().Add(spawnGrace - spawnRetry)
		}
		return
	}
	for _, s := range osession.List() {
		if d.engine.HasAgent(s.ID) || time.Since(d.spawn.last[s.ID]) < spawnRetry {
			continue
		}
		d.spawn.last[s.ID] = time.Now()
		err := startAgent(s.ID)
		switch {
		case errors.Is(err, windows.ERROR_PRIVILEGE_NOT_HELD): // only LocalSystem may do this
			d.spawn.off = true
			d.log.Info("not running as LocalSystem: not starting session agents (run `used agent` in each session by hand)")
			return
		case err != nil:
			d.log.Warn("start agent", "session", s.ID, "err", err)
		default:
			d.log.Info("started agent", "session", s.ID)
		}
	}
}

func startAgent(session string) error {
	id, err := strconv.Atoi(session)
	if err != nil {
		return err
	}
	var tok windows.Token
	if err := windows.WTSQueryUserToken(uint32(id), &tok); err != nil {
		return err
	}
	defer tok.Close()
	var env *uint16
	if windows.CreateEnvironmentBlock(&env, tok, false) == nil {
		defer windows.DestroyEnvironmentBlock(env)
	}
	exe, err := os.Executable()
	if err != nil {
		return err
	}
	cmd, err := windows.UTF16PtrFromString(windows.EscapeArg(exe) + " agent")
	if err != nil {
		return err
	}
	si := windows.StartupInfo{Desktop: windows.StringToUTF16Ptr(`winsta0\default`)}
	si.Cb = uint32(unsafe.Sizeof(si))
	var pi windows.ProcessInformation
	const flags = windows.CREATE_UNICODE_ENVIRONMENT | windows.CREATE_NO_WINDOW
	if err := windows.CreateProcessAsUser(tok, nil, cmd, nil, nil, false, flags, env, nil, &si, &pi); err != nil {
		return err
	}
	windows.CloseHandle(pi.Thread)
	windows.CloseHandle(pi.Process)
	return nil
}
