# used — design

> Status: describes v0.7. Each section says what is built; parts that are
> designed but not built are marked **planned**. §13 lists both.

`used` is a single cross-platform binary that answers one question continuously:
**is a human using this machine right now?** — and reports that, together with
performance metrics, to whoever subscribes (webhooks, MQTT, local API, CLI).

It **detects and reports**. It never starts, pauses, throttles or kills
workloads. Whatever consumes its output (a k8s-like scheduler, a render farm,
a home-automation hub) decides what to do. The one action it can take, only
on request and only if the config allows it, is to return the machine to an
earlier state: off or asleep (§6.9).

---

## 1. Goals and non-goals

**Goals**

- Reliable presence detection on macOS, Windows and Linux (X11 + Wayland).
- Distinguish *"no input but still in use"* (game open, user on a short break,
  watching a video, in a call) from *"user has left"*.
- Stay correct when the consumer **schedules work onto the machine** — a
  scheduled fullscreen 3D or GPU job must never make the machine look "used".
- Scheduler independent: integration via process wrapper, local API, or
  static rules — no assumptions about the orchestrator.
- Performance metrics split into *user* vs *workload* load. Built: CPU,
  memory, GPU. **Planned**: disk, network, thermals, power.
- Push via signed webhooks and MQTT; pull via local API and CLI.
- One binary, one install command, no runtime dependencies.

**Non-goals**

- Acting on the state by itself (scheduling, job control, power management).
  Restore (§6.9) acts only when asked, and is off by default.
- Capturing input content, screen content, window titles or URLs.
- Fleet coordination. Every machine reports independently; aggregation is
  the receiver's job.
- Requiring a dedicated OS account for workloads.

---

## 2. Presence model

### 2.1 States

| State     | Meaning                                                                  |
|-----------|--------------------------------------------------------------------------|
| `active`  | Recent hardware input from a local human.                                |
| `present` | No recent input, but supporting evidence that the session is still in use. |
| `unused`  | No input and no (non-ignored) evidence, or the session is locked/away.   |

Plus an orthogonal `override` field (`{"mode": "none" | "hold" | "release", "until": …, "sticky": …}`, see §2.6).

### 2.2 The latch rule (core invariant)

> **Only hardware input can move the machine out of `unused`.**
> Supporting evidence can *keep* a machine in `present`, never *bring* it there.

```
            hardware input
 unused ───────────────────────▶ active
   ▲                              │ no input for idle_after
   │                              ▼
   │  evidence gone, or      present ◀── evidence (fullscreen, audio,
   │  present_max reached,        │       assertions, microphone)
   │  or lock / session switch    │
   └──────────────────────────────┘
   lock / session switch / sleep from any state ──▶ unused
```

Implementation: each state machine remembers when it last entered `unused`;
input counts only if it is newer than that. The system daemon and each
session agent's machine also start latched at the moment they start (§3), so
an idle counter that began at boot or logon never reads as a person.

Consequence: a workload started on an `unused` machine — however fullscreen,
loud or GPU-heavy — cannot flip it back. This removes the scheduler feedback
loop by construction, *even if the workload was never registered as ignored*.
Ignore rules (§4) are still needed so that a workload started while the
user is `active`/`present` does not extend `present` after the user leaves.

### 2.3 Hardware input

Input must originate from a physical device. Synthetic input (automation,
anti-AFK tools, `SendInput`, XTEST) should not count; where the OS can't
tell, the report says so through `input_source`.

| OS      | Session probe (agent / per-user daemon) | `input_source` | System probe (no agent, §3) |
|---------|-----------------------------------------|----------------|-----------------------------|
| macOS   | `CGEventSourceSecondsSinceLastEventType(kCGEventSourceStateHIDSystemState, …)` | `hid` | IOHIDSystem `HIDIdleTime` (`hid`) |
| Windows | Low-level keyboard/mouse hooks that drop `LLKHF_INJECTED` / `LLMHF_INJECTED` events. Until the first hooked event, `GetLastInputInfo` seeds the clock (counts injected input) | `hid`; `os_idle` while seeded | logons and unlocks only (`session`) |
| Linux   | In order: raw evdev (`linux_raw_input = true`, per-user daemon only; needs the `input` group) → Mutter `IdleMonitor` (GNOME) → X11 screensaver extension (X11 only; counts XTEST) → logind `IdleHint` | `hid` / `compositor` / `x11` / `logind` | raw evdev on all devices, as root (`hid`); none → `none` |

**Game controllers** count as input. Windows: XInput and the joystick API,
polled 10 times a second while one is connected (they don't appear in the
input hooks). Linux: evdev. macOS: not read (**planned**). Sticks never rest
quite still, so an axis counts only after moving an eighth of its range;
motion sensors in controllers are skipped.

**Input that may not be a person** (`filter_motion`, default `true`). Where
the source tells keys and clicks from movement (`presence.input`):

- An `unused` machine becomes `active` on a key, a click, the wheel, a touch
  or a controller, but on movement alone only after 3 s of it within a
  minute. A bumped desk stays `unused` (reason `brief_motion`).
- 30 min of movement without any of those is a mouse on a shiny or shaking
  surface, not someone working: `unused` (reason `motion_only`).

Both are still recorded as ignored input (§6.8), so a restore (§6.9) is
refused. Sources that only give an idle time are never doubted, unless the
system daemon saw the same input on the devices (Linux). Input that the
counts miss, like a key remapper's virtual keyboard, is trusted.

**Typing over SSH** is seen on Linux and macOS: the last read of a terminal
that belongs to a shell under `sshd`, `mosh-server` or `tailscaled` (also
`dropbear` on Linux). An open connection without typing, and commands run
over SSH without a terminal, don't show up. With `count_ssh_input = true` it
makes the machine `active` like other input (reason `ssh_input`), also when
the screen is locked or nobody is logged in there. By default it is only
recorded as ignored input. So is opening a remote shell, because the first
seconds of typing can't be told from what programs read by themselves; that
includes `ssh -tt`, which jobs should avoid. Linux notes terminal reads in
steps of 8 s. Not available on Windows.

Raw evdev skips virtual devices (uinput, i.e. injected input) and rescans
`/dev/input` every 5 s, so devices that appear later (Bluetooth, USB after
resume) are picked up. **Planned**: `ext-idle-notify-v1` for wlroots/KDE
Wayland sessions (those fall back to logind today).

Every report carries `input_source`; confidence follows it (§2.7).

**Remote input** (RDP, …) is not counted unless `count_remote_input = true`
(default `false`): a remote-desktop session driven by a scheduler would
otherwise look like a human. Detection: Windows `SM_REMOTESESSION` (session
probe) and WTS (system probe); Linux logind session `Remote`. macOS: not
detected (**planned**, best effort: screen sharing / `ARDAgent`).

### 2.4 Supporting evidence

Evaluated only while in `active`/`present`. Each signal is attributed to a PID
wherever the OS allows it, so ignore rules (§4) can filter it.

| Signal (kind) | macOS | Windows | Linux |
|---------------|-------|---------|-------|
| Fullscreen / exclusive 3D / presentation (`fullscreen`) | — | `SHQueryUserNotificationState` + foreground window PID | X11: `_NET_WM_STATE_FULLSCREEN` of the active window |
| Display/idle assertions (`assertion`) | IOPMAssertions that keep the display awake, per PID | — | logind `idle` block inhibitors, per PID |
| Audio playback (`audio`) | CoreAudio process objects (macOS 14+), per PID | WASAPI sessions with audible sound, per PID | `pactl` sink inputs, per PID |
| Microphone or camera in use (`camera_mic`) | microphone: CoreAudio process input (macOS 14+) | microphone: WASAPI capture sessions; camera: the usage record behind the privacy indicator, while the app runs | microphone: `pactl` source outputs; camera: who has `/dev/video*` open |
| The app in front is busy (`foreground`) | owner of the front window | foreground window | X11 only |
| USB device plugged in (`device`) | IORegistry | present USB devices | sysfs |
| Bluetooth device connected (`bluetooth`) | input devices only (IORegistry) | paired devices, classic and LE | BlueZ |

- `foreground` means at least 20% of one core over 5 s. Its weight is 0 except
  in `lenient`: a busy app proves little about a person. Only the PID is used,
  never the title.
- `device` and `bluetooth` count for 2 min after something new turns up: a
  phone or watch coming into range, a headset switched on, a dock. Something
  that was there within the last 10 min doesn't count again (a flaky cable, a
  KVM switch, the edge of radio range), nor does what appears within 30 s of a
  start or a wake.
- With the display off (`presence.display`), only `camera_mic` counts: nobody
  is watching, but a call may go on. A closed lid without another screen is a
  display that is off.

**Planned**: Windows power requests, camera and controllers on macOS, phones
and watches over Bluetooth on macOS (needs a permission), foreground GPU use,
allow-listed apps, active window and fullscreen on Wayland.

Evidence without a PID is weighted by `unattributed` (0 in `balanced`, so
ignored), except `device` and `bluetooth`, which no workload can cause. The
system probe (no agent) only sees system-wide signals: logind inhibitors,
display, lid and devices (Linux), display assertions, lid and devices (macOS).

### 2.5 Timers and hysteresis

| Setting         | Default | Meaning                                                         |
|-----------------|---------|-----------------------------------------------------------------|
| `idle_after`    | `2m`    | `active` → `present` after this long without input.             |
| `unused_after`  | `10m`   | `present` without evidence → `unused`.                          |
| `present_max`   | `45m`   | Hard cap: evidence alone cannot hold `present` longer than this (measured from the last input). Prevents a game left open overnight counting as used. |
| `evidence_hold` | `30s`   | Evidence keeps counting this long after it was last seen (anti-flap: a gap between songs or a window switch doesn't drop `present`). |

Lock and session switch go straight to `unused` (`lock_is_unused`, default
`true`). System sleep does too (§3). Hardware input goes straight to `active`,
unless it looks like a bump (§2.3).

`unused_after` also acts as a grace period: for that long after the last
input the machine is `present` even without evidence (reason
`recent_input`).

### 2.6 Manual overrides

- `used hold [--for 2h]` — force `present` ("I'm here, don't schedule").
- `used release [--for 1h]` — force `unused` ("I'm leaving, go ahead").
  New input after the release ends it unless `--sticky`.
- `used auto` — clear either.

A hold or release applies to the whole machine (all sessions). Overrides are
reported in the `override` field and as reason `override:hold` /
`override:release`, never silently merged. A hold counts as "used" in the
history (§6.8).

### 2.7 Confidence

Each state comes with `confidence ∈ [0,1]` and `reasons[]`. Confidence is the
trust in the input source (`hid` 1.0, `compositor` 0.9, `x11`, `os_idle` and
`ssh` 0.8, `logind` and `session` 0.5, `none` 0.3); for `present` held by evidence
it is multiplied by the strongest evidence weight. Overrides, locks and
`no_session` report 1. Receivers can apply their own threshold.

### 2.8 Presets

| Preset     | Behaviour                                                                     |
|------------|-------------------------------------------------------------------------------|
| `strict`   | Hardware input only: no evidence, `unused_after = present_max = idle_after` (no `present` state). |
| `balanced` | Default. Attributable evidence (weights in §7), `unattributed = 0`, `present_max = 45m`. |
| `lenient`  | Also unattributable evidence (`unattributed = 0.5`) and a busy app in front (`foreground = 0.4`), `present_max = 2h`. |

Any key set in the config overrides the preset.

---

## 3. Architecture

One binary, three ways to run it:

```
┌──────────────────────────── used (single binary) ─────────────────────────────┐
│                                                                               │
│  used daemon --system   system service from boot (root / LocalSystem /        │
│   │                     LaunchDaemon); `used install --system`               │
│   ├─ system probe      what root/SYSTEM sees without a session (below)        │
│   ├─ sessions          one presence machine per connected agent               │
│   ├─ workloads         leases + static rules (§4)                             │
│   ├─ metrics           CPU, memory, GPU; user / workload split (§5)           │
│   ├─ history           transition log, kept on disk (§6.8)                    │
│   └─ outputs           local API, webhooks, MQTT, notifications               │
│                                                                               │
│  used agent             one per login session, runs as that user              │
│   └─ session probe     input, lock, fullscreen, audio, assertions             │
│                        → POST /v1/agent, one reading per second               │
│                                                                               │
│  used daemon            per-user mode (`used install`): one process in the    │
│                         user's session, session probe + everything above,     │
│                         no agents                                              │
│                                                                               │
│  CLI: status / watch / history / explain / exec / hold / release / tray / …   │
└───────────────────────────────────────────────────────────────────────────────┘
```

Why split:

- `used` must run from boot, before anyone logs in (e.g. after a
  Wake-on-LAN boot), and keep watching across logins, logouts and user
  switches. Workloads often run as other users or root.
- Input, fullscreen and audio are only visible **inside the user's session**
  (Windows session 0 isolation; macOS per-session WindowServer; Wayland
  compositor sockets).

The per-user mode remains for machines without admin rights: it is a single
process started at login and only runs while that user is logged in.

### 3.1 Sessions and the machine state

The system daemon runs its own system probe into one presence machine, and
one more machine per agent session. The machine state is the highest of all
of them (`active` > `present` > `unused`; ties go to the higher
confidence): any session in use means the machine is used. Each agent
session is listed in `presence.sessions[]` (§6.2). A hold/release is applied
to every machine, including agents that connect later.

- An agent's machine starts latched at connect: only input after the agent
  connected counts (an auto-logon session's idle counter starts at logon).
- **One agent per session.** A second agent for a session that has a live
  one gets `409` and exits.
- **Version check.** Agents send `X-Used-Version`; a mismatch gets `426`.
  After `used update` the daemon runs the new binary, so old agents restart:
  on Linux/macOS the agent re-executes the binary at its path; on Windows it
  exits and the service starts a new one.
- **Two-way stream.** The daemon answers on the same request with NDJSON
  lines: first the agent's options (`linux_raw_input` from the system
  config, which agents can't read), then notifications to show in that
  session (§6.5), or `reconnect`.
- **Staleness.** An agent sends a reading every second. One that is silent
  for 5 s is dropped and told to reconnect, and its session falls back to
  the system probe.
- **`agent.lost`** is published when an agent's stream ends without its
  goodbye (`{"bye": true}`, sent on SIGTERM/interrupt), or it goes stale,
  while its session still exists. A logout (session gone) and sleep don't
  count.
- Agents reconnect with backoff (1 s, doubling, max 60 s) and never give
  up while their session lasts; uninstall stops them. An agent the daemon
  refuses (`403`, e.g. a fast-user-switched macOS session) asks again once
  a minute, so it takes over when its session comes to the front.

Starting agents, per OS:

| OS      | How agents start |
|---------|------------------|
| Windows | The service starts `used agent` in every session with a user (console and RDP) via `WTSQueryUserToken` + `CreateProcessAsUser`, without a window. It checks every 5 s; a session without an agent gets one, retried at most every 30 s per session. After the service (re)starts it waits 10 s first, so agents still running from before can reconnect instead of being duplicated. Only LocalSystem may do this; otherwise it logs that agents must be started by hand. |
| Linux   | XDG autostart entry `/etc/xdg/autostart/used-agent.desktop`, run at graphical login by GNOME, KDE, Xfce, MATE, Cinnamon and LXQt. Tiling WMs need their own autostart (e.g. `dex -a`). Sessions already open get the agent at their next login (or run `used agent` by hand). |
| macOS   | LaunchAgent `/Library/LaunchAgents/io.github.kiliansen.used.agent.plist` (`LimitLoadToSessionType = Aqua`, restarted only after a failure). The install also starts it in the session already open. Only the console session is tracked; agents in fast-user-switched background sessions are refused. |

PID → session (to accept an agent only for its own session, and to allow
holds from a session): Windows `ProcessIdToSessionId`; Linux logind
`GetSessionByPID`, falling back to the user's display session for processes
outside a session scope (systemd user services, apps and terminals on
modern desktops); macOS: the console session if the process runs as the
console user. On Linux and macOS the caller must also run as that session's
user. The session is resolved when the connection is accepted (PIDs can be
reused later).

### 3.2 System probe (no agent)

Without an agent, the system daemon reads what a root / LocalSystem
process can see on its own (`internal/sense/system_*.go`):

| OS      | Input                                             | Session                              | Evidence |
|---------|---------------------------------------------------|--------------------------------------|----------|
| Linux   | raw evdev, all devices (login screen included), rescanned every 5 s; none open → `none` (logind `IdleHint` is not used) | logind seat0 active session; none or greeter → nobody logged in; lock, remote | logind inhibitors |
| macOS   | IOHIDSystem `HIDIdleTime` (login window included) | console user (`loginwindow` or none → nobody logged in); no lock state | display assertions |
| Windows | none: only logons and unlocks (`input_source: "session"`) | WTS console session, else the first active remote session; lock flag; remote | — |

- Nobody logged in → `unused`, reason `no_session`, unless there was recent
  input at the login screen (someone typing there is someone there).
- It starts at boot, so only input after daemon start counts: an idle
  counter that begins at boot must not read as a person.
- Windows: an unlock always counts as input. A logon counts per
  `presence.logon_is_input`: `auto` (default) skips an automatic logon
  (`AutoAdminLogon = 1`) within 5 min of boot — the usual case on machines
  woken by WoL — and counts every other; `always`; `never`.
- **Fast Startup** (Windows): a "shutdown" hibernates session 0, so the
  service never restarts. The probe treats a gap of more than 30 s between
  reads as the boot for the auto-logon rule.

### 3.3 Sleep

The daemon ticks every second and compares the OS's clocks with and without
time asleep (`internal/power`). When they drift apart by 2 s or more the
machine slept: the history records `asleep` from the last tick until the
wake, all machines are latched again, so after waking only new input counts,
and agents are given time to send a fresh reading rather than being reported
lost. A gap of more than 30 s between ticks without that proof (a frozen
daemon) is handled the same way but recorded as `unused`.

Windows also logs what it came back from (Kernel-Boot event 27). About 10 s
after waking, the entry is corrected to `off` (a shutdown with Fast Startup)
or `hibernated`. Linux and macOS hibernation shows as `asleep`.

### 3.4 IPC

HTTP over a local endpoint:

| Mode | Endpoint | Who can connect |
|------|----------|-----------------|
| System daemon | `/run/used/used.sock` (Linux), `/var/run/used/used.sock` (macOS), named pipe `\\.\pipe\used` (Windows) | every local user; access is checked per request (§6.6) |
| Per-user daemon | `$XDG_RUNTIME_DIR/used.sock`; else `/tmp/used-<uid>.sock` (Linux) or `used.sock` in the user's temp dir (macOS, Windows: AF_UNIX) | only the user (`0600`) |

`USED_SYSTEM_SOCKET`, `USED_SOCKET` or `socket` in the config override the
paths. The CLI tries the system endpoint first, then the per-user one.

Peer identity comes from the OS when a connection is accepted, never from
the request: `SO_PEERCRED` (Linux), `LOCAL_PEERPID` + `LOCAL_PEERCRED`
(macOS), `GetNamedPipeClientProcessId` + the process token (Windows; SYSTEM
or an elevated token counts as admin). AF_UNIX on Windows has no peer
credentials, which is why the system daemon uses a named pipe there.

---

## 4. Workload exclusion (scheduler independent)

The consumer must be able to say *"this is mine, not the user's"*. `used`
supports three mechanisms; all are scheduler agnostic. A process is a
workload if it, or any ancestor (up to 64 levels), holds a lease or matches
a rule.

### 4.1 `used exec` wrapper

```
used exec --tag render-42 [--ttl 6h] [--meta k=v] [--strict] -- blender -b scene.blend
```

- Registers a lease for its own PID **before** starting the child (no race),
  so the whole process tree below it is covered by the ancestry walk.
- The lease ends when the wrapper removes it after the child exits (after a
  200 ms drain, so trailing children are still attributed), when its root
  process is gone, or when its TTL expires (default and maximum:
  `workloads.max_ttl`).
- If the daemon can't be reached or refuses the lease, it warns and runs
  the command unregistered; `--strict` fails instead.
- Exit code passes through; signals are forwarded to the child.
- Limit: a descendant that is reparented away from the tree (double fork,
  daemonizing) escapes the ancestry walk. On Linux a `cgroup` rule covers
  that. **Planned**: dedicated cgroups (Linux), Job Objects (Windows),
  `proc_listchildpids` tracking (macOS).

**Inside containers**: mount the daemon socket and the `used` binary into
the container and use it as the entrypoint prefix. The daemon resolves the
caller via `SO_PEERCRED`, which yields the PID in the **host** PID
namespace. No container-runtime integration needed.

### 4.2 Local API leases

For schedulers that spawn processes themselves:

```
POST /v1/workloads
{ "tag": "render-42",
  "pid": 1234,                     // 0 or absent: the calling process
  "ttl": "6h",                     // optional; default and cap workloads.max_ttl
  "meta": { "pod": "render-42", "ns": "farm" } }

→ 201 { "id": "wl_…", "tag": "render-42", "pid": 1234, "since": "…", "expires": "…", "meta": { … } }

DELETE /v1/workloads/{id}          → 204
```

A lease covers the PID and its descendants. Leases always expire; an
empty tag becomes `pid-<pid>`. `PUT /v1/workloads/{id}` with a new `ttl`
renews one. The system daemon keeps leases over a restart; a per-user
daemon's end with it. **Planned**: `cgroup` and `job_object` matches in a
lease.

### 4.3 Static rules

For long-lived infrastructure that should always be excluded:

```toml
[[ignore]]
cgroup = "/kubepods.slice/**"          # Linux: everything a kubelet-like agent starts

[[ignore]]
path = "/opt/farm/bin/*"
tag  = "farm"

[[ignore]]
name = "render-node*"                  # process name: spoofable
```

Matchers: `cgroup` (Linux cgroup v2 path), `path` (executable path), `name`
(process name); all set fields must match. Globs: `**` crosses `/`, `*`
doesn't, `?` is one character; case-insensitive except on Linux. Without a
`tag` the rule's tag is `rule:<pattern>`. **Planned**: `publisher`
(verified code signature), `parent` (ancestor glob), `job_object`, and
`used config check` flagging name-only rules as spoofable.

### 4.4 Semantics

- Ignored processes are removed from **supporting evidence** (fullscreen,
  audio, microphone, assertions) — the system probe's and every agent's —
  and their CPU, memory and GPU go to the `workload` metrics bucket.
- **Ignore rules never filter hardware input.** A process cannot hide a human
  by registering itself. Worst case of a malicious registration: that
  process's evidence and load are attributed to the workload bucket.
- Every filtered piece of evidence is visible in `used explain` (with its
  tag); leases are in every payload's `workloads`.

### 4.5 k8s-like integration patterns

| Setup                                  | Recommended mechanism                                   |
|----------------------------------------|---------------------------------------------------------|
| Linux node, containerd/CRI-O           | Static `cgroup = "/kubepods.slice/**"` rule (zero changes to workloads). Optionally per-pod API leases for tags/metadata. |
| Linux, custom node agent spawning processes | `used exec` or an API lease for the process's PID.  |
| Windows node                           | `used exec`, or an API lease per workload process.      |
| macOS node                             | `used exec` (process tree) — no cgroups.                |
| Any, workload driven via remote desktop | Keep `count_remote_input = false`.                    |

---

## 5. Metrics

Sampled by the daemon at start and then at every heartbeat
(`report.heartbeat`, default `60s`); every payload carries the latest
sample. **Planned**: a separate `metrics.interval` and window aggregates
(avg / p95).

| Group    | Fields                                             | Source |
|----------|----------------------------------------------------|--------|
| CPU      | util % (machine-wide), `load1`, logical CPU count  | gopsutil |
| Memory   | used fraction of RAM, total                        | gopsutil |
| GPU      | per adapter: name, util %, VRAM used/total, temp; machine-wide util = mean over adapters | macOS IOAccelerator `PerformanceStatistics`; Linux NVML (loaded at runtime via purego) + DRM sysfs (`gpu_busy_percent`, amdgpu/i915/xe); Windows `GPU Engine` / `GPU Adapter Memory` perf counters |
| Capacity | CPU threads, physical cores, CPU model, RAM, swap, each GPU's VRAM | gopsutil, GPU backends |

**Planned**: disk, network, thermals, power, memory pressure, per-core CPU.

Every load is reported three ways: `total`, `workload` (processes owned by a
lease or rule, also per tag) and `user` = total − workload. CPU and GPU are
percent of the whole machine, memory a fraction of RAM:

```json
"metrics": {
  "total":    { "cpu": 92.1, "gpu": 97, "mem_used": 0.71 },
  "user":     { "cpu": 3.9,  "gpu": 1,  "mem_used": 0.22 },
  "workload": { "cpu": 88.2, "gpu": 96, "mem_used": 0.49,
                "by_tag": { "render-42": { "cpu": 88.2, "gpu": 96, "mem_used": 0.49 } } },
  "gpus": [{ "name": "NVIDIA GeForce RTX 4080", "util": 97, "mem_used": 13740000000,
             "mem_total": 17171480576, "temp_c": 71 }],
  "load1": 7.8,
  "mem_total": 34359738368,
  "cpus": 16,
  "capacity": { "cpu_threads": 16, "cpu_cores": 8, "cpu_model": "AMD Ryzen 7 7700X 8-Core Processor",
                "mem_bytes": 34359738368, "swap_bytes": 4294967296,
                "gpus": [{ "name": "NVIDIA GeForce RTX 4080", "mem_bytes": 17171480576 }] },
  "attribution": { "gpu": "exact" }
}
```

`attribution.gpu`: `exact` when every GPU's load is split by process,
`partial` when only some are (Linux: NVIDIA via NVML next to AMD/Intel,
whose load all counts as user), `none` otherwise. All CPU percentages and
`cpus` use the machine's logical CPU count (not the process affinity).

- `capacity` is in every payload: the denominators of the fractions. GPU
  VRAM is there when the OS reports it (not on Windows, where the GPU `name`
  is the adapter LUID).
- With `[report] absolute = true` every bucket (total, user, workload, each
  tag) also carries the load in machine units: `cpu_cores` (logical CPUs
  busy, cpu% × threads), `mem_bytes`, and on `total` only `gpu_mem_bytes`
  (no per-process VRAM). Off by default, so payloads don't change:

  ```json
  "total":    { "cpu": 92.1, "gpu": 97, "mem_used": 0.71, "cpu_cores": 14.74, "mem_bytes": 24395000000, "gpu_mem_bytes": 13740000000 },
  "workload": { "cpu": 88.2, "gpu": 96, "mem_used": 0.49, "cpu_cores": 14.11, "mem_bytes": 16836271800, "by_tag": { … } }
  ```

- `attribution.gpu`: `exact` when the platform has per-process GPU counters
  (Windows, all vendors; Linux NVIDIA via NVML), otherwise `none` and all GPU
  load counts as `user` (macOS; AMD/Intel on Linux — **planned**: DRM
  `fdinfo`).

---

## 6. Outputs

### 6.1 Events

| Event               | When                                                    |
|---------------------|---------------------------------------------------------|
| `state.changed`     | Machine presence state changes (checked every second).  |
| `heartbeat`         | Every `report.heartbeat` (default `60s`): full state + fresh metrics. |
| `override.changed`  | `hold` / `release` set or cleared.                      |
| `workload.started` / `workload.ended` | Lease created / ended (removed, root process gone or expired). Carries `lease`. |
| `restore.waiting` / `restore.pending` / `restore.cancelled` / `restore.executing` / `restore.failed` | A restore moves on (§6.9). Carries `restore`. |
| `daemon.started`    | Daemon came up (`seq` restarts at 1).                   |
| `agent.lost`        | A session agent stopped reporting while its session lives on (§3.1). Carries `session: {id, user_hash}`. |

A session changing state without changing the machine state publishes no
event; the next payload's `presence.sessions[]` shows it. `GET /v1/status`
and the first line of `GET /v1/events` are payloads with `event: "status"`
(not sent to webhooks or MQTT).

### 6.2 Payload (v1)

```json
{
  "version": 1,
  "event": "heartbeat",
  "id": "evt_k3jq9x2m4v7p1c8d",
  "seq": 1042,
  "ts": "2026-10-27T18:40:00Z",
  "machine": { "id": "a3f9…", "hostname": "ws-17", "os": "windows", "arch": "amd64", "labels": { "site": "office-a" } },
  "presence": {
    "state": "present",
    "previous": "active",
    "since": "2026-10-27T18:27:12Z",
    "last_used": "2026-10-27T18:40:00Z",
    "idle_seconds": 912,
    "input_source": "hid",
    "locked": false,
    "remote": false,
    "confidence": 1,
    "reasons": ["fullscreen"],
    "override": { "mode": "none" },
    "evidence": [{ "kind": "fullscreen", "pid": 4242, "detail": "d3d" }],
    "sessions": [{ "id": "2", "user_hash": "9c1e4f0a7b2d3e61", "state": "present", "idle_seconds": 912,
                   "locked": false, "remote": false, "confidence": 1, "reasons": ["fullscreen"] }]
  },
  "workloads": [{ "id": "wl_p2x7k4m9q1z3", "tag": "render-42", "pid": 5120,
                  "since": "2026-10-27T18:30:00Z", "expires": "2026-10-28T00:30:00Z", "meta": { "pod": "render-42" } }],
  "metrics": { "…": "see §5" }
}
```

- `machine.id`: random ID created on first start (not hardware serials);
  the system install copies the user's, so it survives the switch.
- `presence.last_used`: last time the state was `active` or `present` (a
  `hold` counts); `null` if not since the daemon started. Lets a receiver
  answer "used since T?" from any single payload.
- `presence.input_source`, `locked`, `remote`, `evidence` describe the
  machine that decided the state (the system probe or the winning session).
- `presence.input`: the last minute's input of that machine, where the source
  tells: `keys`, `clicks` (buttons, wheel, touch), `controller`,
  `motion_seconds`, `active_seconds`, `window_switches`. Counts only, never
  which key or window.
- `presence.display` (`on`, `off`) and `presence.lid` (`open`, `closed`),
  where known.
- `presence.sessions[]`: one entry per connected session agent (system
  daemon only; absent otherwise).
- `user_hash`: the first 16 hex digits of SHA-256(machine ID, username):
  stable on one machine, not comparable across machines. Plain usernames
  are never sent.
- `reasons` are kinds (`input`, `recent_input`, `fullscreen`, `audio`,
  `assertion`, `camera_mic`, `idle`, `locked`, `no_session`,
  `foreground`, `device`, `bluetooth`, `ssh_input`, `brief_motion`,
  `motion_only`, `no_input_since_unused`, `present_max`, `remote_session`,
  `no_input_source`, `override:hold`, `override:release`), never app names.
  `evidence[].detail` is a fixed string (`d3d`, `microphone`, …) except for
  assertions, whose app-supplied text (which may name what's playing) is
  only included with `report.app_names = true`.
- `lease` (workload events), `session` (`agent.lost`) and `restore`
  (`restore.*`) are present only on those events.
- A workload with `pid` 0 is detached (§6.9); `owner` is the token that
  registered it.
- The schema is versioned; additive changes only within a major version.
  **Planned**: a JSON Schema file with each release.

### 6.3 Webhook delivery

- Multiple endpoints (`[[webhook]]`), each with its own event filter, secret
  and headers. All share `report.heartbeat`.
- `POST`, `Content-Type: application/json`, 10 s timeout.
- Signature (when `secret` is set):
  `X-Used-Signature: t=<unix>,v1=<hex HMAC-SHA256(secret, t + "." + body)>`;
  receivers should reject if `|now − t| > 5m` (replay protection).
- `X-Used-Event`, `X-Used-Delivery` (event id, for idempotency); custom
  headers (e.g. a bearer token), values may be `env:` / `file:` references.
- Retries a failing delivery with exponential backoff (1 s → 5 min, jitter)
  until it succeeds; in order per endpoint. An event the endpoint rejects
  as such (status 400, 413 or 422) is logged and dropped instead, so it
  can't block those behind it. Events arriving meanwhile wait
  in a queue of 1024 per endpoint; when it is full the oldest heartbeat is
  dropped first (the next carries the same state), state changes and
  workload/override events are kept; `seq` shows any gap. The queue is in
  memory.
- **Planned**: an on-disk queue that survives restarts, mTLS client
  certificates.

### 6.4 MQTT

One broker per machine (`[mqtt]`), for Home Assistant, Node-RED or
schedulers that already speak MQTT. Topics under a prefix (default
`used/<hostname>`, lower-cased):

| Topic               | Retained | Payload                                       |
|---------------------|----------|-----------------------------------------------|
| `…/availability`    | yes      | `online` / `offline` (offline is the last will) |
| `…/state`           | yes      | `active` / `present` / `unused`               |
| `…/status`          | yes      | latest event payload (§6.2)                   |
| `…/event/<type>`    | no       | every event, filtered by `events`             |

- On every (re)connect: `online`, discovery, then the latest status, so
  retained topics are never stale after a broker restart.
- While disconnected, events are dropped rather than queued (`seq` shows the
  gap); retained topics catch up on reconnect.
- `homeassistant = true` publishes one device-discovery message
  (`homeassistant/device/used_<id>/config`): presence (enum), occupied
  (occupancy binary sensor), idle seconds, CPU, GPU, workload CPU, workload
  count.
- Publish only; `used` subscribes to nothing. Schemes `tcp://`/`mqtt://`,
  `ssl://`/`tls://`/`mqtts://` (system CAs), `ws://`, `wss://`; default
  port per scheme. Client ID `used-<first 12 chars of machine id>` unless
  `client_id` is set.

### 6.5 Desktop: notifications and tray

Both are for the person at the machine; neither changes what is reported.

- **Notifications** (`[notify] enabled = true`) are an output like webhooks,
  shown by the daemon process: a workload started/finished here, "welcome
  back" when someone returns (`unused` → `active`) to a machine with work
  running, and override changes. Backends: macOS `osascript`, Linux
  `org.freedesktop.Notifications`, Windows WinRT toast via PowerShell.
  Formatting is shared (`notify.Message`). The per-user daemon shows them
  itself; the system daemon has no desktop and sends them to every
  connected session agent, which shows them in its session.
- **Tray** (`used tray`) is a separate process and an ordinary API client:
  it follows `/v1/events` and posts `/v1/override`. A dot shows the state
  (green active, amber present, grey unused, ring = workloads running); the
  menu offers hold 1h / hold / release / automatic. `internal/tray` holds a
  portable menu model plus one backend per OS: NSStatusItem via purego/objc
  (macOS), Shell_NotifyIcon (Windows), StatusNotifierItem + dbusmenu
  (Linux; GNOME needs the AppIndicator extension). Nothing starts it
  automatically yet (**planned**: `used install --tray`). `--background`
  starts a copy without the terminal and returns: the shell gets its prompt
  back and closing the terminal doesn't end the tray. A copy that fails
  within 2 s is reported there; one that keeps waiting for a tray host (up
  to a minute, for a start at login) is not.

### 6.6 Local API and access control

On the endpoint from §3.4:

```
GET    /v1/status              current state + metrics (a payload, event "status")
GET    /v1/events              NDJSON stream: the current status, then every event
GET    /v1/explain             snapshot with decision trace, filtered evidence, leases, rules, presence config
GET    /v1/history?since=T     "was it used since T?" (§6.8)
POST   /v1/workloads           register a lease (§4.2)
PUT    /v1/workloads/{id}      { "ttl": "1h" }: make a lease end that long from now
DELETE /v1/workloads/{id}      end a lease
GET    /v1/restore             the latest restore (§6.9)
POST   /v1/restore             { "at": T, "grace": "60s", "reason": "…", "dry_run": false }
DELETE /v1/restore             cancel it
POST   /v1/override            { "mode": "hold" | "release" | "none", "for": "2h", "sticky": false }
POST   /v1/agent               session agent stream (NDJSON readings; system daemon only, else 404)
POST   /v1/shutdown            stop the per-user daemon (used by install/update)
```

Errors are `{"error": "…"}` with a 4xx status. Request bodies are capped at
64 KB; request headers must arrive within 10 s. **Planned**: Prometheus
`/metrics`.

The per-user daemon's socket is private to its user (`0600`) and checks
nothing. The system daemon's endpoint is reachable by every local user
(socket `0666` in a root-owned dir; pipe DACL below), so it checks each
request against the peer identity from §3.4:

| Endpoint                 | Allowed for |
|--------------------------|-------------|
| `GET` anything           | everyone; `/v1/explain` includes the learned model (§6.10) only for root/admin or the token, otherwise `learned_hidden: true` when recording is on |
| `POST /v1/override`      | root/admin, the token, or a process in a login session (on unix running as that session's user) |
| `POST/PUT/DELETE /v1/workloads` | root/admin, the token; with `workloads.allow_user_leases = true` anyone, for their own process only |
| `POST /v1/restore`       | root/admin, the token (system daemon only) |
| `DELETE /v1/restore`     | as `POST /v1/override` |
| `POST /v1/agent`         | a process in a login session, for that session only (unix: as its user) |
| `POST /v1/shutdown`      | nobody (403): use the service manager or `used uninstall --system` |

"Admin" is root on unix; on Windows SYSTEM or an elevated token.

**Token.** `<system dir>/token` is created at first start (random, 52
characters) and rewritten admin-only on every start. It is for schedulers
running as service accounts: send it as `Authorization: Bearer …`. The CLI
reads it when it can (root/admin only) and sends it only to the system
endpoint.

**TCP** (`[api] listen`, system daemon only, off by default) serves
containers and other machines. TCP doesn't say who is calling, so every
request, reads included, needs a named token as `Authorization: Bearer …`.
`used token create NAME --scope …` prints it once; `<system dir>/tokens.json`
(admin-only) keeps a hash. Revoking takes effect without a restart. The admin
token above isn't accepted.

| Scope       | Allows |
|-------------|--------|
| `read`      | `GET` status, events, explain (without the learned model), history, restore |
| `workloads` | register detached workloads; renew and end the token's own |
| `restore`   | `POST` and `DELETE /v1/restore` |

Nothing else is available over TCP. Addresses other than a loopback IP use
TLS with a certificate made on first use (`<system dir>/api.crt`), which
clients pin by its SHA-256 fingerprint or pass as CA (`curl --cacert`). An
address that can't be bound yet (a bridge that comes up after boot) is
retried every 10 s. The CLI uses it with `USED_API`, `USED_TOKEN` and
`USED_FINGERPRINT`.

A container that has the socket mounted needs none of this, but on Linux a
container running as the host's root counts as root there.

**Pipe DACL** (Windows): SYSTEM, Administrators and the pipe's owner full
control; authenticated users read, write and query but not
`FILE_CREATE_PIPE_INSTANCE`, so no user can open extra server instances of
the daemon's pipe and receive its clients. Clients ask for exactly those
rights. The daemon refuses to start if something other than SYSTEM already
serves the pipe.

**Server verification.** Clients check the other way too: the system
endpoint must be served by root/SYSTEM, a per-user socket (on unix) by the
user themselves; otherwise the client refuses it and tries the next
endpoint.

### 6.7 CLI

```
used status [--json]                 current state (asks the daemon, else reads once)
used watch  [--json]                 follow state changes (no daemon: runs the engine locally)
used history [--since D|T] [--json] [--exit-code]
                                     was it used since D? exit 0 no, 3 yes, 4 unknown
used explain [--json]                why the machine is in its current state
used exec --tag T [--ttl D] [--meta k=v] [--strict] -- cmd
                                     run cmd as a workload `used` ignores
used restore --at T [--grace D] [--reason R] [--dry-run]
                                     back to the state at T if nobody used it since (§6.9)
used restore status | cancel
used learn eval [--dir D] [--json]   would the recorded signals have guessed breaks better? (§6.10)
used token create NAME --scope S,… | list | revoke NAME
                                     API tokens for TCP (admin)
used hold [--for D]                  force `present`
used release [--for D] [--sticky]    force `unused`
used auto                            clear hold/release
used daemon [--system] [--log F] [--background]
                                     run in the foreground (--system: as the system daemon)
used agent                           report this login session to the system daemon (started for you)
used tray [--background]             menu-bar / tray icon with hold and release
used install [--system]              per user: start the daemon at login; --system: service at boot (admin)
used uninstall [--system]            remove the per-user autostart, or the system service
used update [--check] [--version vX] update from GitHub releases (checksum-verified), restart the daemon
used config                          show config path, socket, system paths, effective config
used version
```

A failing command exits 1, a usage error 2 (usage on stderr); `used exec` passes the child's
exit code through. **Planned**: `used config check` (validate a config, list rule
warnings).

### 6.8 History

For "wake the machine, run a job, power it off unless someone used it in
between". The daemon keeps its state transitions (bounded at 4096, oldest
dropped) on disk — `history.jsonl` in the system dir, or the user's config
dir for a per-user daemon — so they survive restarts, and answers for a
window:

```json
GET /v1/history?since=2h          (or an RFC 3339 time; empty = as far back as recorded)
{
  "since": "…", "until": "…",
  "covered_from": "…",            // earliest time the log knows the state; null = nothing recorded
  "complete": true,               // covered_from <= since
  "used": false,                  // active or present at any point (hold counts)
  "used_seconds": 0,
  "first_used_at": null, "last_used_at": null,
  "state_at_since": "unused",     // omitted when not complete
  "transitions": [{ "at": "…", "from": "unused", "to": "active", "reasons": ["input"] }]
}
```

- `complete: false` means part of the window is unknown: before the first
  recorded transition, or while the daemon wasn't running. `used` then
  covers only the known part. A window that starts in the future (clocks
  disagree) is also not complete.
- Restarts: the daemon notes once a minute that it's alive. On start, an
  absence of up to 2 minutes (`used update`) is bridged; a longer one (a
  crash, a stopped service) is recorded as state `unknown` (reason
  `daemon_stopped`) until the daemon is back.
- Powered off: if the machine booted since, the time from the daemon's end to
  the boot is recorded as `off` (reason `powered_off`). Nobody used it then,
  so the window stays complete, and `since` may be the time the wake packet
  was sent. This needs evidence that the daemon ended with the machine: the
  service manager said so (Windows, systemd), the login records show a
  shutdown within 2 minutes (macOS), or the system daemon ended without a
  word (power loss) and the OS log (Windows System log, systemd journal) has
  nothing later from before the boot; never on macOS. Otherwise, or if the daemon came up more than
  2 minutes after the boot, the unwatched time is `unknown`.
- Sleep is recorded as `asleep` or `hibernated` (reason `suspended` or
  `hibernated`, §3.3), also when the machine was unused before. `off`,
  `asleep`, `hibernated` and `unknown` exist only in the history, as
  `state_at_since` and in `transitions`; `presence.state` never has them.
- If the wall clock steps back, a transition is moved up to the previous
  one's time, so the log stays ordered. While entries lie in the future, no
  window is complete, and use among them counts.
- `transitions` can hold entries with `from` = `to`, which change nothing:
  `ignored_input`, and `override:hold` / `override:release` when an override
  starts while the state stays the same (or the plain reasons when it ends),
  including one at the wake when a release outlasts a sleep. `state_until`
  passes over them.
- `ignored_input: true` means someone gave input that the settings don't
  count as use: over a remote session or SSH, at a locked screen, during a
  `release`, or a bump. It doesn't change `used`.
- `used history --exit-code` is meant for shutdown scripts: 0 nobody used
  it, 3 used, 4 unknown (not complete and not used), 1 daemon not running.
  Anything but 0 means "don't power off".
- Pushed consumers don't need this: `presence.last_used` in every payload
  carries the same answer.

### 6.9 Restore

`POST /v1/restore {"at": T}` returns the machine to the state it had at T,
typically when a scheduler sent the wake packet. The caller can't ask for a
shutdown as such, only for a state the machine was in, so a leaked token
can't switch off a machine that someone has used since it came up. It can
switch off an untouched one within the limits on T below.

| State at T | Action |
|------------|--------|
| `off` | shut down |
| `asleep` / `hibernated` | sleep / hibernate |
| `active`, `present`, `unused` | none (200, phase `nothing`) |
| `unknown`, or T outside the history | refused (409) |

It is also refused if the machine was used or got any input since T (also
input that doesn't count as use, like RDP), if the history since T has gaps,
if T is older than `restore.max_age` (24 h), if the machine came up more than
15 minutes after T (then T wasn't this wake), if a Windows session has or had no agent for more than 90 s (the
service sees no input itself), if the OS can't do it (all 409), or if
`restore.allow` doesn't list it (403). `dry_run` answers without acting.

An accepted request (202) goes through phases, published as `restore.*`:

1. `waiting` while any workload is registered. A job without a process on
   the machine registers a **detached** workload (`"detached": true`; always
   so over TCP): it ends on `DELETE` or when its TTL runs out.
2. `pending` for `restore.grace` (a request can only ask for longer). Every
   logged-in session is notified, also with `[notify]` off.
3. `executing`, then `done` once the OS accepted the sleep, or `failed`. A
   shutdown that hasn't happened after 5 minutes is `failed`, though a
   program that held it up may still let it through later. If something
   objects (an inhibitor, a program keeping the machine awake, a locked
   Windows session), it goes back to `pending` with the reason in `detail`
   and tries every 30 s for 30 minutes. New workloads get 503 meanwhile.

All conditions are checked again every second and right before acting. Input, a
`hold`, a gap or a sleep in between cancels it (`cancelled`); a new workload
sends it back to `waiting`. There is one restore at a time: a request during
another one gets that one's status. A restart of the daemon forgets it, but
not the workloads.

Without `restore.force` it doesn't override programs or inhibitors that
object; that ends in `failed` with the reason. On macOS a shutdown needs
`force` whenever someone is logged in, because it kills their apps.

Limits:

- Not detected: someone who wakes or switches on the machine around T but
  never touches it (the warning is for them), and typing over SSH on Windows.
- An SSH shell opened or typed in on the machine since T blocks a restore. Ask for it
  over the API or without a terminal (`ssh host used restore …`).
- T comes from the caller's clock. Waking from sleep takes a second or two,
  so with a caller's clock that runs ahead, T can fall after the wake and
  the answer is `nothing`. Send a time a few seconds before the packet.
- Wayland desktops that never set logind's idle hint (often KDE, Sway) read
  as active whenever they're unlocked, so restore is refused there.

### 6.10 Recording and the learned model

For trying new ways of telling whether someone is there against what really
happened. Off unless `[record] enabled = true`.

**Recording** (`internal/record`). For each source (the daemon's own probe,
each agent's session) a line once a minute, whenever something other than
time changes (state, reasons, lock, display, lid, remote, evidence kinds,
workloads, SSH times to the second, …), and when input comes back after at
least 30 s without any. A line holds the reading (idle time, input counts,
evidence kinds and fixed details) and what the state machine made of it, the
machine's state, the override and the number of workloads. No process IDs,
app names or anything typed; assertion text only with `report.app_names`,
and then at most 128 bytes. A session agent runs as its user, so its readings
are checked when they arrive: only known evidence kinds with the fixed
details the probes send, at most 16 entries; sources, display, lid and input
counts outside their ranges are dropped or capped.
One file per day (UTC) in `record/` under the system dir, or the user's
config dir (the local app data on Windows, which doesn't roam):
`YYYY-MM-DD.jsonl`, compressed to `.jsonl.gz` when the day is over, deleted
after `record.keep` (30 days, at most 90), counted from the newest recording
if that is older. If two recorded days are further apart than `keep` (a
clock that jumped ahead, or a long absence), the days before the gap are
deleted only once the recordings after it span a week: a wrong clock is put
right by then, and after a real absence old days stay about a week longer
than `keep`. With recording off the daemon still deletes days older than
`keep`, at start and daily, counted from the clock; uninstalling keeps
`record/`. Readable by admins only (the user only, for a per-user daemon).
About 1 MB a day per source before compression; a day file stops at 64 MiB
(the rest of that day is dropped, and logged once). Compressing streams, and
the compressed file is on disk before the original is deleted; a crash in
the middle of a line damages only that line.

Writing happens on a goroutine of its own: a slow or stuck disk never holds
up the tick. When it falls more than a few minutes behind, lines are dropped
and that is logged. A file that can't be compressed or deleted is logged and
tried again the next day; recording goes on. Damaged files and lines are
skipped when reading, and named.

**Learned model** (`internal/learn`), in shadow: it advises and changes
nothing. A logistic regression that estimates, for a source on a break (idle
at least `idle_after`, not active), how likely real input comes back within
10 minutes. Features: how long the break has lasted (log minutes), time of
day, weekend, each evidence kind, locked, remote, display off, lid closed,
nobody logged in, SSH typing in the last 10 minutes, and audio with the
display off.

- Labels come only from what happened: input that presence counted
  (state `active`, console or SSH) after the moment. A gap in the recording
  (lines more than 90 s apart) while the history says the machine was
  asleep, hibernated or off is watched time without input: if the 10 minutes
  end in it, the answer is no, known when recording resumes. Other moments
  without an answer are left out and counted as censored: a gap the history
  doesn't explain, a hold or release, or the recording ending.
- Each break counts once, however many minutes it has; data 21 days old
  counts half. An L2 penalty of about two breaks per weight on the weights
  themselves (so a signal seen for a minute can't get a large one), and a
  prior of one break each way on the bias (so one-sided data gives the past
  average, not certainty); fitted by Newton's method.
- Evidence weights can't go below 0: a signal can only argue for someone
  being there, as in §2.2.
- The daemon trains at start, hourly until it has a model, then daily,
  reading the recordings as a stream. `used explain` shows the estimate per
  source on a break, with the features that moved it most; on the system
  daemon to admins only (§6.6).
- `used learn eval` replays the recordings: moments are guessed by models
  trained, weekly, on what was settled by then, and compared with a model
  that knows only the break's length and the time of day, and with the past
  average (Brier score and log loss, each break counting once). Scoring
  starts at 30 breaks. It reads `history.jsonl` for sleep and power-off; the
  history reaches back about 4096 transitions.

On simulated breaks where audio is right 80% of the time about who is still
watching, the signals cut the error by 4–7%; a model told exactly who is
watching gets 11–13%, which is what the randomness of breaks leaves. Audio
at random makes no difference. Real recordings decide whether this ever does
more than advise.

### 6.11 Forecast (not wired in yet)

`internal/forecast` learns from the history when a machine is usually used.
Nothing calls it yet; a CLI command and API are planned.

- `UsedWithin(t, d)`: for a machine unused at `t`, how likely it is used
  within `d`, from the same clock time on past days. The same weekday counts
  1; a day whose run of weekdays and weekend over the window matches counts
  0.7; others 0.1. Data 21 days old counts half; look-back stops at 168 days.
- `NextUse(t)`: when that passes 50%; no answer if it would rest on less
  than one similar day, or if it's more than a week off.
- `BackWithin(t, idle, d)`: for someone on a break, how likely they're back
  within `d`, from past breaks at a similar time of day.
- Holds, releases and unwatched time teach nothing; an unused stretch over
  14 days counts at most 14 days and answers nothing.
- Replays check it against the past average and the same time last week
  (the average for windows over 7 days).

---

## 7. Configuration

| Daemon | Config file |
|--------|-------------|
| Per-user (and the CLI) | `<user config dir>/used/config.toml`: `~/.config/used` (Linux), `~/Library/Application Support/used` (macOS), `%AppData%\used` (Windows) |
| System | `/etc/used/config.toml` (Linux), `/Library/Application Support/used/config.toml` (macOS), `%ProgramData%\used\config.toml` (Windows) |

`USED_CONFIG` overrides either path. A missing file means the defaults. The
file is read at start; restart the daemon (or the service) to apply changes.
An invalid file stops the daemon from starting. `used install --system`
copies the user's config to the system path if there is none yet.

Every key, with its default (`balanced` preset):

```toml
socket = ""                        # default: see §3.4

[presence]
preset             = "balanced"    # strict | balanced | lenient; keys below override it
idle_after         = "2m"
unused_after       = "10m"
present_max        = "45m"
evidence_hold      = "30s"
lock_is_unused     = true
count_remote_input = false
count_ssh_input    = false         # typing in an SSH shell counts as use (Linux, macOS)
filter_motion      = true          # doubt input that is only movement (§2.3)
linux_raw_input    = false         # per-user daemon on Linux: read /dev/input (needs `input` group)
logon_is_input     = "auto"        # system daemon on Windows: auto | always | never (§3.2)
unattributed       = 0.0           # weight multiplier for evidence without a PID; 0 ignores it
signals = { fullscreen = 1.0, camera_mic = 1.0, audio = 0.7, assertion = 0.6, device = 0.3, bluetooth = 0.3, foreground = 0 }  # 0 disables

[[ignore]]                         # none by default; see §4.3
cgroup = "/kubepods.slice/**"
tag    = "k8s"                     # optional; name, path, cgroup as in §4.3

[workloads]
max_ttl           = "24h"          # default and maximum lease TTL
allow_user_leases = false          # system daemon: let any user register their own process

[report]
heartbeat = "60s"                  # at least 1s
app_names = false                  # include app-supplied assertion text in evidence
labels    = {}                     # e.g. { site = "office-a" }, copied into machine.labels
absolute  = false                  # also report load in machine units (§5)

[api]                              # system daemon only (§6.6)
listen = []                        # e.g. ["172.17.0.1:9427"]; TLS unless a loopback IP

[restore]                          # system daemon only (§6.9)
allow = []                         # "shutdown", "sleep" (includes hibernate)
grace = "60s"                      # warning before it acts; at least 10s
max_age = "24h"                    # how far back a request may go
force = false                      # override programs and inhibitors that object

[[webhook]]                        # none by default; repeatable
url     = "https://scheduler.internal/hooks/used"
secret  = "env:USED_HOOK_SECRET"   # or file:/path, or a literal; empty = unsigned
events  = []                       # empty = all
headers = { Authorization = "env:USED_HOOK_TOKEN" }

[mqtt]
broker        = ""                     # e.g. tcp://mqtt.lan:1883; empty = off
username      = ""                     # literal, env:NAME or file:/path
password      = ""
client_id     = ""                     # default used-<machine id prefix>
topic         = ""                     # default used/<hostname>
qos           = 1                      # 0, 1 or 2
events        = []                     # event/<type> filter, empty = all
homeassistant = false                  # MQTT discovery

[notify]
enabled = false                        # desktop notifications (§6.5)
events  = []                           # empty = all that have a message

[record]
enabled = false                        # detailed recording and the learned model (§6.10)
keep    = "720h"                       # days older than this are deleted; 24h to 2160h
```

Checks: `0 < idle_after <= unused_after <= present_max`, `heartbeat >= 1s`,
`logon_is_input` one of the three values, `record.keep` between 24h and 90 days. Unknown keys are rejected so typos
don't silently fall back to defaults. `used config` prints the config that
runs: with a system install the system config (or, for users who can't
read it, that it's admin-only) and the socket and token paths; otherwise the
user config.

---

## 8. Security and privacy

- No keystroke/mouse content, no window titles, URLs, screenshots or
  clipboard. Only timestamps, states, PIDs, and evidence kinds; app-supplied
  assertion text only with `report.app_names = true`.
- Usernames appear only as `user_hash` (§6.2), salted with the machine ID.
- Recording (§6.10) is off by default. It keeps, for weeks, when each
  session was used and how much was typed per minute (counts only), so its
  files are admin-only; operators should tell users before turning it on.
- Nothing is sent anywhere until a webhook or MQTT broker is configured, and
  nothing listens on the network until `[api] listen` is.
- No permission-prompting APIs (no Accessibility, Input Monitoring or Screen
  Recording on macOS).
- Ignore registrations cannot mask hardware input (§4.4).
- Secrets referenced via `env:` / `file:`, never logged.
- **System daemon.** Runs as root/LocalSystem from a binary in a root-owned
  path (§9). Its endpoint, access rules, token, pipe DACL and the clients'
  server check are in §6.6. Peer identity always comes from the OS.
- **System dir** (`/etc/used`, `/Library/Application Support/used`,
  `%ProgramData%\used`: config, token, machine ID, Windows log) must be
  writable by admins only. The install creates it with an explicit ACL
  (Windows: SYSTEM + Administrators full, Users read, not inherited from
  ProgramData, where any user may create folders) and refuses an existing
  dir someone else created; the daemon refuses to start if the dir or any
  file directly in it is a symlink, owned by a non-admin, or writable by
  group/others (unix) or by a non-admin principal (Windows). An owner in the
  local Administrators group is accepted (an elevated admin's new folders
  are owned by their own account). `config.toml` and the token are
  readable by admins only; all files are written atomically with their final
  permissions, so there is no window in which a user could open a secret.
- **Agents** run as the session user, talk only to the system daemon, and
  are accepted only for their own session.
- Deployment on others' machines: `used status` and a documented payload
  make it transparent what is reported; operators should inform users.

---

## 9. Distribution and install

- **Language**: Go, pure Go, `CGO_ENABLED=0` (`golang.org/x/sys`, `purego`
  for IOKit/CoreAudio/CoreGraphics/NVML, `godbus` for D-Bus, `go-winio` for
  the named pipe). Binaries for `darwin/{arm64,amd64}`, `linux/{amd64,arm64}`,
  `windows/{amd64,arm64}`, built by goreleaser with `checksums.txt`.
- **Install scripts**: `curl -fsSL …/install.sh | sh` /
  `irm …/install.ps1 | iex` download the release asset, verify its SHA-256
  against `checksums.txt`, put the binary in `~/.local/bin`
  (`USED_BIN_DIR`) or `%LOCALAPPDATA%\Programs\used`, and run `used install`
  (skip with `USED_NO_SERVICE=1`; `USED_VERSION` pins a release).

**Per-user install** (`used install`, no admin; starts at login, runs only
while that user is logged in):

| OS      | Autostart | Logs |
|---------|-----------|------|
| Linux   | systemd user unit `~/.config/systemd/user/used.service` | `journalctl --user -u used` |
| macOS   | LaunchAgent `~/Library/LaunchAgents/io.github.kiliansen.used.plist` | `~/Library/Logs/used.log` |
| Windows | `HKCU\…\CurrentVersion\Run\used` → `used daemon --background --log …` (started right away too) | `%LOCALAPPDATA%\used\used.log` |

It is refused while the system service is installed.

**System install** (`used install --system`, root / elevated prompt; runs
from boot):

| OS      | Service | Binary | Agents | Logs |
|---------|---------|--------|--------|------|
| Linux   | systemd unit `/etc/systemd/system/used.service` (`Restart=always`) | `/usr/local/bin/used` | `/etc/xdg/autostart/used-agent.desktop` | `journalctl -u used` |
| macOS   | LaunchDaemon `/Library/LaunchDaemons/io.github.kiliansen.used.plist` | `/usr/local/bin/used` | LaunchAgent `/Library/LaunchAgents/io.github.kiliansen.used.agent.plist` | `/Library/Logs/used.log` |
| Windows | service `used` (automatic, LocalSystem; restart after 5 s on any failure) | `%ProgramFiles%\used\used.exe` | started by the service (§3.1) | `%ProgramData%\used\used.log` |

- The binary is copied to the root-owned path first: a service must never
  run a file an ordinary user can replace. A marker in the system dir
  records that the copy is ours, so uninstall keeps a `/usr/local/bin/used`
  that was there before.
- The system dir is created (§8) and seeded with the installing user's
  `config.toml` and `machine-id` if it has none (under `sudo`, the
  `$SUDO_USER`'s).
- The installing user's per-user install is removed: the Run key on
  Windows; under `sudo` the `$SUDO_USER`'s systemd user unit (disabled via
  `systemctl --user -M user@`, systemd 248+) or LaunchAgent. If that fails
  the install says so. Either way a per-user daemon gives way: it exits
  with status 0 when the system daemon runs (at start, and checked every
  30 s), and its autostart restarts it only after a failure, so it doesn't
  loop.
- `sudo` usually doesn't search `~/.local/bin`, so give the full path:
  `sudo "$(command -v used)" install --system`. The "needs root" error
  prints that command.
- **Uninstall** (`used uninstall --system`): stops the agents (on Windows
  other users' too), removes the service, the agent autostart and the
  binary (and `used.exe.old`); keeps the system dir (config, machine ID,
  token).
- **Update** (`used update`): downloads the release for this OS/arch,
  verifies the checksum and replaces the binary — the system binary for a
  system install (needs root/admin), then restarts the service; agents
  follow via the version check (§3.1). For a per-user install it re-runs
  `used install`. `--version vX` pins or rolls back; `--check` only reports.
  The history survives the restart, and so do the system daemon's leases
  (`workloads.json`). A per-user daemon's don't (`used exec` registers
  again only when started again).
- **Upgrading from v0.3.0**: `used update` is enough on Windows and macOS.
  On Linux run `sudo /usr/local/bin/used install --system` once after
  updating: v0.3.0 started agents from a global systemd user unit, which
  the daemon refused; the install removes it and adds the XDG autostart
  entry. Open sessions get an agent at their next login.
- **Planned**: macOS codesign + notarization, Windows Authenticode,
  signed checksums, SBOM; Homebrew, Scoop/winget, `.deb`/`.rpm`.

---

## 10. Repository layout

```
cmd/used/                 main, CLI commands, client (endpoint order + server check),
                          agent loop, `used exec`, `used update`, tray wiring, Windows service glue
internal/bus/             event fan-out to sinks and API streams
internal/config/          TOML schema, presets, validation, user/system paths, machine ID
internal/daemon/          engine (probe → workload filter → presence, per session),
                          daemon loop, HTTP API, access control, agent endpoint, Windows agent spawner
internal/forecast/        when a machine is usually used, from the history (§6.11)
internal/history/         transition log and "used since T?" query
internal/learn/           logistic model over recorded signals, its replay (§6.10)
internal/record/          the detailed recording (§6.10)
internal/power/           time asleep, boot time, shutdown and wake detection; shutting down and sleeping
internal/apitoken/        named API tokens with scopes
internal/apitls/          the TCP listener's certificate and client pinning
internal/install/         per-user autostart and system service per OS (systemd, launchd, SCM)
internal/ipc/             unix socket / named pipe, peer and server identity
internal/macos/           purego bindings for CoreFoundation and friends
internal/metrics/         CPU/memory/capacity, GPU backends per OS, user/workload split
internal/mqtt/            MQTT sink, Home Assistant discovery
internal/notify/          desktop notifications per OS
internal/osession/        login sessions and PID → session per OS
internal/presence/        state machine, timers, latch, overrides, confidence
internal/secret/          env:/file: references
internal/sense/           probes per OS: session probe, system probe (system_*.go), evdev, audio
internal/sysdir/          system dir creation and permission checks
internal/tray/            tray menu model + backend per OS
internal/update/          release download, checksum, binary swap
internal/webhook/         signing and delivery
internal/workload/        leases, static rules, process ancestry
docs/                     plan-daemon-agent-split.md (history of the split)
```

---

## 11. Milestones

| # | Milestone                 | Done when | Status |
|---|---------------------------|-----------|--------|
| 1 | **Input + lock probes**   | `used status` shows hardware-input idle time, input source and lock state on macOS, Windows, Linux (GNOME, KDE, Sway, X11). Synthetic-input filter verified on each. | Built; ext-idle-notify (Sway/KDE Wayland) missing; not verified on every desktop |
| 2 | **State machine**         | Latch rule, timers, presets, overrides, `explain`; fully unit-tested with a fake clock and scripted signal timelines. | Done |
| 3 | **Daemon/agent split**    | IPC, peer credentials, multi-session, headless mode, `install`/`uninstall`. | Done (v0.3.0, fixes in v0.4.0) |
| 4 | **Evidence probes**       | Fullscreen, audio, camera/mic, assertions — all with PID attribution. | Partial: see §2.4 |
| 5 | **Workload exclusion**    | `used exec` (incl. inside containers), API leases, static rules; evidence filtering verified with a scheduled fullscreen GPU job. | Built (ancestry + cgroup rules); no cgroup/Job Object tracking; GPU-job test not done |
| 6 | **Metrics**               | CPU/mem/disk/net/thermal/power + GPU backends; total/user/workload split. | Partial: CPU, memory, GPU, capacity |
| 7 | **Outputs**               | Webhooks (signing, queue, retry), NDJSON, Prometheus, payload JSON Schema. | Webhooks (in-memory queue), NDJSON, MQTT, history; no Prometheus, no JSON Schema |
| 8 | **Release**               | Signed/notarized builds, install scripts, package managers. | Install scripts + checksums; no signing, no package managers |

---

## 12. Risks and open questions

- **Wayland**: no generic fullscreen/foreground info; idle via
  compositor-specific protocols. Mitigation: per-compositor backends,
  lower confidence, raw input (per-user `linux_raw_input`, or the system
  daemon, which reads evdev as root).
- **Windows low-level hooks** can be dropped by the OS if the hook thread
  stalls (`LowLevelHooksTimeout`); the hook thread does nothing but run its
  message loop.
- **Windows without an agent** sees only logons and unlocks (§3.2); presence
  then depends on the agent the service starts.
- **Process tracking** by ancestry misses descendants that are reparented
  away (double fork); on Linux cgroup rules cover that, elsewhere use
  `path`/`name` rules.
- **Remote-desktop detection on macOS** is missing.
- **Per-PID GPU on macOS** isn't available.
- **Open**: should `present_max` reset on *any* attributable evidence change
  (e.g. new song starts), or only on input? Current choice: only on input.
- **Open**: machine-level state when one session is `active` and another is
  `present` on a terminal server — both are reported (`sessions[]`), but is
  a per-session event stream needed?
- **Open**: a hold/release applies to the whole machine; should it apply
  only to the caller's session?

---

## 13. Implementation status

Done (v0.4.0):

- `sense`: session probes for macOS (HID idle, lock/console, display
  assertions, CoreAudio audio + microphone on macOS 14+), Windows
  (injected-input-filtering hooks, lock via input desktop, RDP,
  fullscreen/D3D/presentation with foreground PID), Linux (raw evdev
  opt-in with rescan, Mutter, X11, logind idle/lock/remote/inhibitors,
  `pactl` audio + microphone). System probes per OS (§3.2).
- `presence`: latch rule, timers, evidence hold, presets, overrides,
  `no_session`, latch at start, trace for `explain`.
- `workload`: leases, ancestry-based ownership, glob rules (name/path/cgroup).
- `metrics`: CPU/memory/load/GPU with total/user/workload split; capacity;
  optional absolute values. GPU via IOAccelerator (macOS, no per-PID), NVML
  + DRM sysfs (Linux, per-PID on NVIDIA), GPU Engine perf counters
  (Windows, per-PID for all vendors).
- `daemon`: 1 s tick, local API, NDJSON stream, signed webhooks with
  backoff, MQTT (retained state/status, last will, Home Assistant
  discovery), desktop notifications, `used tray`, sleep detection.
- `history`: transition log kept on disk, `GET /v1/history`, `used history
  --exit-code`, `presence.last_used` in every payload.
- System daemon and session agents (§3): `used daemon --system`, `used
  agent`, one presence machine per session, `presence.sessions[]` with
  `user_hash`, `agent.lost`, one agent per session, version check, agent
  start per OS, Fast Startup handling.
- Access control (§6.6): peer identity per connection, token, pipe DACL,
  server verification, `workloads.allow_user_leases`, body cap and header
  timeout; system dir checks (§8).
- `install`: per-user autostart (LaunchAgent, systemd user unit, HKCU Run
  key) and system service (§9); `used update` for both; `install.sh` /
  `install.ps1` with checksum verification; goreleaser config.
- CLI: `status`, `watch`, `history`, `explain`, `exec`, `hold`, `release`,
  `auto`, `daemon`, `agent`, `tray`, `install`, `uninstall`, `update`,
  `config`, `version`; since then `restore`, `token`, `learn eval`.

Since v0.4.0 also: restore and the API over TCP (§6.9, §6.6), recording and
the learned model in shadow (§6.10), the forecast library (§6.11).

Not yet (planned):

- Forecast: a CLI command and API (§6.11); the learned model deciding
  anything rather than advising.
- Evidence: Windows power requests, foreground GPU, allow-listed apps; active
  window on Wayland; ext-idle-notify on wlroots/KDE; on macOS controllers,
  camera and remote-desktop detection.
- Workloads: cgroup/Job Object tracking
  for `used exec`, lease matches by cgroup or `job_object`, `publisher` /
  `parent` / `job_object` rules.
- Metrics: disk, network, thermals, power, memory pressure, a separate
  `metrics.interval` and window aggregates; per-PID GPU on AMD/Intel Linux
  (fdinfo).
- Outputs: persistent webhook queue, mTLS, Prometheus `/metrics`,
  payload JSON Schema.
- CLI: `used config check`, `used install --tray`.
- Release: code signing and notarization, package managers.

Deviations from the original design:

- Overrides are reported as `{"mode": …, "until": …, "sticky": …}` rather
  than a string.
- Reasons carry evidence kinds, never app names; `app_names` only gates the
  assertion text in `evidence[]`.
- No `agent: "none"` field and no separate headless mode: without
  an agent the system probe of §3.2 decides.
- Metrics are sampled per heartbeat, not on their own interval; GPU load is
  one number per bucket plus a `gpus[]` list, not per-GPU buckets.
- The access model has no `used` group: root/admin, the token, the session
  rule, or `allow_user_leases` (§6.6).
- Webhooks share one heartbeat interval; their queue is in memory (heartbeats
  dropped first when full). MQTT drops events while disconnected (retained
  topics recover).
- Config is not hot-reloaded: restart the daemon to apply changes.
- macOS tracks the console session only.
- Windows per-user autostart briefly flashes a console window before
  `--background` hides it; a GUI-subsystem launcher would remove that.

Verification: unit tests and `go vet` on Linux, macOS and Windows in CI;
cross-compiles for all six targets. The system service was installed and
checked on GitHub's Linux, macOS and Windows runners by a one-off workflow
(results in docs/plan-daemon-agent-split.md). Not covered yet: real input
through an agent on a Linux/macOS desktop, an agent in an RDP session, a
reboot with nobody logging in, and the end-to-end WoL flow.
