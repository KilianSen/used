# Plan: daemon/agent split (milestone 3)

> **Status (v0.4.0):** this is the historical plan. Phases A–C shipped in
> v0.3.0; the fixes from the v0.3.0 review ("Review of v0.3.0 and fixes"
> below) shipped in v0.4.0. Some details changed on the way (e.g. Linux
> agents start via XDG autostart, not a systemd user unit; agents give up
> after 10 minutes, not one; the Windows service waits 10 s after a restart
> before starting agents). For current behaviour see DESIGN.md (§3, §6.6,
> §9 and §13).

Status at the time: **Phases A, B and C implemented.** None of it had been
tested as an installed service yet; see "Verification" at the end.

Decisions (2026-12-12):
- Q1: the Windows logon rule is configurable:
  `presence.logon_is_input = "auto" | "always" | "never"` (default `auto`).
- Q3: `go-winio` for the named pipe: yes.
- Q2, Q4 and Q5 took the proposals: keep the per-user install; history
  stays in memory for now; a hold/release applies to the whole machine.

## Why now

The target flow is: wake a machine (WoL) → run a job through `used exec` →
ask `used history --since <wake> --exit-code` → power off if nobody used it.
That needs `used` to be running **from boot, before anyone logs in**, and to
keep watching across logins, logouts and user switches. Today `used` is a
per-user process started at login (DESIGN.md §13 "Deviations"), so after a
WoL boot it isn't running at all.

## Target architecture (unchanged from DESIGN.md §3)

```
used daemon   system service, starts at boot (root / LocalSystem / LaunchDaemon)
  ├─ workloads, metrics, outputs, history     (as today)
  ├─ sessions   one presence.Machine per session, machine state = max
  └─ headless   OS-level signals when no agent reports for a session
used agent    one per interactive session, runs as that user
  └─ sense.Probe → streams Readings to the daemon over local IPC
```

The split follows an existing seam: `Engine.Tick` already does
probe → workload filter → state machine. The probe moves into the agent;
filtering and the state machine stay in the daemon, since only the daemon
knows the workload leases.

## Phases

Each phase can ship on its own and is useful by itself.

### Phase A: system daemon + headless presence

The system service on its own, with no agent yet. **For Linux and macOS this
covers the WoL flow**, because there root can see hardware input for the
whole machine:

| OS | Input source without an agent | Confidence |
|---|---|---|
| Linux | evdev `/dev/input` as root (the existing `RawInput` path), sees greeter and all sessions; logind for sessions/lock/remote | high |
| macOS | IOKit `IOHIDSystem` `HIDIdleTime` is readable from a root daemon and includes the login window; console user via `SCDynamicStoreCopyConsoleUser` | high |
| Windows | Session 0 can't hook input. Use WTS session enumeration: no interactive console session ⇒ `unused` (`no_session`); console logon ⇒ treated as input (see open question 1) | low/medium |

Work:
- `internal/service`: run as a Windows service via
  `golang.org/x/sys/windows/svc` (already a dependency, no new module);
  systemd system unit; LaunchDaemon plist.
- System paths: config `/etc/used/config.toml`,
  `%ProgramData%\used\config.toml`,
  `/Library/Application Support/used/config.toml`. `machine-id` moves there
  too (migrated from the user's copy so the ID doesn't change).
- System socket: `/run/used/used.sock`, `/var/run/used/used.sock`, and on
  Windows a named pipe `\\.\pipe\used` (see "IPC").
- CLI client: try the system socket first, then the per-user one, so both
  installs keep working.
- `used install --system` / `used uninstall --system` (needs admin/root).
  Plain `used install` stays the per-user "lite" mode.
- `used update` for system installs: replace the binary in the system path
  and restart the service (needs elevation; it prints the command to run if
  it isn't elevated).
- History benefits for free: `covered_from` becomes roughly boot time, and
  the first transition is `start → unused (no_session)`.

### Phase B: session agent

- `used agent` subcommand: runs `sense.New` in the user's session and keeps
  one connection to the daemon open, sending a `sense.Reading` (JSON) once a
  second. It reconnects with backoff if the daemon restarts.
- Daemon side: a `remoteProbe` per session that returns the agent's latest
  reading. `Engine` gets one `presence.Machine` per session; the machine
  state is `active > present > unused`, and `presence.sessions[]` in the
  payload is filled (it's already in the §6.2 schema).
- Trust: the daemon gets the peer's PID and UID from the socket, maps the PID
  to a session (Windows `ProcessIdToSessionId`; Linux logind
  `GetSessionByPID`; macOS audit session / console UID), and accepts
  readings only for that session, only from the user who owns it, and only
  from one agent per session. Optionally it also checks that the peer's
  executable is the daemon's own binary.
- An agent that misses about 5 s of readings ⇒ `agent.lost` event. That
  session falls back to headless signals with lower confidence. A clean
  agent exit (logout) sends no event.
- Starting agents:
  - Windows: the service starts one per session on
    `SERVICE_CONTROL_SESSIONCHANGE` (logon/unlock) via `WTSQueryUserToken` +
    `CreateProcessAsUser`, and restarts it if it dies. This is more work
    than an HKLM Run key, but it makes `agent.lost` recoverable and covers
    fast user switching.
  - macOS: a LaunchAgent in `/Library/LaunchAgents` with
    `LimitLoadToSessionType = Aqua`.
  - Linux: a systemd user unit enabled globally
    (`systemctl --global enable`), bound to `graphical-session.target`, so it
    has the session bus for the Mutter/compositor idle probes.
- Workload filtering stays in the daemon: agents report evidence PIDs, and
  the daemon decides which ones belong to workloads.

### Phase C: access control and polish

- Socket mode `0660`, group `used`; on Windows, a pipe ACL allowing
  Administrators and interactive users.
  - Read (`status`, `events`, `history`, `explain`): any local user.
  - `override`: users with an interactive session (a hold or release is
    "I'm here / I'm off").
  - `workloads`: root/admin, the `used` group, or a token file
    (`/etc/used/token`), unless `workloads.allow_user_leases`.
- `used tray`: becomes a client of the system socket; otherwise unchanged.
- Migration: `used install --system` detects and removes the per-user
  autostart, and copies the user config across if there's no system config
  yet.
- Docs: DESIGN.md §3/§13 and the README install section.

## IPC

- Linux/macOS: keep the HTTP-over-unix-socket API. Agents use a separate
  endpoint on the same socket (`POST /v1/agent/stream`, NDJSON request
  body). Peer creds via `SO_PEERCRED` / `LOCAL_PEERPID` + `getpeereid`,
  which already exist in `internal/daemon/peer_*.go`.
- Windows: AF_UNIX gives no peer identity there (that's why
  `peer_other.go` returns 0). Move to a named pipe:
  `GetNamedPipeClientProcessId` → PID → session and token user. Option (a):
  `github.com/Microsoft/go-winio` for a `net.Listener` over pipes (one new
  dependency, well maintained). Option (b): roughly 200 lines on
  `x/sys/windows`. **Recommend (a).** As a bonus, Windows leases then get
  the caller's PID for free, like on Unix.

## Testing

- Unit: merging per-session states, agent-loss fallback, session trust rules
  (fake PID→session/UID resolver), routing between the system and user
  sockets in the client.
- Integration (in `go test`): a daemon on a temp socket plus a fake agent
  that streams scripted readings; assert transitions, history and
  `agent.lost`.
- Manual, per OS (services can't run in CI): boot without logging in ⇒
  `unused`/`no_session`; log in and type ⇒ `active`; lock ⇒ `unused`; switch
  user; kill the agent ⇒ `agent.lost` and restart; uninstall leaves nothing
  behind; `used update` restarts the service.
- Run the WoL scenario end to end on one machine per OS.

## Open questions

1. **Windows before an agent connects:** should a console logon count as
   trusted input? A human typed a password, unless auto-logon is on (which
   is likely on WoL'd machines). Proposal: count it unless
   `HKLM\...\Winlogon\AutoAdminLogon = 1`, with the reason
   `logon` / `autologon`.
2. **Per-user "lite" install:** keep it as an option (no admin needed), or
   make system install the only mode? Proposal: keep it.
3. **Windows dependency:** is `go-winio` (one new dependency) acceptable for
   the named pipe?
4. **Persisting history:** with the daemon running from boot this matters
   less, but a service restart (e.g. `used update`) still clears it.
   Persist a small file (last N transitions) in the system state directory?
   This was deferred in the history change.
5. **Overrides on multi-session machines:** does a hold apply to the whole
   machine (as today) or only to the caller's session?

## Phase A: what was built

- `sense.Options{System}` → per-OS system probes (`internal/sense/system_*.go`).
  The Windows probe's logon/unlock rules are unit-tested with fake
  sessions. On the dev machine (Windows 11, `AutoAdminLogon = 1`) it
  correctly skipped the auto-logon 26 s after boot.
- `presence`: `no_session` (login-screen input still counts) and
  `LatchAfter` (the system daemon ignores input from before it started).
- `config`: `System` scope, `SystemDir` / `SystemPath` / `SystemSocket`,
  `logon_is_input`, and a per-scope machine ID (`USED_SYSTEM_DIR` /
  `USED_SYSTEM_SOCKET` overrides for tests).
- `internal/ipc`: unix socket, plus a Windows named pipe with SDDL
  `SY/BA full, AU read+write`.
- `used daemon --system`; runs under the Windows SCM automatically.
- `used install|uninstall --system` and `used update` for system installs.
  Per-user `used install` refuses while the system service is installed.
- The system daemon refuses `POST /v1/shutdown` (403).

### Verification

Done: unit tests; cross-compiles for all six targets; on Windows the
system daemon ran in the foreground on a test pipe (client reached it ahead
of the per-user socket; the history showed the `start → unused` transition).

Not yet done (needs admin/root, or a Linux/macOS machine):
- [ ] Windows: `used install --system` elevated → service runs after a
      reboot without logging in; `used status` from a normal user;
      `used update` elevated; `used uninstall --system`.
- [ ] Windows: lock, then unlock → `active`; with auto-logon after a WoL
      boot → stays `unused`.
- [ ] Linux: `sudo used install --system`; evdev sees greeter input; seat0
      greeter → `no_session`.
- [ ] macOS: `sudo used install --system`; `HIDIdleTime` and console user
      from the LaunchDaemon.
- [ ] End to end: WoL → `used exec` job → `used history --since <wake> --exit-code`.

## Phases B and C: what was built

- `internal/osession`: interactive sessions and PID → session (WTS,
  logind, the macOS console user).
- Peer identity per connection: PID, UID and admin status from the OS. On
  Windows: `GetNamedPipeClientProcessId` via go-winio's `Fd()`, plus the
  process token (elevated or SYSTEM).
- `Engine`: one presence machine per agent session next to the system
  probe's machine; the machine state is the highest (ties go to higher
  confidence). Agents' readings are aged to the tick and filtered for
  workloads. An agent machine only counts input after it connects (an
  auto-logon session's idle counter starts at logon). Overrides reach agents
  that connect later. A gap longer than 5 s between ticks (sleep) isn't
  agent loss. `presence.sessions[]` with a salted `user_hash`.
- `POST /v1/agent` (NDJSON readings, `{"bye":true}` on a clean exit).
  `agent.lost` fires when a stream ends without `bye`, or goes 5 s without
  a reading, while the session still exists.
- `used agent`: probes its session and streams readings, reconnecting with
  backoff. It exits after a minute without a system daemon; whatever
  started it restarts it.
- Starting agents: the Windows service (`WTSQueryUserToken` +
  `CreateProcessAsUser`, no window, retried every 30 s per session); a
  global systemd user unit on Linux; a LaunchAgent (Aqua) on macOS. The
  installs start agents in sessions that are already open.
- Access control and the token (DESIGN.md §6.6); `workloads.allow_user_leases`.

Verified live on Windows (foreground daemon on a test pipe, not as a
service): the agent's session was identified from the pipe PID; real input
made the machine `active` through the agent while the system probe said
`unused`; killing the agent produced `agent lost`. The token file's ACL was
SYSTEM and Administrators only; a hold from a login session was allowed; an
unprivileged `used exec` was refused with 403. The spawner turned itself off
correctly when not running as LocalSystem.

### CI run on GitHub runners (2026-12-12, one-off)

A one-off workflow installed the system service on ubuntu-latest,
macos-latest and windows-latest and checked it (the workflow was
temporary and isn't in the repo). All checks pass:

- On all three: install, service running, binary in the protected path,
  `used status` from a normal user, machine ID in the system dir,
  `/v1/shutdown` refused even for root/admin, root/admin can register a
  workload, per-user `used install` refused, uninstall removes the
  service, the binary and the agent unit/plist and keeps the config.
- Linux: nobody logged in → `no_session`; `used history --exit-code` = 0;
  socket `0666`, token `600 root` and unreadable for the runner user; a
  plain user's `used exec` and hold are refused with 403.
- macOS: the same permissions and refusals; the agent LaunchAgent
  connected in the console session and disconnected cleanly at uninstall.
- Windows: the service runs as LocalSystem; token ACL SYSTEM +
  Administrators only; the service started an agent in the runner's
  session, which showed up in `presence.sessions`; killing it produced
  `agent lost`, and the service started a new one 30 s later.
- It found one bug: on Windows, uninstall left the binary behind because
  agents were still running from it. Fixed: uninstall now stops them and
  waits for them to exit.

Not covered by CI (no human, no desktop session on the runners):
- [ ] Real input through an agent on Linux/macOS (GNOME/KDE agent unit).
- [ ] Windows: an agent in an RDP session; lock, then unlock → `active`.
- [ ] A reboot with nobody logging in, and the end-to-end WoL flow.

## Review of v0.3.0 and fixes

Three independent reviews (security, logic, platform code) found 21
problems; all are fixed:

- Security (Windows): users could open extra instances of the daemon's
  pipe (GENERIC_WRITE includes FILE_CREATE_PIPE_INSTANCE) and receive its
  clients and the token. Clients now ask for narrower rights, and the
  pipe's DACL withholds that right. Clients also check that SYSTEM (root)
  serves the system endpoint, and send the token only there.
- Security (Windows): a user-created `C:\ProgramData\used` stayed theirs.
  It's now created with an explicit DACL; the install and the daemon
  refuse a dir (or file in it) that non-admins own or can write. Secrets
  are written with their final ACL (no readable window).
- Linux agents were refused (a systemd user service isn't in a logind
  session). Agents now start via XDG autostart (inside the session), and
  PID → session falls back to the user's display session.
- Windows reinstall failed (UpdateConfig with a zero ServiceType); recovery
  actions never ran (non-crash failures flag); uninstall couldn't stop
  other users' agents (SeDebugPrivilege) or left `used.exe.old`.
- Linux missed input devices plugged in after boot (now rescanned) and
  trusted logind's IdleHint as input without devices (no longer).
- Agents: a stale stream stayed open while its readings were ignored (now
  closed so the agent reconnects); one agent per session; version check
  after `used update`; restart left duplicates (first spawn waits).
- History: a future `--since` reported complete and unused (now unknown,
  exit 4); clock steps keep the log ordered; sleep is recorded as unused.
- Windows Fast Startup made an auto-logon count as a person.
- A large request body could exhaust the daemon's memory (64 KB cap,
  header timeout); session lookup at connect time (PID reuse); smaller
  issues in launchd restarts, dbus reconnects, service deletion and
  removing a `/usr/local/bin/used` the install didn't put there.

## Rough size

A: about the size of the current `install` + `daemon` packages. B: the
largest phase (agent, protocol, Windows session spawning). C: small. A alone
unblocks WoL on Linux/macOS; Windows needs A plus B, or the logon heuristic
from open question 1.
