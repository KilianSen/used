# used

Is anyone using this machine? `used` watches for real (hardware) input and a
few signs of passive use — a fullscreen game, a video, a call — and reports
`active`, `present` or `unused`, plus load metrics, over webhooks, MQTT and a
local API. It never acts on the state by itself; your scheduler does.

Scheduled work can't fool it: only physical input moves a machine out of
`unused`, and processes started through `used exec` (or registered via the
API, or matched by an ignore rule) are excluded from evidence and reported
as workload load.

Install (per user, no admin; starts at login):

```sh
curl -fsSL https://raw.githubusercontent.com/KilianSen/used/master/install.sh | sh     # macOS / Linux
irm https://raw.githubusercontent.com/KilianSen/used/master/install.ps1 | iex          # Windows
```

To run from boot, before anyone logs in (e.g. machines woken by Wake-on-LAN),
install the system service instead (admin/root):

```sh
sudo "$(command -v used)" install --system   # macOS / Linux (sudo may not search ~/.local/bin)
used install --system                        # Windows, from an elevated prompt
```

It copies the binary to `/usr/local/bin` or `%ProgramFiles%\used`, and your
config and machine ID to the system dir (`/etc/used`,
`/Library/Application Support/used`, `%ProgramData%\used`), and removes your
per-user install (a leftover one just steps aside). `used uninstall
--system` removes the service and keeps the system dir.

The service starts a small `used agent` in every login session, which sees
input, lock, fullscreen and audio there (Windows: started by the service;
Linux: XDG autostart, from the next login; macOS: a LaunchAgent). Reading the
state is open to every local user; a hold or release works from any login
session; registering workloads needs admin/root or the token in the system
dir (`used config` prints its path), unless you set
`[workloads] allow_user_leases = true`.

A scheduler that wakes the machine, runs a job with `used exec` and powers it
off unless someone came by (run as root/admin, so the job is registered):

```sh
WOKE_AT=$(date -u +%Y-%m-%dT%H:%M:%SZ)
used exec --tag nightly -- ./job.sh
used history --since "$WOKE_AT" --exit-code && shutdown -h now   # 0 = nobody used it
```

`--exit-code` exits 0 only if the daemon's history covers the whole window
and nobody was active or present; 3 means used, 4 unknown (e.g. the daemon
was stopped for a while), 1 no daemon. Time the machine was off or asleep
counts as not used, so `--since` can also be the time you sent the wake packet.

### Containers and other machines: back to how it was

A tool that wakes a machine can hand it back the way it found it. It names a
time, not an action: if the machine was off then, it shuts down; if it was
asleep, it sleeps; if it was running, or anyone has used it since, it stays
on. This needs the system install. In its config (`used config` shows where):

```toml
[api]
listen = ["172.17.0.1:9427"]     # e.g. the Docker bridge; TLS unless it's a loopback IP
[restore]
allow = ["shutdown", "sleep"]    # nothing is allowed by default
```

Restart the service, then create a token (as root/admin). It prints the
token once, and the certificate's fingerprint:

```sh
sudo used token create nightly --scope read,workloads,restore
```

In the container, with the `used` binary:

```sh
export USED_API=https://172.17.0.1:9427 USED_TOKEN=used_… USED_FINGERPRINT=…
used restore --at "$WAKE_SENT" --dry-run     # what would happen
used restore --at "$WAKE_SENT" --reason "nightly job done"
```

or over plain HTTP(S):

```sh
api() { curl -sS --cacert api.crt -H "Authorization: Bearer $USED_TOKEN" "$@"; }
api $USED_API/v1/workloads -d '{"tag":"nightly","ttl":"2h"}'         # work going on: no restore meanwhile
api -X DELETE $USED_API/v1/workloads/wl_…                             # done
api $USED_API/v1/restore -d '{"at":"2026-12-21T02:00:00Z"}'
```

Whoever is logged in gets a warning first (`restore.grace`, 60 s); any input
cancels it. Details: DESIGN.md §6.9.

Update: `used update` (or `used update --check`). It fetches the latest
release, verifies its checksum, swaps the binary (the system one for a
system install, which needs admin/root) and restarts the daemon; session
agents restart themselves. `--version v0.3.0` pins or rolls back.
Upgrading a Linux system install from v0.3.0: after `used update`, run
`sudo /usr/local/bin/used install --system` once, so agents start via XDG
autostart.

Or from source:

```sh
go build -o used ./cmd/used && ./used install
./used status            # one-shot reading
./used daemon            # run: API socket + webhooks + MQTT
./used watch             # follow transitions
./used explain           # why is it in this state?
./used history --since 2h --exit-code   # anyone here? 0 no, 3 yes, 4 unknown
./used exec --tag job-7 -- ./render.sh
./used hold --for 2h     # I'm here, don't schedule
./used tray              # menu-bar / tray icon with hold and release (--background: detached)
```

Config: `used config` prints the paths and the effective config. The
per-user daemon reads `~/.config/used/config.toml` (macOS
`~/Library/Application Support/used`, Windows `%AppData%\used`), the system
service `config.toml` in the system dir. Changes apply after a restart;
unknown keys are an error.

To publish to MQTT (and show up in Home Assistant), add:

```toml
[mqtt]
broker        = "tcp://mqtt.lan:1883"
password      = "env:USED_MQTT_PASSWORD"
homeassistant = true
```

`used/<hostname>/state` then holds `active`, `present` or `unused` (retained),
`used/<hostname>/status` the latest full payload.

Every payload reports load as fractions of the machine plus its capacity
(CPU threads and cores, RAM, swap, VRAM). `[report] absolute = true` adds the
load in machine units too (`cpu_cores`, `mem_bytes`, `gpu_mem_bytes`).

Desktop notifications (workload started here, welcome back, holds) are
`[notify] enabled = true`. With the system service they appear in every
session through its agent.

To try new ways of telling whether someone is there, `[record] enabled =
true` keeps a detailed, admin-only recording (30 days). A small model learns
from it which signals mean someone is still there; it only advises (`used
explain`, to admins on a system install), and `sudo used learn eval` shows
whether it would have guessed better. Recordings older than `keep` are
deleted even after recording is turned off; uninstalling keeps them.

See [DESIGN.md](DESIGN.md) for the model, architecture, payload, API,
config reference and what is not built yet.
