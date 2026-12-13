# starlinkd ⇄ plugin contract (v8)

Ground truth: live Starlink Mini, hw `mini1_panda_prod1`, fw `2026.09.08.mr86422`,
API v43, gRPC `192.168.100.1:9200`, service `SpaceX.API.Device.Device/Handle`.
Captures in `testdata/*.real.json` are the authoritative field reference.

## Compatibility and publication

v8 adds watch and sample identity, coverage, recent incidents and a guarded
usage reset. The GB keys remain, but their source and start date change.
Upgrade the daemon and widget together. A v7 or older widget can't validate
the new fields and may still use the machine-wide log. With legacy or
malformed snapshots, omit unverified values and disable reset. Older `panel`
clients reject the unknown reset mode; an old daemon can't commit it.

The daemon replaces each JSON snapshot atomically (temporary file + rename).
Files don't change as one transaction. If a routine ledger write fails,
the daemon withholds usage and reset, keeps the checkpoint in memory and
retries before switching dishes. Migration and reset also sync the file
before rename and its directory afterwards. A nonblocking exclusive lock
on the state directory excludes a second daemon, including `-once`.
For rollback, stop the writer and restore both the pre-upgrade state and
matching binary. Older writers can discard newer fields.

`status.json`, `hist.json`, `events.jsonl` and `config.json` live at the state
root. `dishes/<dish.dir>/` holds each dish's ledger, recent incidents and
minute history. Timestamps are Unix seconds unless noted. Calendar dates
use the daemon's local time zone. The examples use UTC as local time:
All-time starts at midnight on 2026-12-12; the poll is at noon on 2026-12-13.

## status.json — bar and dashboard

Every tick: normally 2 s while open, 10 s while closed, 2 s during a short
probe burst. The panel fits its opening height to the dashboard and up to
six current rows. Missing data gets placeholders. Later changes scroll
within that height; opening requests an immediate refresh, not a deadline
for fresh data (each dish RPC can take up to 3 s).

```json
{
  "ts": 1797163200,
  "watchId": "0123456789abcdef0123456789abcdef",
  "pending": false, "sampleTs": 1797163200, "histRevision": 42,
  "ok": true,
  "error": "",
  "dish": { "id": "demo-a", "hw": "mini", "sw": "demo",
            "dir": "demo-a", "bootCount": 3, "uptimeS": 3310, "ethMbps": 1000 },
  "state": "ONLINE",
  "stateDetail": "SOFTWARE_UPDATE_REBOOT_PENDING",
  "live": { "latencyMs": 18.0, "downMbps": 14.2, "upMbps": 1.2, "powerW": 13.0,
            "typicalDownMbps": 11.4 },
  "lat5m": { "samples": 300, "p50": 18.5, "p95": 24.0, "mean": 19.1 },
  "drop15m": { "samples": 900, "ratio": 0.01, "totalOutageS": 9, "count15m": 1 },
  "outages": [
    { "start": 1797162700, "end": 1797162709, "durS": 9, "cause": "NO_SIGNAL",
      "source": "dish", "ongoing": false, "leftNetwork": false,
      "dishSwitched": false, "softwareUpdate": false, "reboot": false }
  ],
  "usage": { "valid": true, "date": "2026-12-13", "since": 1797033600,
             "through": 1797163200, "observedS": 26100, "allTimeObservedS": 110100,
             "downGB": 1.25, "upGB": 0.04, "allTimeDownGB": 4.5, "allTimeUpGB": 0.1,
             "resetGuard": "abcdef0123456789abcdef0123456789" },
  "avail": { "todayS": 25200, "sessionS": 1200, "todayPct": 100, "sessionPct": 100 },
  "obs":  { "fraction": 0.00213, "timeObstructedS": 12, "validS": 3177 },
  "alerts": [ { "id": "install_pending", "label": "Install pending" } ],
  "update": { "state": "REBOOT_REQUIRED", "progressPct": 1.0 },
  "gps": { "valid": true, "sats": 22 },
  "link": { "onStarlink": true, "reason": "dish", "since": 1797162000,
            "lastDishOK": 1797163200 },
  "geo":  { "ts": 1797163100, "ip": "192.0.2.10", "city": "Example",
            "region": "Example", "country": "US", "asn": "AS14593",
            "org": "Starlink", "isStarlink": true }
}
```

### Identity and freshness

- `ts` is the poll time. The widget rejects future status and status older
  than 30 s. `sampleTs` and `usage.through` allow up to 3 s of sequence
  jitter ahead of the poll. A failed poll (`ok:false`, `live:null`)
  can still report saved counters and history for a known watch. `sampleTs`
  is the estimated time of the newest history slot (0 = unknown), even
  when that slot is a gap. Failed, skipped or unchanged fetches don't advance it.
- `dish.id` identifies the adopted dish, not its network address. Use
  `dish.dir` for the partition name. The widget verifies it against the ID.
  `config.json`'s `lastDish` allows preload, not proof of current identity.
  First adoption is immediate; switching takes two consecutive matching
  answers. A failed poll breaks the sequence. A missing or pending identity
  (`pending:true`) can't authorize accounting, a new dish label or reset.
- `watchId` is a fresh 32-digit hex string on adoption, restart or switch.
  Pair history by state source, watch and numeric `histRevision`. On a
  source or watch change discard old graphs, map, held readings, events,
  confirmations and late replies. A return to the same dish after a switch
  is a new watch.

### Readings

- `state` ∈ ONLINE | SEARCHING | NO_SIGNAL | THERMAL_SHUTDOWN | BOOTING | OFFLINE | NO_DATA
  (no OBSTRUCTED state — this firmware reports no live obstruction flag)
- `stateDetail`: `SOFTWARE_UPDATE_REBOOT_PENDING` | disablementCode other than OKAY or UNKNOWN_STATE | `""`
- Clipping (v5): `dish.id`, `hw` and `sw` are cut to 64 runes and `error` to
  200; `geo.city`/`region`/`org` to 128, `geo.country` to 16, `geo.asn` to
  32. Control characters (Unicode Cc), format characters (Cf)
  and invalid UTF-8 are dropped from every dish- and egress-derived string
  before the cap counts. The same clipped strings are what reach config.json,
  events.jsonl and notifications ("Security hardening").
- `live.latencyMs`, `downMbps` and `upMbps` come from GetStatus. History
  supplies power, typical speed, latency guides and loss. Select the time
  window first, then exclude missing or invalid samples. `lat5m.samples`
  counts replies in the last 300 seconds; `p50`, `p95` and `mean` describe
  those replies, not the full 15-minute graph or the last 300 successes.
  `drop15m.samples` counts valid drop readings in the last 900 seconds,
  including lost pings. `ratio` is their mean. Zero samples means the
  corresponding statistic is unknown, even if its numeric field is zero.
- `live.typicalDownMbps` (v3): last minute's typical ACTIVE downlink — samples
  ≥1 Mbps count as active, the fastest 10% of those are trimmed, and ≥4 active
  samples are required. The bar may hold a value across idle stretches for
  up to 5 minutes from the sample. `~` marks a value over 30 s old or from
  an earlier sample.
- `live.powerW` requires a successful tick and a positive latest power
  reading less than 60 s old. Omission means no current reading, never
  0 W. Use the history series to tell whether the dish has reported power.
- The panel requires `usage.valid:true` and a `date` (`YYYY-MM-DD`) matching
  both the poll's local date and the current local date. It also hides
  availability across midnight until the first new-day status.
  `since` is the start of All-time, displayed as a local date. `through`
  marks the usage cursor time, not a guarantee that every earlier second
  was measured. Optional `usage.frozenAt` is the Unix time in seconds of
  the last history poll that confirmed an unchanged counter. It doesn't
  advance `through`. Unmeasured time through that poll is unknown.
  `downGB` and `upGB` are Today's downloads and uploads.
  `allTimeDownGB` and `allTimeUpGB` already include Today. `observedS`
  and `allTimeObservedS` count valid throughput seconds. The panel measures
  elapsed time up to `ts` from local midnight for Today and from `since`
  for All-time. Pending seconds must fall after `through`, `frozenAt`
  (when present) and first activation, within the last 900 s. The panel
  counts measured seconds first. Any remaining time outside that pending
  window is unknown and makes the period partial. A zero cursor means
  coverage is unknown.
  No samples means unknown traffic, not measured zero. `resetGuard` is
  opaque hex, absent when reset is unavailable.
- `avail.todayS` and `sessionS` are the eligible observation times for
  `todayPct` and `sessionPct`. A zero denominator means unknown (`null`),
  not 0% or 100%. These seconds are independent of usage coverage.

### Outages

`outages` contains at most 24 recent rows for this dish, newest first,
limited to the trailing 24 hours. The daemon persists a bounded per-dish
record across restarts. The panel shows up to six rows and uses the same
intervals for the chart strips and tooltips. It doesn't read `events.jsonl`.

- `source:"dish"` reports a dish event. `source:"daemon"` records local
  loss of contact (**Unreachable**), not proof of dish downtime. Repeated
  reports don't create rows. For positive overlaps use the dish cause
  and interval; nearby times alone don't establish a match. `softwareUpdate` and
  `reboot` annotate supported causes. `leftNetwork` and `dishSwitched`
  mark separate, neutral transitions.
- `start` and `end` are timestamps; `durS` is duration in seconds.
  All three can include fractions of a second.
  Use the supplied interval even when `ongoing` is true. A local interval
  stops at the last evidence; never extend it across a gap with `now-start`.
- `drop15m.count15m` counts distinct retained **dish** events overlapping
  the trailing 15 minutes, before display limits. `totalOutageS` is the union
  of their clipped intervals, rounded once (0–900 s). A 112-second event starting 60 s
  ago contributes one event and 60 s. An overlapping event wholly inside
  those 60 s adds one event but no seconds. With no valid drop samples,
  the panel shows a dash for the whole footer.

### Network

- `link` (v2): off-network UI marker. `onStarlink:false` ⇒ the machine is
  off-network for display purposes: with auto-hide enabled the bar hides
  and the panel closes. Time away doesn't accrue downtime. `reason` ∈
  `dish` (GetStatus answered back as a
  Starlink dish — the response carries dish device info; a cable modem or
  router holding the target address that answers without it does not count) |
  `egress` (Starlink carrier on the
  exit path) | `egress-other` (fresh geo with a non-Starlink carrier) | `grace`
  (no evidence at all: hold the last belief for 10 min from the last evidence,
  then hide; outage notifications and downtime booking require a confirmed
  reason, never the grace hold). `since` = unix s of the last `onStarlink`
  flip; `lastDishOK` = unix s of the last verified dish answer. Missing
  `link` block (v1 daemon): consumers must default to visible.
- `geo` (v2, omitted until the first lookup — and again once the last result
  is over 15 min old or the network evidence is invalidated): egress info from
  `https://ifconfig.co/json` (`-geo-url` overrides the endpoint) — public IP,
  approximate exit city/region/country, carrier (`asn`, `asn_org`), and
  `isStarlink` (AS14593 or SpaceX/Starlink org string). Refresh: 5 min
  settled (with the dashboard open, forced on open + every heartbeat whenever
  the answer is over 60 s old — so at most ≈1/min, the provider's courtesy
  limit), 1 min only while classifying — no fresh geo answer yet (daemon
  start, or the last one older than the 10-minute grace window) or right
  after a default-route flip. Once a lookup is consumed the settled 5-min
  clock applies off-network too: a machine parked on another carrier (fresh
  `egress-other`) is asked every 5 min, not every minute. After a failed
  lookup nothing is retried for 5 min, except that a default-route flip still
  looks up on the next tick; the next success ends the backoff. The egress
  lookup dials IPv4 only and accepts only an IPv4 address: an answer whose
  `ip` is anything else — IPv6, malformed, missing — is a failed lookup, and
  `geo.ip` is always a parsed IPv4 address (the other fields are clipped).
  Last-good is bounded: a failed lookup keeps the previous result, but one
  older than 15 minutes without a successful lookup is no longer published —
  the block is omitted and the egress line goes away rather than show an
  address the machine has left. With no IPv4 route the lookup fails, so once
  the last answer is 15 minutes old there is no egress line. No
  API key. Lookups run off the tick path, and results are stamped when the
  request is launched — the answer describes the network as of then, so a
  lookup in flight during a route change can never pass for a post-change
  answer.

## hist.json — dashboard graphs

Written on successful active status ticks, including startup. Each successful
history replacement advances `histRevision` before status publication, even
if the sample time hasn't changed. A failed write leaves the revision alone.
Idle polls normally refresh the in-memory ring every 60 s, so `sampleTs`
can advance ahead of the file.

Require the same `watchId` and positive `histRevision` as status, with
`hist.ts == status.sampleTs > 0`. On mismatch retry on the next refresh.
While waiting for a newer revision the panel may keep an older matched
chart for the same watch and source, with its age visible. The live plot
indicator requires a match, `ok:true` and a sample no older than 30 s.
Example with series shortened to three entries:

```json
{
  "ts": 1797163200, "watchId": "0123456789abcdef0123456789abcdef", "histRevision": 42,
  "n": 900, "intervalS": 1,
  "latencyMs":  [18.1, 18.2, 18.3],
  "downMbps":   [14.2, 13.9, 15.0],
  "upMbps":     [1.1, 0.9, 1.3],
  "powerW":     [13.0, 16.8, 13.0],
  "dropRate":   [0, 0, 0],
  "outages": [
    { "start": 1797162700, "end": 1797162709, "durS": 9, "cause": "NO_SIGNAL",
      "source": "dish", "ongoing": false, "leftNetwork": false,
      "dishSwitched": false, "softwareUpdate": false, "reboot": false }
  ],
  "map": { "rows": 2, "cols": 2, "maxThetaDeg": 90.0, "snr": [0.8, 0.9, -1, 1] }
}
```

All five series arrays have exactly `n` entries (daemon: 900; reader
accepts 1–900), oldest→newest, 1 s apart. Missing or unwritten slots
are null. A fully lost ping has
`latencyMs:null` and `dropRate:1`. The legacy `outages` array is dish-only
(newest first, up to 20); use `status.json` for the merged list.

- `powerW` (v6): exactly `n` entries like every series, but null throughout
  when the ring holds no sample above 0 — the dish reports no `power_in`
  or reports 0 W for every sample. Null means no reading, never 0 W.
  A metered dish's own 0 W sample, should one
  occur, is published as the 0 it measured.
- `map` (v5): null until accepted. Rows and cols each 1..256, exactly
  rows·cols cells in row-major order, each a
  finite raw value that rounds into [-1, 1] (0..1 per cell, -1 = no data).
  Anything else refuses the map whole and prints the reason on stderr
  (journald under systemd) with or without `-v` — once per distinct reason,
  until the reason changes or a map is accepted again; the
  DishGetObstructionMap reply is capped at 1 MiB per call. Refreshed every
  60 s on active ticks; a refused or failed attempt also waits
  60 s, and the last accepted map is kept.

## daily.json — per-dish accounting

The ledger has its own `version` (2; legacy files were unversioned).
Example excerpt corresponding to the usage figures above:

```json
{
  "version": 2, "date": "2026-12-13", "since": 1797033600, "cutoff": 1797033600,
  "checkpoint": { "counter": 3293, "ts": 1797163200, "boot": 3,
                  "uptime": 3310, "haveUptime": true },
  "downBytes": 1250000000, "upBytes": 40000000, "observedS": 26100,
  "allTime": { "downBytes": 3250000000, "upBytes": 60000000, "observedS": 84000 },
  "onlineS": 25200, "totalS": 25200, "outages": 0, "lastSeen": 1797163200
}
```

The root holds Today. `allTime` holds completed days only. Both can have
`carry` with `down` and `up` fractions of a byte. `checkpoint` advances
past invalid slots too; coverage doesn't. A sample must be newer than
`cutoff` and at or after `since`.

Two optional `checkpoint` fields preserve timing across restarts:

- `skipThrough` is the last counter to exclude (inclusive) when recovering
  usage or rebuilding charts after a gap. `ts` can mark a new baseline
  even when no sample has a reliable time.
- `frozenAt` records the last poll that saw the counter unchanged, in Unix
  seconds. It leaves `ts` intact and helps date new samples when the
  counter resumes advancing.

### Usage and recovery

These local estimates cover **all devices using the dish**. The tested API
provides no usable cumulative WAN byte counter. They don't measure this
computer's traffic or reproduce Starlink billing.

1. Sum unrounded one-second GetHistory rates separately for down and up.
   Divide bits by eight, preserving fractional carry. A real zero counts
   toward coverage. Invalid or missing samples add neither bytes nor
   coverage. Never extrapolate live speeds between polls or integrate
   active-minute averages. For example, 600 valid seconds at 8,000 bit/s
   add 600,000 bytes whether the panel is open or closed.
2. Persist both byte counters, coverage, cursor, sample time and boot
   evidence together. A replay adds nothing. First adoption and a confirmed
   switch start a new watch without importing earlier usage. The chart can
   still show earlier history. On same-dish resume or restart, count only
   provably unseen samples still available. A changed boot count or lower
   uptime establishes a new baseline without booking that batch. An equal
   or lower counter alone doesn't lower the saved usage cursor.
   If the cursor advances far fewer seconds than elapsed during an absence,
   a clock jump or sampling pause makes sample times uncertain. Leave the
   gap unknown. Don't assign those samples to the seconds just before
   reconnection or count them toward either day's bytes or coverage.
3. Assign each reliably timed second to its local calendar date, even
   across midnight or daylight-saving changes. Roll `downBytes` and `upBytes` into
   `allTime` only on forward day changes. Late samples for
   earlier days go there directly. A minute spanning 23:59:30–00:00:29
   contributes 30 seconds to each date. For status, add Today's bytes to
   completed bytes **before** rounding to two decimal places in GB (10⁹ B).

With a continuous checkpoint, a 90 s absence can yield 90 new seconds.
After 90 minutes without fresh history, at least 4,500 s are unknown and
at most 900 s are pending, even before the next history poll. After 5 h
with a full 900 s ring, at most 900 s are recoverable and 17,100 s remain
unknown. Neither interval supplies missing availability observations.

### Upgrade, reset and retention

- On first load of each retained legacy partition, archive its old date,
  today's bytes and completed bytes in both directions under `uncorrected`
  in the same atomic replacement that starts corrected usage at zero.
  Both buckets could include duplicate estimates. Never scale them, roll
  them forward or count history before the cutoff. New partitions have no
  archive. Ignore legacy root totals, which can mix dishes. Only a missing
  file starts an empty ledger. Loading a read-only, unowned, unreadable,
  corrupt, oversized or unsupported ledger disables usage and reset;
  ordinary ticks won't overwrite it.
- **Clear prior days** removes only completed usage and its coverage for
  the confirmed dish. Set `since` to today's local midnight, keeping
  Today's bytes, coverage, cursor and any stricter first-use or upgrade
  cutoff. All-time equals Today. Keep the archive, charts, availability
  and other partitions intact. See `panel reset-usage` below.
- Sweep before startup adoption and when minute history rolls to a new
  local day. Keep today and the previous 29 dates, including legacy root
  day files. Remove whole partitions older than the 30-day cutoff, including
  All-time and the archive. Activity uses the later of `lastSeen` (last
  verified good tick; file mtime if unavailable) and midnight UTC after the
  newest day filename's date. Migration doesn't renew activity. On switch,
  evict least recently active noncurrent partitions above the 64-dish cap.

### Off-network accounting

Availability divides online seconds by observed seconds, retaining
fractional intervals and rounding percentages to two decimals. Between
verified successful polls, the ending state determines whether the interval
was ONLINE. Between consecutive eligible misses, the interval counts as
unavailable. Exclude the time from the last success to the first miss
and from the last miss to the next success.
Session starts at daemon start or a confirmed switch. Today keeps only
the part since local midnight.

A negative interval, a gap over 30 s or a wall-clock/elapsed-time difference
over 1 s breaks observation. Route and target changes also invalidate
evidence. Grace and off-network failures add no observed time. Starlink
egress alone doesn't identify a dish. History recovery never fills these gaps.

## day-YYYYMMDD.json — per-dish minute history

One file per local day, atomic writes, normally throttled to one per 30 s
(a completed minute forces a write). `minutes` has 1,440 local clock slots,
0 = midnight. Example excerpt:

```json
{ "date": "2026-12-13", "lastTs": 1797120179,
  "minutes": [ { }, { }, { "ts": 1797120120, "downTyp": 11.4, "ping": 18.6, "up": 1.2,
                            "drop": 0.0008, "powerW": 13.4, "n": 60 } ] }
```

Per minute: `downTyp` — typical ACTIVE downlink, Mbps (samples ≥1 Mbps count
as active; fastest 10% trimmed; ≥10 active samples for a completed minute,
≥4 for the in-progress one), `ping` — median answered ping (ms), `up` — mean
active up (Mbps), `drop` — mean drop rate over all real samples, `powerW` —
mean input power, `n` — real samples (firmware phantoms excluded).

`lastTs` marks the newest aggregated sample. `open` retains up to one
minute of inputs across restarts. Skip already aggregated samples. `n` distinguishes
no data from measured minutes with too little active traffic for `downTyp`.
Last 24h follows elapsed minutes across up to three local dates. A minute's
`ts` is its Unix start. When a clock minute repeats, the later occurrence
can replace the earlier one; plot only the matching timestamp. Leave both
occurrences blank for ambiguous legacy slots. Samples older than the open
chart date don't rewrite prior files. Minute files don't determine usage
or availability.

## outages.json — per-dish recent incidents

The daemon saves this file on change and checks `dishId` on load.
`dish` and `local` each hold up to 100 intervals, oldest first, with
`startNs` and `endNs` in Unix **nanoseconds**. A repeated dish start and
cause can extend an interval. Expire intervals that no longer overlap the
last 24 hours. Only the current watch can mark local contact loss ongoing.

## events.jsonl — append on transitions; rotate >512 KiB → events.old.jsonl

This is a machine-wide compatibility log. Don't assign old unscoped rows
to the currently connected dish.

```jsonl
{"ts":1760000000,"type":"outage_start","cause":"BOOTING"}
{"ts":1760000060,"type":"outage_end","cause":"BOOTING","durS":60}
{"ts":1760000100,"type":"alert_set","id":"thermal_throttle","label":"Thermal throttle"}
{"ts":1760000200,"type":"obstruction_heavy","fraction":0.012}
{"ts":1760000300,"type":"state_change","from":"SEARCHING","to":"ONLINE"}
```
Types: outage_start, outage_end, alert_set, alert_cleared, obstruction_heavy,
state_change, dish_switch (`{"type":"dish_switch","from":"demo-a",
"to":"demo-b"}` on a confirmed switch, not proof the old dish recovered).
`obstruction_heavy` hysteresis:
fire at fraction >0.01 sustained
60s; re-arm only after <0.005 for 300s.

## Notifications (notify-send, app-name "Dishy")

| event              | summary              | body                        | urgency |
|--------------------|----------------------|-----------------------------|---------|
| outage_start (dish) | Starlink offline    | cause, humanized            | normal  |
| outage_start (local) | Starlink unreachable | This device lost contact with the dish | normal |
| outage_end (dish) | Starlink online | cause, humanized | normal |
| outage_end (local) | Starlink contact restored | "Unreachable for Xm Ys" | normal |
| alert_set          | Starlink alert       | label                       | normal  |
| obstruction_heavy  | Starlink obstructed  | "X.X% obstruction, last 60s"| normal  |

The first verified status establishes a baseline, even if it isn't ONLINE.
Local loss of contact requires two consecutive failed polls, Starlink
egress and a verified dish on the current route. A verified reply restores
contact; a dish outage requires ONLINE for recovery. A gap, departure or
switch ends observation silently. Only a new, still-current dish outage
on a non-ONLINE tick can notify. Its start must fall within the latest
history refresh interval (at most 122 s), with at least 60 s between
dish outage announcements. Historical rows aren't replayed as notifications.

Rate (2026-11-23): every notification draws one token from a single bucket,
whatever fired it — capacity 5, one token back per 10 s on the monotonic
clock, full at daemon start. The dish decides which transitions fire (19
alert booleans can flip per tick; a good / fail / fail flap is an outage pair
every few ticks), so a gate per source never adds up to a bound. A
notification the bucket cannot pay for is dropped; its event is still
appended to events.jsonl.

Trust (v5): `notify-send` is resolved once at daemon start (`exec.LookPath` →
absolute path → `stat`) and accepted only as a regular file owned by root or
the daemon's user with no group/other write bits. Root is read as uid 0 — or,
inside a user namespace that leaves host root unmapped, as the kernel's
overflow uid. systemd starts the daemon that way under the shipped unit (its
sandboxing directives need a private user namespace; `/proc/self/uid_map` is
`1000 1000 1`), and there every unmapped host uid, root included, is reported
as `/proc/sys/kernel/overflowuid`: the root-owned `/usr/bin/notify-send`
shows as uid 65534. The acceptance applies only when host root is unmapped and
the owner equals that overflow uid; with host root mapped, or either `/proc`
file unreadable, the strict rule stands. Limitation: inside such a namespace a
root-owned file and one owned by another unmapped host uid are
indistinguishable — accepted because the path comes from the service's own
PATH (the user's configuration, the daemon's own trust domain) and the
regular-file and write-bit rules apply to it unchanged. A refusal disables
notifications for the run and is reported once at startup on stderr as
`starlinkd: notifications disabled: <reason>` (journald under systemd — no
`-v` needed); a successful resolution is logged only with `-v`. The helper
is never resolved from PATH at notification time, and with no trusted path
stored nothing is spawned. `-once` and the CLI subcommands never resolve it.

## CLI controls (dial-on-demand, then exit)

`starlinkd stow|unstow|reboot [-t 192.168.100.1:9200]` — exit 0 on success,
nonzero + stderr message on failure. Reboot = `reboot` request.

`starlinkd set host <host[:port]>` (v3) — change the dish target. Validates
(default port 9200 appended when omitted; no whitespace/control chars; bare
IPv6 requires brackets), then pushes to the running daemon via the control
socket — live connection swap, config.json persisted. With no daemon
listening, config.json is written directly and used at the next start.
Target precedence for the daemon and `set host`: explicit `-t` flag >
config.json > 192.168.100.1:9200 (the one-shot `stow|unstow|reboot` controls
resolve config.json > default when `-t` is absent). Deliberately no DNS
fallback: a VPN or foreign network must not silently redirect dish traffic.

`starlinkd panel reset-usage GUARD` (v8) — **Clear prior days**. Pass the
exact `usage.resetGuard` from fresh status. The panel captures it on the
first click and allows 4 s to confirm. Closing or changing context cancels
the armed action. At execution the daemon checks the guard for this watch,
dish and local date, successful status at most 30 s old, a saved ledger,
no pending identity and no queued control commands. It saves the replacement,
rotates the guard and updates only `usage` in status without refreshing `ts`.

Exit 2 means malformed arguments. Exit 0 requires the exact commit reply.
A failure before replacement leaves the old ledger intact. On exit 1,
refresh status and check the guard and totals before retrying: the ledger
may have changed even if directory sync, publication or the reply failed.

`starlinkd panel open|close|alive` — the panel channel (see "Panel control
socket"). `panel alive` is the widget's heartbeat: it waits for the reply and
exits 0 only on the daemon's `ok`. The heartbeat and reset are `panel` modes because
that is fail-safe on older binaries: pre-v1.9.3 binaries ignored unknown
top-level verbs in `flag.Parse` and started a full daemon beside the real
one (v1.9.3+ rejects unexpected positional arguments with exit 2), while
`panel` (since v1.1) exits 2 with its usage line on any mode it does not know.

`starlinkd read-events` (v7) — strictly read-only, non-blocking, bounded
reader for `events.jsonl`, retained for older clients. Prints the raw file contents
to stdout and exits 0 (empty stdout when the state dir or `events.jsonl` is
absent); exits 2 on unexpected arguments and exits 1 with empty stdout on
untrusted/non-regular/oversize paths (see "Security hardening — State
directory").

## State directory

The daemon resolves its state dir as `STARLINKD_STATE_DIR` when set, else
`$XDG_STATE_HOME/starlinkd`, else `~/.local/state/starlinkd` when
`XDG_STATE_HOME` is unset. `STARLINKD_STATE_DIR=<absolute path>` overrides
the state directory for the daemon and CLI commands. Empty means unset, and a
relative value is rejected rather than falling back to the real state
directory (the daemon and `set host` exit 1 with the reason; the one-shot
controls then skip config.json). An existing directory keeps its mode — the
override never chmods it — and the state files inside are still written
0600. The QML consumers see only the shell's
environment, so at every daemon start — never for `-once` or the CLI
subcommands — the daemon publishes the directory it resolved, this one
included, as the symlink `$XDG_RUNTIME_DIR/starlinkd` → that directory's
absolute path. The link is created under a temp name beside it and renamed
over the previous one, so consumers never see it missing or half-made. An
unset `XDG_RUNTIME_DIR` publishes nothing and is not an error; neither does
a runtime dir that is not this user's alone — missing, not owned by the
daemon's uid, or writable by group/others (publishing there would let another
account aim the consumers at a state dir of their choosing). That skip is
logged only in verbose mode, and the consumers fall back. A non-symlink
occupant of that path (a real directory or file) is never removed or
replaced: the daemon reports it and keeps running.

Consumers use two candidates — the published symlink and the mirror
(`$XDG_STATE_HOME/starlinkd`, else `~/.local/state/starlinkd`).
The widget starts on the symlink's directory when that holds
a status.json, else on the mirror; every tick it reads the source in use,
and only when that status is missing or stale does it read the other once and
move there if that one is fresh (with neither fresh it stays where it is).
So a user service configured with a different state directory — a
`STARLINKD_STATE_DIR` in the unit's environment, or an
`Environment=XDG_STATE_HOME=…` override on the unit — still feeds the widget
and panel. The widget hands the state dir it reads to its own CLI calls as
`STARLINKD_STATE_DIR`.

## Panel control socket

`starlinkd panel open|close|alive` — one line (`open\n` / `close\n` / `alive\n`)
over a Unix socket at `$XDG_RUNTIME_DIR/starlinkd.sock` (0600, tmpfs; falls
back to the state dir). The dashboard QML sends `open` on show (immediate
refresh + a 90 s fast-poll lease with a 60 s heartbeat) and `close` on hide
to end the lease. The widget settings also send `set host <target>` through
the same socket; the listener validates the target and the tick loop applies
it (connection swap + config persist). The daemon never blocks on it; failure to connect just means
idle cadence. The lease covers a crashed shell: 90 s without a heartbeat and
the daemon drops back to idle by itself — no permanent fast polling. A 30 s
probe burst also runs once on the first failure after a good tick and on a
default-route change — one-shot, never while the failure persists. A failure
re-arms that burst at most 20 times in any rolling hour: past that a
good→fail transition does not re-arm until the oldest counted one is an hour
old, so a link that keeps flapping settles on the 10 s idle cadence, which
still sees it recover. Route changes are not counted.

A command counts only when a newline terminates it within 512 bytes,
however many writes it arrives in; anything else — a peer that closes or
stalls first, a line that overflows — is answered `bad` and never acted on.
For `open`, `close`, `alive` and `set host`, `ok` acknowledges queueing
for the tick loop. A full queue returns `busy` and drops the command
(`starlinkd set host` reports that as rejected). `reset-usage GUARD\n`
uses the same socket with a 32-hex-digit guard. The daemon sets a 5 s
deadline after parsing the request. It checks expiry before starting the
write; expiry doesn't cancel a write in progress. The CLI allows 6 s to
read the reply; the panel times out the command after 10 s.
Only `committed\n` confirms reset. `bad`, `busy`, `rejected`, an ordinary
`ok` or a missing response never confirm it.
The listener survives transient accept
failures (a descriptor-limit burst, an aborted client) and stops only with
the process.

`starlinkd panel alive` is the liveness heartbeat (2026-11-23): the bar
widget sends it at load and every 5 minutes regardless of visibility. On the
socket the command is `alive\n`, validated, queued and acknowledged (`ok`)
exactly like `open`/`close`. These commands and `set host …` count as
liveness signals. With
`-idle-exit` (the service unit passes `-idle-exit 15m`) the daemon exits
cleanly, status 0, once no such command has arrived for that long: the wait
never sleeps past the deadline, and a daemon started at boot gets one full
period to hear the first heartbeat — so a disabled or removed plugin takes
its backend down within the period. Two widget-side decisions: the service
is started once at load if nothing answers, never on a later failed
heartbeat — a crash is covered by the unit's `Restart=on-failure`, and
starting on every failed ping would make a deliberately stopped daemon
un-stoppable — and the timeout is a uniform 15 minutes.

## Daemon flags

`starlinkd [-t 192.168.100.1:9200] [-interval 2s] [-idle-interval 10s]
[-idle-hist-interval 60s] [-map-interval 60s] [-idle-exit <duration>] [-once]
[-v] [-geo-url https://ifconfig.co/json]`
- `-interval`: poll cadence while the dashboard is open (default 2 s).
- `-idle-interval`: poll cadence while it is closed (default 10 s).
- `-idle-hist-interval`: background history refresh while closed (default 60 s).
- `-map-interval`: obstruction map refresh on active ticks (default 60 s).
- `-once`: single tick, write files, print status.json to stdout, exit.
  Refuses a state directory already held by a writer.
- `-v`: log transitions + errors to stderr (journald under systemd). A refused
  obstruction map's reason is printed without it (see `hist.json`).
- `-idle-exit <duration>`: exit cleanly (status 0) once no control-socket
  command arrived for this long (default 0 = never; the service unit passes
  `15m`).
- `-geo-url <url>`: egress lookup endpoint (default
  `https://ifconfig.co/json`). Must be an absolute http or https URL with a
  host; anything else exits 2 before anything dials or a state directory is
  created. The service unit never sets it; the demo harness is its only user.

## Security hardening

The rules the daemon enforces, by boundary.

Dish answers (the endpoint is unauthenticated): GetHistory is ingested only
when **all four** ring arrays are exactly ringSize (short or hostile responses
are rejected whole); non-finite (NaN/Inf) samples are skipped and `round()`
neutralizes non-finite floats so no state file can carry them (a marshal
failure keeps the last good file instead of writing an empty object);
cursor deltas are bounded before conversion to array indices. An
obstruction map is accepted only as a coherent bounded grid — 1 ≤ rows,cols
≤ 256, exactly rows·cols delivered cells, every raw cell finite and, once
rounded, in [-1, 1] — its reply is capped at 1 MiB per call, the refresh
clock advances on every attempt, and a refusal is printed with its reason
(without `-v`, once per distinct reason) and
keeps the last accepted map (ObsMap.qml additionally refuses incoherent
grids). Normalize dish outage times and reject invalid or future starts
and durations outside (0, 30 days] before retaining the newest 100 events.
Dish-identity switches are debounced to 2 consecutive identical answers
(first sighting adopts immediately) and the partition set is capped at 64
with least-recently-active eviction.

Strings: the dish's device id / hardware / software strings, the RPC error
text and the egress provider's text fields are the peers' to size, and the
bar re-parses status.json every 2 s even with the panel closed — so each is
clipped, never copied whole. The cap is 64 runes for `dish.id`, `hw` and `sw`
(real values: 26, 17, 18); 200 for the RPC error, the whole "code: message",
in `error` and in the control subcommands' stderr, which the panel displays;
and for the egress fields `geo.city`/`region`/`org` 128, `geo.country` 16,
`geo.asn` 32 — counted after dropping control and format characters
(Unicode Cc, Cf: bidi overrides, zero-width marks) and invalid UTF-8, never
splitting a rune. Clipping truncates, it does not reject: the surrounding
answer stands. The one exception is the egress address, which is validated
instead and never clipped ("Egress lookup"). The clipped id is the only id
the daemon ever uses — the identity comparison, `dish.id`, config.json
`lastDish` (written and read),
events.jsonl `dish_switch`, the partition key and the notification text all
derive from one conversion — so two ids that differ only past the cap are
one dish.

Egress lookup: the endpoint must be an absolute http or https URL with a
host (`-geo-url`, validated before anything else runs); the lookup dials
IPv4 only, reads at most 1 MiB of body, follows no redirect, and publishes
an address only when the answer's `ip` parses as IPv4 — anything else is a
failed lookup; the last good result is kept for 15 minutes at most. A
failure delays retries for 5 min unless the default route changes.

Notifications: every notification draws from one bucket — 5 tokens, one back
per 10 s — whatever fired it, and a dropped one still records its event;
`notify-send` is resolved once at start to a trusted absolute path and never
from PATH at notification time ("Notifications").

Control socket: a command counts only when a newline terminates it within
512 bytes. Queue acknowledgement isn't reset confirmation. The listener
keeps accepting after transient failures; under `-idle-exit` the
daemon exits cleanly once no command has arrived for the period ("Panel
control socket").

Cadence: a good→fail transition re-arms the failure probe at most 20 times
in any rolling hour ("Panel control socket").

State directory: a state file is written through a uniquely named temp file
in its own directory, so nothing planted at a predictable name is opened or
followed; events.jsonl is opened O_NOFOLLOW and chmodded through that
descriptor — a symlink there is refused, never followed; `starlinkd read-events`
reads events.jsonl strictly read-only without creating or chmodding directories
or files (opening the state dir `O_RDONLY|O_DIRECTORY|O_NOFOLLOW|O_CLOEXEC`,
with a narrow exception for a verified UID-owned, non-group/other-writable
`$XDG_RUNTIME_DIR/starlinkd` link, and `openat` on `events.jsonl` with
`O_RDONLY|O_NOFOLLOW|O_NONBLOCK|O_CLOEXEC`, requiring `S_ISREG`, matching UID,
and `<= 600000` bytes in a bounded read loop);
the daemon's capped reads require regular files and refuse final symlinks:
config.json 4 KiB, daily.json 16 KiB, outages.json 64 KiB, day-*.json
256 KiB. The widget separately limits text before parsing (UTF-16 code
units): status 65,536, history 786,432, day 262,144, config 4,096.
The `dishes/` root and partition must be user-owned directories, not
symlinks. Both are 0700 when created, adopted or
switched to, state files are 0600 and the default state root 0700 (a
`STARLINKD_STATE_DIR` directory keeps its mode), and no other
historical file or directory mode is rewritten. The state dir is published
as `$XDG_RUNTIME_DIR/starlinkd` only into a runtime dir that exists, is
owned by the daemon's uid and is not writable by group/others.

The systemd user unit sets NoNewPrivileges, ProtectSystem=full, PrivateTmp,
RestrictAddressFamilies, MemoryMax, UMask=0077, ProtectKernelTunables,
ProtectKernelModules, ProtectClock, ProtectHostname, RestrictNamespaces,
RestrictRealtime, RestrictSUIDSGID, LockPersonality, an empty
CapabilityBoundingSet, PrivateDevices and SystemCallArchitectures=native —
accident containment for this process, not a boundary against other code
running as the same user.

## Field mapping ground truth (from testdata)

- Interpret `current` (uint64) as the **exclusive cumulative count** of
  history slots written. At zero there is no newest slot. At 3293 the
  newest is `(3293 - 1) % 900 = 592`, consistent with both rates in the
  paired capture. For continuous history read sequence numbers in
  `[max(previous, current - 900, 0), current)`; apply modulo 900 only
  for array access. Startup has at most `min(current, 900)` populated
  slots. Boot count changes, uptime regression or a backwards counter
  break continuity; don't treat them as ordinary array wrap.
- `popPingDropRate` is a fraction in [0, 1]. Full loss means null latency,
  but valid throughput still counts. Zero latency with loss below 1 marks
  an invalid slot.
- `downlinkThroughputBps`/`uplinkThroughputBps` → ÷1e6 for Mbps.
- `powerIn` watts → `powerW`. Always emit the history array; use nulls
  when no positive reading is available and omit `live.powerW`.
- `outages[].startTimestampNs`: interpret plausible GPS or Unix nanosecond
  timestamps against the relevant time window and normalize once to Unix
  seconds. Convert `durationNs` to seconds. Keep subsecond precision when
  intersecting and combining intervals; clients don't convert epochs again.
- `obstructionStats`: fractionObstructed, timeObstructed (s), validS, patchesValid.
- `alerts` (DishAlerts): ~19 named booleans; emit every TRUE field.
  id = snake_case of proto name, label = Title Case.
- softwareUpdateState ∈ IDLE | FETCHING | PRE_CHECK | WRITING | POST_CHECK |
  REBOOT_REQUIRED | DISABLED | FAULTED (proto enum, "SOFTWARE_UPDATE_STATE_"
  prefix trimmed);
  progressPct from softwareUpdateProgress (0..1 fraction; multiply by 100
  for display).
- gpsStats: gpsValid, gpsSats.
- status real JSON uses camelCase grpcurl names; Go struct fields are canonical.

## Firmware note (2026.09.24.mr87636.5, observed 2026-10-19)

After the dish updated, the history ring alternates real samples with zeroed
phantoms (dropRate 0, latency 0 — impossible for a real ping). Missing,
invalid and phantom slots leave gaps. They supply neither usage bytes nor
coverage; don't carry a previous measurement forward.
