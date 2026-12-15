# Dishy

Starlink status for the [Omarchy](https://omarchy.org) shell: a bar widget with
your live latency (or throughput), a colored health dot, and a rich dashboard
popup — latency/throughput/power graphs, outage log, obstruction view, data
usage, availability, dish alerts, and stow/unstow/reboot controls.

![preview](preview.png)

```
omarchy plugin add https://github.com/nulluserid/omarchy-dishy.git --enable
```

Then run `./install.sh` once from
`~/.config/omarchy/plugins/io.github.nulluserid.dishy/` to install the `starlinkd`
backend service.

After `omarchy plugin update`, run `./install.sh` to restart the daemon with
the new binary, then `omarchy-restart-shell` to reload the widget. An older
widget can't show coverage or reset usage. With an older daemon, the new
widget hides unverified figures and disables reset. [Usage starts fresh on
the first upgrade to corrected accounting.](#usage-and-availability)

## What it shows

- **Bar:** satellite glyph + health dot (green online / amber searching or
  attention / red offline / gray no data) and live latency, down throughput,
  typical active throughput, or icon only (click the widget's settings); on
  a vertical bar it is the glyph alone. Amber covers every attention-worthy
  dish alert (stuck motors, water, slow ethernet, … — heating and
  power-save stay green), a pending update reboot, and any disablement
  code. The tooltip leads with the state, up to three active alerts (the
  rest are counted) and the software-update state, then the numbers.
- **Auto-hide off-network:** if the dish stops answering and traffic exits
  through another carrier, the widget hides. With neither signal, it stays
  visible for up to 10 minutes after the last Starlink evidence. `starlinkd`
  keeps checking in the background and the widget reappears on Starlink.
  Turn this off with *Hide when not on Starlink*.
- **Bar placement (1.4):** Dishy sits in any bar section and moves like any
  Omarchy widget — `omarchy bar move io.github.nulluserid.dishy --section
  center` (or `right` / `left`); the dashboard follows the button.
- **Lives with the widget (1.7):** the backend is tied to the widget. The
  widget keeps `starlinkd` alive with a heartbeat; disable or remove the
  plugin and its daemon exits by itself within 15 minutes. The next shell
  start brings it back.
- **Panel:** click the widget to open the dashboard. It fits the available
  rows on open and keeps that height as data arrives. Scroll with the wheel
  or keyboard to reach anything below the fold.
  - a Starlink header: the state glyph, a status line (state · uptime ·
    GPS satellites · ethernet link — a segment is left out when the dish
    reports no reading for it, as current firmware does for GPS), and the
    dish's short id with its hardware/software versions
  - 15-minute latency and throughput graphs from one-second samples. The
    average latency guide and p95 use replies in the last **5 minutes**.
    The footer shows 15-minute ping loss and counts only dish-reported
    outages and seconds out.
  - **Last 24h:** typical active download speed by minute, with average and
    peak, beside power draw where the dish reports it. A blank chart can
    mean missing data or too little active traffic to plot.
  - up to six recent incidents for this dish in the last 24 hours, newest
    first. **Unreachable** means this machine lost contact. Only the dish can
    confirm a dish outage. Leaving a network or switching dishes is separate.
  - obstruction view (sky-coverage map + stats) beside the public IPv4
    address, approximate exit city/region and carrier from `ifconfig.co`
  - Today, All-time with its start date, availability and **Clear prior days**
  - up to three alert chips in the header row ("+N more" for the rest)
    and the software-update state
  - Stow / Unstow / Reboot — each behind an explicit click-to-confirm
- **Notifications:** current dish outages, local loss of contact and recovery,
  new dish alerts and sustained heavy obstruction. Starting up without a dish,
  leaving the network and recovering old events don't trigger outage alerts.
  Rate-limited (burst 5, then one per 10 s); a refused `notify-send` is
  reported once in the journal at startup and disables notifications for that run.

## Usage and availability

**Today** estimates downloads and uploads for **all devices using this dish**
on the machine's local calendar day. **All-time** includes Today plus completed
days since the date shown. Dishy adds the bytes before rounding to decimal GB.
These are local estimates, not this machine's traffic or Starlink billing totals.

The tested dish API provides one-second rates, but no usable cumulative byte counter.
Dishy counts each valid second once. It never multiplies the live speed by
time between polls or adds up the chart averages. With the panel closed,
usage normally updates once a minute.

- **Coverage:** hover for measured, unknown and pending time. A measured
  zero counts as covered. **Pending** means the next poll may still fill in
  those seconds. The dish keeps only the latest 15 minutes. After 90 minutes
  without new history, at least 75 minutes are already unknown. If a poll
  confirms the dish stopped recording samples, the gap up to that poll is
  unknown too. **Partial** means some time is unknown, even if more samples
  could still arrive.
  After sleep or shutdown, Dishy can recover new samples
  if the same dish's history continues from its saved position. A 90-second
  gap can fill completely. After five hours, even a full 15-minute history
  leaves 4 hours 45 minutes unknown. If the dish recorded far fewer seconds
  than you were away, a clock change or pause in sampling can make the dates
  uncertain. Dishy leaves that gap unknown rather than adding yesterday's
  traffic to Today.
- **Switching dishes:** each dish keeps its own totals. First connection and
  confirmed switches start counting from that point, even if the graph shows
  earlier samples. Returning to a dish resumes its saved totals.
- **Availability:** the share of observed time online today or this session
  (since daemon start or a confirmed switch). On a verified Starlink route,
  time between consecutive failed polls counts as unavailable. A single
  miss, sleep and time away don't. Recovered traffic doesn't fill in
  availability. Hover for observed time; a dash means no figure is available.

**First upgrade:** older versions could count traffic twice, including part
of today. On first loading each retained dish, Dishy archives the old partial
day and completed days once under `uncorrected` in `daily.json` and starts
both figures from zero. The old totals can't be reliably corrected.

**To start All-time over**, click **Clear prior days**, then **Confirm?**
within four seconds. All-time now equals Today and starts at local midnight
for this dish. Today's usage and coverage, availability, charts and the
upgrade archive stay intact. If the panel says “Reset unconfirmed,” check
the refreshed All-time figure before trying again.

**Retention:** Dishy keeps minute history for today and the previous 29 local dates.
All-time can go back further. At startup and when chart history rolls to a
new day, Dishy removes dish records inactive for over 30 days, including
their archives. It keeps up to 64 dishes, evicting the least recently active first.

## Requirements

- A Starlink dish reachable at `192.168.100.1` (default; any router setup that
  lets the Starlink app work also lets Dishy work)
- Omarchy's shell (Quickshell) — this is a `bar-widget` plugin
- `systemd` user session for the backend service
- `notify-send` for notifications (optional; already part of Omarchy)

`backend/bin/starlinkd` is a committed static Go binary (no runtime
dependencies, deterministically built with `CGO_ENABLED=0 -trimpath
-buildvcs=false` and version-stamped to the release tag — verify with
`go version -m backend/bin/starlinkd` and `backend/bin/starlinkd -version`).
To rebuild it yourself at a tag: `backend/build.sh` needs the exact Go version
in `backend/go.mod`, `jq`, `protoc`, `protoc-gen-go v1.36.12`, and
`protoc-gen-go-grpc v1.6.2`; the protobuf descriptors are captured from the dish itself via
gRPC reflection (`backend/proto/dish.pb`) — nothing hand-maintained.
The build refuses a different compiler or a version stamp that disagrees with
the manifest. Source and bundled-runtime vulnerability scans, tests, and a
byte-identical rebuild are required before release (see [RELEASING.md](RELEASING.md)).

## Install

1. `omarchy plugin add https://github.com/nulluserid/omarchy-dishy.git --enable`
2. `cd ~/.config/omarchy/plugins/io.github.nulluserid.dishy && ./install.sh`
   (installs + enables the `starlinkd` systemd user service)

The installer refuses other checkouts: the service always runs the canonical
plugin path above, so running it in a development clone must not silently
restart a different binary.

The installer trusts no caller `PATH`: it runs only the standard tools from a
closed `PATH`, refusing if one is missing; it refuses to write when a
directory up to `$HOME` is writable by group/others or owned by someone else
(the message names the fix); and it backs up an existing unit before
replacing it. `SYSTEMCTL` overrides the systemctl path (used by the hermetic
test).

Optional keybind — toggle the panel with `omarchy-shell dishy toggle`.

The dish address is a widget setting (default `192.168.100.1:9200`; changing
it is pushed to `starlinkd` live, no restart). There is deliberately no DNS
fallback: on a VPN or foreign network, a hostname must not silently redirect
dish traffic.

Upgrading from ≤ 1.1.1: run `./install.sh` once — the service unit no longer
pins the dish target, which is what makes the setting (and `starlinkd set
host`) effective.

Upgrading from ≤ 1.6.0: `omarchy plugin update --yes`, run `./install.sh`
once (it installs the updated service unit: more sandboxing, and the daemon
now exits when the widget is gone), then restart the shell
(`omarchy-restart-shell`). Until the shell restarts the old widget sends no
heartbeat, so the daemon exits after 15 minutes and the readout goes stale —
the restart brings both back.

## Remove

The daemon also exits by itself within 15 minutes of the widget being
disabled or removed; the manual steps below still remove the unit and state.

```bash
systemctl --user disable --now starlinkd.service
rm ~/.config/systemd/user/starlinkd.service
systemctl --user daemon-reload
omarchy plugin remove io.github.nulluserid.dishy   # or delete the plugin directory
rm -rf "${XDG_STATE_HOME:-$HOME/.local/state}"/starlinkd  # optional: usage/outage history
```

## Marketplace

Dishy's Omarchy plugin marketplace entry: [`io.github.nulluserid.dishy`](https://plugins.omarchy.org).
A listing is pinned to a validated commit — not a tag: once listed, changes to this repo
reach users via the marketplace's
[verification flow](https://github.com/omacom/omarchy-plugin-marketplace/blob/main/VERIFICATION.md).
Keep `main` shippable and tag releases as usual. The full release + deploy +
marketplace-update pipeline lives in [RELEASING.md](RELEASING.md).

## How it works

Two small pieces with one tiny file contract:

```
starlinkd (Go daemon, one static binary)          Dishy plugin (QML)
  gRPC 192.168.100.1:9200 — GetStatus +            bar widget + dashboard,
  GetHistory cursor-delta over the dish's          reads the state files,
  900-sample ring, derives stats once,             never talks to the dish
  writes atomic JSON  ──────────────────────▶      (FileView + JSON.parse)
```

Default polling intervals (a slow or failed request can delay fresh data):

| Situation                        | Status writes | History ingest | hist.json | Obstruction map |
|----------------------------------|--------------:|---------------:|----------:|----------------:|
| Dashboard open                   | every 2 s     | every 2 s      | every 2 s | every 60 s      |
| Dashboard closed                 | every 10 s    | every 60 s     | never     | never           |

The daemon also requests dashboard data at startup. It can fetch history
early after a gap, reconnection or confirmed switch. A first failure or
route change can trigger a short status probe (every 2 s for 30 s).

Opening the dashboard tells `starlinkd` to refresh immediately and poll fast
(`starlinkd panel open` over a small Unix socket); closing it ends the fast
polling lease. While the dashboard is open, the widget also rereads status as
soon as `starlinkd` publishes it, so the dashboard and the bar readout follow
the daemon's publications whatever the bar refresh interval is; a 2 s refresh
is the fallback should a publication's signal be missed. Closed, the bar reads
on its own interval and watches nothing. Off-network detection uses the exact
dish gRPC target
answering back *as a Starlink dish* (dish device info present; a cable modem
squatting on that address does not count) and the egress carrier (`AS14593`
via `ifconfig.co`; the dish LAN subnet is deliberately not a signal — router
mode LANs use 192.168.5.x/10.0.0.x while all of them route the dish address)
— with a 10-minute grace when there is no evidence at all
(captive portal, dish outage).

The egress lookup asks `ifconfig.co` every 5 minutes, off Starlink too,
without an API key. It can refresh every minute during classification or
while the panel is open. A failure delays retries for 5 minutes unless
the default route changes. The lookup uses IPv4 only, so
the address and exit location it shows are the IPv4 ones. A failed lookup
keeps the last answer for 15 minutes at most; on an IPv6-only network there
is then no egress line.

State lives in the daemon's state dir — `$XDG_STATE_HOME/starlinkd`, or
`~/.local/state/starlinkd/` when that variable is unset. The dashboard reads
`status.json` (including up to 24 recent incidents) and matching `hist.json`
(15-minute series and obstruction map). Each dish has
its own `daily.json` (usage and availability), `outages.json` (recent
incidents) and `day-YYYYMMDD.json` (minute charts) under `dishes/<dish.dir>/`.
The daemon publishes its directory as the symlink `$XDG_RUNTIME_DIR/starlinkd`.
The widget tries the other path when its current source (the link or the
default path) goes missing or stale. `STARLINKD_STATE_DIR` overrides the
daemon's state directory. The widget passes its selected path to one-shot
commands through the same variable.
The full contract is documented in
[`backend/CONTRACT.md`](backend/CONTRACT.md).

`backend/bin/starlinkd` accepts `stow`, `unstow` and `reboot`. The widget
uses `panel open|close` for polling and `panel alive` for its heartbeat.
`panel reset-usage GUARD` requires the current `usage.resetGuard` from
`status.json` for the confirmed dish and day. `read-events` remains available
for the machine-wide `events.jsonl` log; the dashboard uses the per-dish list.

## Demo kit

`backend/demo/` is a development tool for working on Dishy off Starlink: a
loopback-only fake dish with scenarios (`clean`, `busy`, `trouble`), a seeded
sandbox state dir, and a local egress answer the daemon reads through
`-geo-url`. It is not installed, started or referenced by `install.sh`, the
service unit or the plugin's QML.

- **Privacy rule:** never real state, a real IP or location, the real
  notifier or the real daemon. Everything it shows is invented and lives in
  its own run directory.
- **Live-widget rule:** a live-shell demo needs the widget's *Dish address*
  setting to point at the demo target (`127.0.0.1:9210`) for the session.
  You set that setting and restore it afterwards — the kit never edits your
  shell settings.

See [`backend/demo/README.md`](backend/demo/README.md).

## License

Dishy's own code is MIT-licensed — see [LICENSE](LICENSE). The bundled
`starlinkd` executable also includes third-party components under their own
terms; their licenses, copyright notices, and patent grants are included in
[`backend/THIRD_PARTY_NOTICES.txt`](backend/THIRD_PARTY_NOTICES.txt).
