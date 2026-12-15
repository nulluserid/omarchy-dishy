.pragma library

// Pure parsing and formatting helpers for the starlinkd status/hist files
// (backend/CONTRACT.md). Everything degrades to placeholders, never throws.

// Fallback status colors (used only if a caller has no surface context);
// live UI derives contrast-adaptive colors via adaptiveStatusColor() below.
var OK_HEX = "#8fbc8f"
var WARN_HEX = "#e0b850"

function srgbLinear(c) {
  var v = Math.max(0, Math.min(1, num(c, 0)))
  return v <= 0.03928 ? v / 12.92 : Math.pow((v + 0.055) / 1.055, 2.4)
}

function relLuminance(r, g, b) {
  return 0.2126 * srgbLinear(r) + 0.7152 * srgbLinear(g) + 0.0722 * srgbLinear(b)
}

function contrastRatio(l1, l2) {
  var hi = Math.max(l1, l2)
  var lo = Math.min(l1, l2)
  return (hi + 0.05) / (lo + 0.05)
}

function isLightRgb(r, g, b) {
  return relLuminance(r, g, b) > 0.18
}

function hslToRgb(hDeg, s, l) {
  var h = (((hDeg % 360) + 360) % 360) / 360
  var q = l < 0.5 ? l * (1 + s) : l + s - l * s
  var p = 2 * l - q
  function hue2rgb(t) {
    if (t < 0) t += 1
    if (t > 1) t -= 1
    if (t < 1 / 6) return p + (q - p) * 6 * t
    if (t < 1 / 2) return q
    if (t < 2 / 3) return p + (q - p) * (2 / 3 - t) * 6
    return p
  }
  return [hue2rgb(h + 1 / 3), hue2rgb(h), hue2rgb(h - 1 / 3)]
}

function rgbHex(r, g, b) {
  function ch(x) {
    var v = Math.max(0, Math.min(255, Math.round(x * 255)))
    return (v < 16 ? "0" : "") + v.toString(16)
  }
  return "#" + ch(r) + ch(g) + ch(b)
}

// Contrast-adaptive semantic status color ("ok" green or "warn" amber) derived
// against the active surface background RGB and harmonized with the theme
// accent's saturation. Guarantees >= 4.6:1 WCAG AA contrast on both dark and
// light Omarchy themes.
function adaptiveStatusColor(kind, bgR, bgG, bgB, accentSat) {
  var bgL = relLuminance(bgR, bgG, bgB)
  var light = bgL > 0.18
  var aSat = Math.max(0, Math.min(1, num(accentSat, 0.5)))

  var hue, baseSat, minSat, maxSat, startL
  if (kind === "ok") {
    hue = light ? 130 : 124
    baseSat = light ? 0.58 : 0.36
    minSat = light ? 0.45 : 0.28
    maxSat = light ? 0.72 : 0.55
    startL = light ? 0.34 : 0.65
  } else {
    // Shift amber warmer on light surfaces so darker values stay rich ochre
    // instead of turning olive-yellow.
    hue = light ? 32 : 41
    baseSat = light ? 0.84 : 0.68
    minSat = light ? 0.74 : 0.52
    maxSat = light ? 0.94 : 0.80
    startL = light ? 0.34 : 0.60
  }
  var sat = Math.max(minSat, Math.min(maxSat, baseSat * 0.7 + aSat * 0.3))
  var target = 4.6

  var rgb = hslToRgb(hue, sat, startL)
  if (contrastRatio(relLuminance(rgb[0], rgb[1], rgb[2]), bgL) >= target) {
    return rgbHex(rgb[0], rgb[1], rgb[2])
  }

  var lo = light ? 0.10 : startL
  var hi = light ? startL : 0.92
  for (var step = 0; step < 14; step++) {
    var mid = (lo + hi) * 0.5
    var c = hslToRgb(hue, sat, mid)
    var ok = contrastRatio(relLuminance(c[0], c[1], c[2]), bgL) >= target
    if (light) {
      if (ok) lo = mid; else hi = mid
    } else {
      if (ok) hi = mid; else lo = mid
    }
  }
  var bestL = light ? lo : hi
  var out = hslToRgb(hue, sat, bestL)
  return rgbHex(out[0], out[1], out[2])
}

// Ceilings, in chars, for the state files the shell parses on the GUI
// thread: each is the daemon's contract size with generous headroom
// (backend/CONTRACT.md). They sit above the conforming maximum of each
// file — refusing one the daemon may legally write would blank the
// dashboard, not bound it. A file past its ceiling is not one our daemon
// wrote — parseBounded refuses it before JSON.parse. Defense in depth
// behind the daemon, which caps what it writes from the unauthenticated
// dish endpoint.
var MAX_STATUS_CHARS = 65536   // status.json, ~1.5KB, parsed on every tick
var MAX_HIST_CHARS = 786432    // hist.json, ~60KB on a real dish, ≈ 506KB at the conforming max
var MAX_DAY_CHARS = 262144     // day-YYYYMMDD.json, 1440 minute records ≈ 110KB
var MAX_CONFIG_CHARS = 4096    // config.json, a target and a dish id

// The obstruction map's bound (hist.json `map`): at most MAX_MAP_DIM x
// MAX_MAP_DIM cells, which is what keeps hist.json under MAX_HIST_CHARS.
// Consumers refuse to draw anything beyond it.
var MAX_MAP_DIM = 256

// Alerts from status.json the shell will ever look at. The daemon emits at
// most 19 (one per dish alert flag); the cap keeps every loop over them —
// tooltip, bar level, the panel's chips — from scaling with file content.
var MAX_ALERTS = 64

// Alert labels the panel's row and the bar tooltip name before the rest fold
// into one "+N more".
var MAX_ROW_LABELS = 3

// The satellite glyph the bar widget and the panel's header share.
var GLYPH = "\udb82\udd09"  // nf-md-satellite_uplink (U+F0909)

function parse(text) {
  try {
    var d = JSON.parse(String(text))
    return d && typeof d === "object" && !Array.isArray(d) ? d : null
  } catch (e) {
    return null
  }
}

// parse() for a daemon-written file, refused as unreadable (null) when the
// text runs past maxChars — one of the MAX_*_CHARS ceilings. The length
// check runs before JSON.parse: the shell reads these files on the GUI
// thread (status.json on every tick), so a file the daemon could not have
// written is never parsed there.
function parseBounded(text, maxChars) {
  return String(text).length > maxChars ? null : parse(text)
}

function num(v, fallback) {
  // Number(null)/Number("") are 0 in JS — guard before coercion so nulls
  // stay null (graphs rely on that for gap preservation).
  if (v === null || v === undefined || v === "") return fallback === undefined ? null : fallback
  var n = Number(v)
  return isFinite(n) ? n : (fallback === undefined ? null : fallback)
}

function isStale(status, nowS) {
  return !nonnegative(nowS) || !status || !Number.isSafeInteger(status.ts) || status.ts <= 0
    || status.ts > nowS || nowS - status.ts > 30
}

function nonnegative(n) {
  return typeof n === "number" && isFinite(n) && n >= 0
}

function token(s) {
  return typeof s === "string" && /^[a-fA-F0-9]{1,128}$/.test(s)
}

function optionalText(s) {
  return s == null || (typeof s === "string" && s.length <= 512 && !/[\r\n]/.test(s))
}

// History and usage advance one second per sequence number. The daemon
// allows one RPC's jitter relative to the tick that started the request.
function validCursor(ts, tick) {
  return Number.isSafeInteger(ts) && ts >= 0 && ts <= tick + 3
}

// A failed poll can still describe this watch's saved counters and history,
// but cannot establish live readings. A pending identity establishes neither.
function snapshot(s, nowS) {
  if (isStale(s, nowS) || s.pending !== false || !token(s.watchId)
      || typeof s.ok !== "boolean" || typeof s.state !== "string" || !s.state || !optionalText(s.state)
      || !optionalText(s.stateDetail) || !s.dish || typeof s.dish.id !== "string"
      || !optionalText(s.dish.id) || !s.dish.id.trim() || !optionalText(s.dish.hw) || !optionalText(s.dish.sw)
      || s.dish.dir !== dishDirName(s.dish.id)
      || !Number.isSafeInteger(s.histRevision) || s.histRevision < 0
      || !validCursor(s.sampleTs, s.ts)) return null
  if (s.geo && !["ip", "org", "asn", "city", "region", "country"].every(
      function(k) { return optionalText(s.geo[k]) })) return null
  if (alertList(s).some(function(a) { return !a || !optionalText(a.id) || !optionalText(a.label) })) return null
  return s
}

function liveValues(s) {
  if (!s || !s.ok || !s.live) return {}
  var l = s.live
  return {
    latencyMs: nonnegative(l.latencyMs) && l.latencyMs > 0 ? l.latencyMs : null,
    downMbps: nonnegative(l.downMbps) ? l.downMbps : null,
    upMbps: nonnegative(l.upMbps) ? l.upMbps : null,
    powerW: nonnegative(l.powerW) && l.powerW > 0 ? l.powerW : null,
    typicalDownMbps: nonnegative(l.typicalDownMbps) ? l.typicalDownMbps : null
  }
}

// The live power reading in watts, or null: the one rule the bar tooltip
// and the panel's Power card both print by, so they cannot drift. It reads
// status alone, never the chart's revision match — the bar reads status.json
// on its own timer, so the chart routinely trails by a revision, and watts
// already in a valid snapshot must not blank until it catches up. A
// validated snapshot counts only while its poll succeeded, its watts are a
// positive finite number (an unmetered dish has none: v1.8.0 omits
// live.powerW and a v1.7.0 daemon wrote 0) and its sample is known and
// within the 30 s a snapshot may age (isStale). Anything else is null, which
// prints as a dash — never 0, never an earlier reading.
function livePowerW(s, nowS) {
  if (!s || !s.ok || !(s.sampleTs > 0) || !nonnegative(nowS) || nowS - s.sampleTs > 30) return null
  return num(liveValues(s).powerW)
}

function localDate(ts) {
  var d = new Date(ts * 1000)
  function pad(x) { return (x < 10 ? "0" : "") + x }
  return d.getFullYear() + "-" + pad(d.getMonth() + 1) + "-" + pad(d.getDate())
}

function midnight(ts) {
  var d = new Date(ts * 1000)
  return new Date(d.getFullYear(), d.getMonth(), d.getDate()).getTime() / 1000
}

function usageFor(s, nowS) {
  var u = s && s.usage
  if (!u || u.valid !== true || u.date !== localDate(nowS) || u.date !== localDate(s.ts)
      || !Number.isSafeInteger(u.since) || u.since <= 0 || u.since > s.ts
      || (u.through !== undefined && !validCursor(u.through, s.ts))
      || !Number.isSafeInteger(u.observedS) || u.observedS < 0
      || !Number.isSafeInteger(u.allTimeObservedS) || u.allTimeObservedS < u.observedS
      || !nonnegative(u.downGB) || !nonnegative(u.upGB)
      || !nonnegative(u.allTimeDownGB) || !nonnegative(u.allTimeUpGB)
      || u.allTimeDownGB < u.downGB || u.allTimeUpGB < u.upGB) return null
  // A local midnight sample can occupy the first slot of the new day.
  var limit = u.through || s.ts
  if (u.observedS > Math.max(0, limit - midnight(s.ts) + 1)
      || u.allTimeObservedS > Math.max(0, limit - u.since + 1)) return null
  return u
}

function usageText(u, all) {
  if (!u || !(all ? u.allTimeObservedS : u.observedS)) return "—"
  return "↓ " + fmtGB(all ? u.allTimeDownGB : u.downGB)
    + " ↑ " + fmtGB(all ? u.allTimeUpGB : u.upGB)
}

function sampleLabel(ts, nowS) {
  return ts > 0 ? "Sample " + agoText(ts, nowS) : "No history sample"
}

// Only the tail still in the dish's ring can arrive on the next poll.
// Missing through uses the original v8 status-time estimate; explicit
// zero means the cursor itself is unknown.
function coverage(s, u, all) {
  if (!s || !u) return null
  var start = all ? u.since : midnight(s.ts)
  var through = u.through === undefined ? s.ts : Math.min(s.ts, u.through)
  var elapsed = Math.max(0, s.ts - start)
  var measured = Math.min(elapsed, all ? u.allTimeObservedS : u.observedS)
  // Today can begin before first activation. Reserve measured seconds
  // first, including a sample at midnight, before budgeting pending time.
  var countedFrom = Math.max(start, u.since)
  var frozen = Number.isSafeInteger(u.frozenAt) && u.frozenAt <= s.ts ? u.frozenAt : 0
  var pendingFrom = Math.max(countedFrom + measured, through, frozen, s.ts - 900)
  var pending = Math.max(0, s.ts - pendingFrom)
  return {
    start: start, through: through, measured: measured,
    unknown: through ? elapsed - measured - pending : null,
    pending: through ? pending : null
  }
}

function coverageLabel(s, u, all) {
  var c = coverage(s, u, all)
  if (!c) return ""
  if (!c.through) return " · unknown"
  if (c.unknown) return " · partial"
  return c.pending ? " · pending" : ""
}

function coverageTip(s, u, all) {
  var c = coverage(s, u, all)
  if (!c) return "Usage unavailable"
  var sample = Math.min(s.ts, s.sampleTs)
  return usageText(u, all) + " · " + localDate(c.start) + " " + fmtClock(c.start, true) + " onward"
    + "\nEstimated from one-second samples for all devices on this dish. Not a billing total."
    + "\nMeasured: " + humanDur(c.measured)
    + (c.through ? " · unknown: " + humanDur(c.unknown) + " · pending: " + humanDur(c.pending)
      : " · gaps and pending time unknown")
    + "\nUsage through: " + (c.through ? localDate(c.through) + " " + fmtClock(c.through, true) : "unknown")
    + "\nLatest sample: " + (sample ? localDate(sample) + " " + fmtClock(sample, true) : "unknown")
}

function observedPct(pct, seconds) {
  return nonnegative(seconds) && seconds > 0 && nonnegative(pct) && pct <= 100 ? fmtPct(pct, 1) : "—"
}

// Also safe for shell-owned labels whose text format we don't control.
function plain(text) {
  return String(text).replace(/</g, "‹").replace(/>/g, "›")
}

// True only on a positive off-network marker from the daemon (CONTRACT.md
// "link"). Missing link block (older daemon) or old data: never hide — the
// stale styling already covers interrupted daemons.
function isOffNetwork(status) {
  var link = status ? status.link : null
  return !!link && link.onStarlink === false
}

// status.alerts, capped at its first MAX_ALERTS entries. Not an array reads
// as none.
function alertList(status) {
  var alerts = status ? status.alerts : null
  if (!Array.isArray(alerts)) return []
  return alerts.length > MAX_ALERTS ? alerts.slice(0, MAX_ALERTS) : alerts
}

// Every alert the dish currently reports, as labels — in the daemon's order,
// its most severe first. The panel's row and the tooltip name the leading
// ones (fitChips, summary) and count the rest.
function allAlertLabels(status) {
  var out = []
  var alerts = alertList(status)
  for (var i = 0; i < alerts.length; i++) {
    var a = alerts[i] || {}
    var id = String(a.id || "")
    out.push(a.label ? String(a.label) : titleCase(id))
  }
  return out
}

// Alerts that deserve attention. is_heating (snow melt) and is_power_save_idle
// (scheduled idle) are normal operation — they show in tooltip/panel but must
// not turn the bar amber.
function actionAlertLabels(status) {
  var out = []
  var alerts = alertList(status)
  for (var i = 0; i < alerts.length; i++) {
    var a = alerts[i] || {}
    var id = String(a.id || "")
    if (id === "is_heating" || id === "is_power_save_idle") continue
    out.push(a.label ? String(a.label) : titleCase(id))
  }
  return out
}

// The panel's alert row as one line that never wraps: the first alert labels,
// "+N more" for the rest, then the update notice, taking alert labels only
// while everything fits in width. measure(text) gives a label's width in the
// chip's font, gap the space between chips and pad the space on each side of
// a label. At most MAX_ROW_LABELS labels are named however wide the row, and
// an alert never pushes the notice out. Returns the chip texts in display
// order — nothing when there is nothing to show. A notice too long for the
// row is returned anyway: the caller's elide is the last resort.
function fitChips(labels, updateText, measure, width, gap, pad) {
  var list = Array.isArray(labels) ? labels : []
  var n = list.length
  var notice = updateText ? [String(updateText)] : []
  var take = Math.min(n, MAX_ROW_LABELS)
  for (;;) {
    var chips = list.slice(0, take)
    if (n > take) chips.push("+" + (n - take) + " more")
    chips = chips.concat(notice)
    var w = gap * Math.max(0, chips.length - 1)
    for (var i = 0; i < chips.length; i++) w += measure(chips[i]) + pad * 2
    if (w <= width || take === 0) return chips
    take -= 1
  }
}

// The one notice a software update or a disablement state raises, worded the
// same on the panel's alert row and in the bar tooltip.
function updateNotice(status) {
  if (!status) return ""
  var u = status.update || {}
  if (u.state === "REBOOT_REQUIRED") return "Update — reboot required"
  if ((u.state === "FETCHING" || u.state === "WRITING") && nonnegative(u.progressPct))
    return "Update — " + fmtPct(u.progressPct * 100, 0)
  if (u.state === "FAULTED") return "Update — faulted"
  var det = String(status.stateDetail || "")
  if (det !== "" && det !== "SOFTWARE_UPDATE_REBOOT_PENDING")
    return titleCase(det)
  return ""
}

// good = ONLINE with no attention-worthy alert, warn = SEARCHING/BOOTING or
// any action-worthy dish alert or reboot-required/disablement detail, bad =
// NO_SIGNAL/THERMAL/OFFLINE, none = NO_DATA.
function level(status) {
  if (!status) return "none"
  var st = String(status.state || "")
  var det = String(status.stateDetail || "")
  if (st === "ONLINE") {
    if (actionAlertLabels(status).length > 0) return "warn"
    if (det !== "") return "warn" // reboot-required or a disablement code
    return "good"
  }
  if (st === "SEARCHING" || st === "BOOTING") return "warn"
  if (st === "NO_SIGNAL" || st === "THERMAL_SHUTDOWN" || st === "OFFLINE") return "bad"
  return "none"
}

function titleCase(snake) {
  var s = String(snake || "").toLowerCase().replace(/_/g, " ").trim()
  return s.replace(/(^|\s)(\w)/g, function(m, p1, p2) { return p1 + p2.toUpperCase() })
}

// Format a dish or daemon outage cause: "NO_DOWNLINK" -> "No Downlink",
// "OFFLINE (left network)" -> "Offline (left network)".
function formatOutageCause(raw) {
  var s = String(raw || "").trim()
  if (!s) return "Unknown"
  if (s.length > 128) s = s.substring(0, 128)
  var idx = s.indexOf(" (")
  if (idx >= 0) {
    return titleCase(s.substring(0, idx)) + " (" + s.substring(idx + 2).toLowerCase()
  }
  return titleCase(s)
}

function humanDur(s) {
  s = Math.max(0, Math.round(num(s, 0)))
  if (s < 90) return s + "s"
  if (s < 5400) return Math.floor(s / 60) + "m " + (s % 60) + "s"
  if (s < 172800) return Math.floor(s / 3600) + "h " + (Math.floor(s / 60) % 60) + "m"
  return Math.floor(s / 86400) + "d " + (Math.floor(s / 3600) % 24) + "h"
}

function agoText(startS, nowS) {
  return humanDur(num(nowS, Date.now() / 1000) - num(startS, 0)) + " ago"
}

function fmtMs(v) {
  var n = num(v)
  return n === null ? "—" : Math.round(n) + " ms"
}

// A throughput in Mbps as the panel prints it, without its unit: no
// decimals from 100 up, one below.
function mbpsText(n) {
  return n >= 100 ? n.toFixed(0) : n.toFixed(1)
}

function fmtMbps(v) {
  var n = num(v)
  return n === null ? "—" : mbpsText(n) + " Mbps"
}

function fmtW(v) {
  var n = num(v)
  return n === null ? "—" : n.toFixed(1) + " W"
}

function fmtGB(v) {
  var n = num(v)
  if (n === null) return "—"
  return (n >= 100 ? n.toFixed(0) : n.toFixed(1)) + " GB"
}

function fmtPct(v, decimals) {
  var n = num(v)
  return n === null ? "—" : n.toFixed(decimals === undefined ? 1 : decimals) + "%"
}

// The panel header's status line as segments, in order: state, uptime,
// satellite count, interface speed. A segment the dish gave no reading for
// is left out together with its separator. The daemon publishes proto3
// defaults for whatever the dish did not report — an uptime of 0, which its
// own BOOTING test reads the same way; an interface speed of 0; and on
// firmware 2026.11.09 no GPS fields at all, only `valid: false, sats: 0` —
// and those would otherwise print as a permanent "0s" or dash. Join with the
// separator of your choice; [] when there is no status.
function headerSegments(status) {
  var out = []
  if (!status) return out
  if (!status.ok) return ["Unreachable"]
  var st = titleCase(status.state)
  if (st) out.push(st)
  var dish = status.dish
  var up = dish && nonnegative(dish.uptimeS) ? dish.uptimeS : null
  if (up !== null && up > 0) out.push("up " + humanDur(up))
  var gps = status.gps
  var sats = gps && gps.valid && nonnegative(gps.sats) ? gps.sats : null
  if (sats !== null && sats > 0) out.push("GPS " + sats + " sats")
  var eth = dish && nonnegative(dish.ethMbps) ? dish.ethMbps : null
  if (eth !== null && eth > 0) out.push("eth " + fmtMbps(eth))
  return out
}

// Maximum of the non-null entries (null when there is no data).
function peak(values) {
  if (!Array.isArray(values)) return null
  var max = null
  for (var i = 0; i < values.length; i++) {
    var v = num(values[i])
    if (v !== null && (max === null || v > max)) max = v
  }
  return max
}

// Average per pixel bucket of a series (newest last), null buckets preserved
// as gaps so dropped pings keep breaking the line.
function decimate(values, buckets) {
  buckets = Math.max(1, Math.floor(num(buckets, 1)))
  if (!values || values.length <= buckets) return values || []
  var out = []
  var size = values.length / buckets
  for (var b = 0; b < buckets; b++) {
    var start = Math.floor(b * size)
    var end = Math.min(values.length, Math.floor((b + 1) * size))
    var sum = 0, count = 0
    for (var i = start; i < end; i++) {
      var n = num(values[i])
      if (n !== null) { sum += n; count++ }
    }
    out.push(count ? sum / count : null)
  }
  return out
}

// Min/avg/max per fixed wall-clock bucket (e.g. 8 s aligned to endTs), newest
// last, null buckets preserved as gaps. Every completed bucket holds the exact
// same clock seconds forever so envelopes and traces never jump or morph as
// the 900-sample ring shifts.
function clockBucketStats(values, endTs, intervalS, bucketS) {
  if (!Array.isArray(values) || !values.length) return []
  var stepS = num(intervalS, 1)
  if (stepS === null || stepS <= 0) stepS = 1
  var winS = Math.max(stepS, Math.floor(num(bucketS, 8)))
  var n = values.length
  var end = num(endTs)
  if (end === null) end = (n - 1) * stepS
  var count = Math.max(1, Math.min(512, Math.floor((n * stepS) / winS)))
  var lastBucket = Math.floor(end / winS)
  var firstBucket = lastBucket - count + 1
  var acc = []
  for (var k = 0; k < count; k++) acc.push(null)
  for (var i = 0; i < n; i++) {
    var ts = end - (n - 1 - i) * stepS
    var b = Math.floor(ts / winS) - firstBucket
    if (b < 0 || b >= count) continue
    var v = num(values[i])
    if (v === null) continue
    var cell = acc[b]
    if (!cell) acc[b] = { sum: v, min: v, max: v, count: 1 }
    else {
      cell.sum += v
      if (v < cell.min) cell.min = v
      if (v > cell.max) cell.max = v
      cell.count++
    }
  }
  var out = []
  for (var j = 0; j < count; j++) {
    var c = acc[j]
    out.push(c ? { min: c.min, avg: c.sum / c.count, max: c.max, count: c.count } : null)
  }
  return out
}

// Extract the avg value from each bucketStats entry, preserving null gaps.
function bucketAvgs(buckets) {
  if (!Array.isArray(buckets)) return []
  var out = []
  for (var i = 0; i < buckets.length; i++) {
    var b = buckets[i]
    out.push(b && b.avg !== null && b.avg !== undefined ? b.avg : null)
  }
  return out
}

// Format local wall clock time for strip hover tooltips ("HH:mm" or "HH:mm:ss").
function fmtClock(tsS, withSeconds) {
  var t = num(tsS)
  if (t === null) return ""
  var d = new Date(t * 1000)
  function pad2(x) { return (x < 10 ? "0" : "") + x }
  var base = pad2(d.getHours()) + ":" + pad2(d.getMinutes())
  return withSeconds ? base + ":" + pad2(d.getSeconds()) : base
}

// Like the plot, anchor the strip at the last actual history sample.
function clockLatencyHeat(latSeries, dropSeries, outages, endTs, intervalS, bucketS) {
  var n = Array.isArray(latSeries) ? latSeries.length : 0
  if (!n) return []
  var stepS = num(intervalS, 1)
  if (stepS === null || stepS <= 0) stepS = 1
  var winS = Math.max(stepS, Math.floor(num(bucketS, 8)))
  var end = num(endTs)
  if (end === null) end = (n - 1) * stepS
  var count = Math.max(1, Math.min(512, Math.floor((n * stepS) / winS)))
  var lastBucket = Math.floor(end / winS)
  var firstBucket = lastBucket - count + 1
  var drops = Array.isArray(dropSeries) && dropSeries.length === n ? dropSeries : null

  // Compute window mean and standard deviation over answered pings so
  // anomaly thresholds adapt to each dish/link instead of hardcoded ms.
  var allSum = 0, allN = 0
  for (var s = 0; s < n; s++) {
    var sv = num(latSeries[s])
    if (sv !== null) { allSum += sv; allN++ }
  }
  var mean = allN ? allSum / allN : null
  var sigma = 1
  if (mean !== null) {
    var sqSum = 0
    for (var q = 0; q < n; q++) {
      var qv = num(latSeries[q])
      if (qv !== null) {
        var d = qv - mean
        sqSum += d * d
      }
    }
    var stdDev = Math.sqrt(sqSum / allN)
    // Floor prevents tiny quantization noise on flat links from flagging >2σ.
    sigma = Math.max(stdDev, Math.max(1.5, mean * 0.05))
  }

  var acc = []
  for (var k = 0; k < count; k++) acc.push(null)

  for (var i = 0; i < n; i++) {
    var ts = end - (n - 1 - i) * stepS
    var b = Math.floor(ts / winS) - firstBucket
    if (b < 0 || b >= count) continue
    var lat = num(latSeries[i])
    var dr = drops ? num(drops[i]) : null
    if (lat === null && dr === null) continue
    var cell = acc[b]
    if (!cell) cell = acc[b] = { latSum: 0, latN: 0, latMax: null, dropSum: 0, dropN: 0, outage: false, cause: "", outageDurS: 0 }
    if (lat !== null) {
      cell.latSum += lat
      cell.latN++
      if (cell.latMax === null || lat > cell.latMax) cell.latMax = lat
    }
    if (dr !== null) {
      cell.dropSum += dr
      cell.dropN++
    }
  }

  if (Array.isArray(outages)) {
    var winStart = firstBucket * winS
    var winEnd = end + stepS
    for (var oi = 0; oi < outages.length && oi < 24; oi++) {
      var o = outages[oi]
      var oStart = o.start, oEnd = o.end
      if (oEnd <= winStart || oStart >= winEnd) continue
      var b0 = Math.max(0, Math.floor(oStart / winS) - firstBucket)
      var b1 = Math.min(count - 1, Math.ceil(oEnd / winS) - 1 - firstBucket)
      for (var ob = b0; ob <= b1; ob++) {
        if (!acc[ob]) acc[ob] = { latN: 0, latMax: null, dropN: 0 }
        var hit = acc[ob]
        if (hit.outage || (hit.cause && o.local)) continue
        hit.outage = !o.local
        hit.cause = o.label
        hit.outageDurS = o.durS
      }
    }
  }

  var out = []
  for (var j = 0; j < count; j++) {
    var bStartTs = (firstBucket + j) * winS
    var bEndTs = Math.min(end + stepS, bStartTs + winS)
    var c = acc[j]
    if (!c) {
      out.push({ startTs: bStartTs, endTs: bEndTs, avg: null, max: null, z: null, drop: 0, outage: false, cause: "", outageDurS: 0 })
      continue
    }
    var dropMean = c.dropN ? c.dropSum / c.dropN : 0
    out.push({
      startTs: bStartTs,
      endTs: bEndTs,
      avg: c.latN ? c.latSum / c.latN : null,
      max: c.latMax,
      z: (c.latMax !== null && mean !== null) ? (c.latMax - mean) / sigma : null,
      drop: dropMean,
      outage: c.outage || dropMean >= 0.5,
      cause: dropMean >= 0.5 && !c.outage ? "" : c.cause,
      outageDurS: c.outageDurS
    })
  }
  return out
}

// Human-readable hover tooltip for one LatencyHeatStrip cell.
function latencyHeatTooltip(c) {
  if (!c) return ""
  var when = fmtClock(c.startTs, true)
  if (c.outage) {
    if (c.cause) return when + " · Outage: " + c.cause + " (" + humanDur(c.outageDurS) + ")"
    return when + " · Heavy drops (" + fmtPct(c.drop * 100, 0) + " loss)"
  }
  if (c.cause) return when + " · " + c.cause + " (" + humanDur(c.outageDurS) + ")"
  if (c.drop > 0) {
    var extra = c.avg !== null ? " · avg " + Math.round(c.avg) + " ms" : ""
    return when + " · Packet drop (" + fmtPct(c.drop * 100, 0) + " loss)" + extra
  }
  if (c.avg === null) return when + " · No data"
  if (c.z !== null && c.z > 2.0) {
    return when + " · Latency spike (+" + c.z.toFixed(1) + "σ) · avg "
      + Math.round(c.avg) + " · max " + Math.round(c.max) + " ms"
  }
  return when + " · Normal · avg " + Math.round(c.avg) + " · max " + Math.round(c.max) + " ms"
}

// Aggregate a sparse series (e.g. 1440 per-minute Last 24h slots) into fixed
// time buckets for a binned bar chart or envelope plot. Each bucket holds
// { min, avg, max, count } over its non-null entries, or null when the entire
// bucket had no active samples. Preserves single-sample bursts.
function bucketSeries(values, buckets) {
  if (!Array.isArray(values) || !values.length) return []
  var count = Math.max(1, Math.min(512, Math.floor(num(buckets, 1))))
  var out = []
  var size = values.length / count
  for (var b = 0; b < count; b++) {
    var start = Math.floor(b * size)
    var end = Math.min(values.length, Math.floor((b + 1) * size))
    var sum = 0, n = 0, min = null, max = null
    for (var i = start; i < end; i++) {
      var v = num(values[i])
      if (v !== null) {
        sum += v
        n++
        if (min === null || v < min) min = v
        if (max === null || v > max) max = v
      }
    }
    out.push(n ? { min: min, avg: sum / n, max: max, count: n } : null)
  }
  return out
}

function matchesHist(h, s) {
  return !!(h && s && s.sampleTs > 0 && s.histRevision > 0 && h.watchId === s.watchId
    && h.histRevision === s.histRevision && h.ts === s.sampleTs)
}

// Only status supplies outages. Never use the history file as an event source.
function validHist(h, s) {
  if (!matchesHist(h, s) || h.intervalS !== 1) return null
  var n = h.n
  if (typeof n !== "number" || !isFinite(n) || Math.floor(n) !== n) return null
  if (n < 1 || n > 900) return null
  var names = ["latencyMs", "downMbps", "upMbps", "powerW", "dropRate"]
  for (var i = 0; i < names.length; i++) {
    var series = h[names[i]]
    if (!Array.isArray(series) || series.length !== n) return null
    for (var j = 0; j < series.length; j++) {
      var v = series[j]
      if (v !== null && (!nonnegative(v) || (names[i] === "dropRate" && v > 1))) return null
    }
  }
  return h
}

// Whether hist.json carries a power reading: its powerW is an array with
// at least one entry that is a finite number above zero. Not every dish
// reports power_in, and on one that does not every sample is 0 — a dish
// answering gRPC never draws 0 W. Since v1.8.0 the daemon publishes that
// ring as nulls and omits live.powerW; this also refuses the zeros a
// v1.7.0 daemon still writes, so the panel leaves its Power section out
// instead of plotting a flat line at 0 W, whatever daemon is running.
function hasPower(hist) {
  var p = hist && Array.isArray(hist.powerW) ? hist.powerW : null
  if (!p) return false
  for (var i = 0; i < p.length; i++) {
    var v = num(p[i])
    if (v !== null && v > 0) return true
  }
  return false
}

// hist.json `map` as ObsMap draws it — {rows, cols, maxThetaDeg, snr} with
// rows/cols integers in 1..MAX_MAP_DIM and snr exactly rows*cols finite
// values in [-1, 1] — or null. maxThetaDeg is the map's own finite number,
// 90 when missing or invalid. Never throws, so no hostile shape reaches the
// Canvas loop.
function validMap(m) {
  if (!m || typeof m !== "object") return null
  var rows = m.rows
  var cols = m.cols
  // Integers only (JSON 123.0 is 123; 123.5, strings and null are not dims).
  if (typeof rows !== "number" || !isFinite(rows) || Math.floor(rows) !== rows) return null
  if (typeof cols !== "number" || !isFinite(cols) || Math.floor(cols) !== cols) return null
  if (rows < 1 || rows > MAX_MAP_DIM || cols < 1 || cols > MAX_MAP_DIM) return null
  var snr = m.snr
  if (!Array.isArray(snr) || snr.length !== rows * cols) return null
  for (var i = 0; i < snr.length; i++) {
    var v = snr[i]
    if (typeof v !== "number" || !isFinite(v) || v < -1 || v > 1) return null
  }
  var theta = m.maxThetaDeg
  if (typeof theta !== "number" || !isFinite(theta)) theta = 90
  return { rows: rows, cols: cols, maxThetaDeg: theta, snr: snr }
}

// True when two validMap() results draw the same picture: both null, or
// equal rows/cols/maxThetaDeg and an element-wise equal snr. Every hist.json
// reload parses a fresh array, so identity cannot answer this.
function sameMap(a, b) {
  if (!a || !b) return !a && !b
  if (a.rows !== b.rows || a.cols !== b.cols || a.maxThetaDeg !== b.maxThetaDeg) return false
  var x = a.snr
  var y = b.snr
  if (!x || !y || x.length !== y.length) return false
  for (var i = 0; i < x.length; i++) {
    if (x[i] !== y[i]) return false
  }
  return true
}

// Minutes in a day file (CONTRACT.md "day-YYYYMMDD.json"): its `minutes`
// has exactly this many entries, indexed by minute-of-day — and so has the
// last-24-hours window the panel plots (rolling24h).
var DAY_MINUTES = 1440

// A day file after parseBounded, or null when its shape is off: a plain
// object whose minutes is an array of exactly DAY_MINUTES entries — each a
// minute without data (null) or an object whose optional ts, downTyp, n and
// drop fields (when present and non-null) are finite numbers — and whose
// date is expectedDate when one is given. The panel names the day it asks
// for, so a file of another day is refused: name and content must agree.
// Only ts, downTyp, n and drop are checked, as they are what the panel reads
// from a day file. The panel walks the file on every 2 s reload, so it must
// scale with the day and never with the file: a tampered one degrades
// exactly like an unreadable one.
function validDay(doc, expectedDate) {
  if (!doc || typeof doc !== "object" || Array.isArray(doc)) return null
  var m = doc.minutes
  if (!Array.isArray(m) || m.length !== DAY_MINUTES) return null
  for (var i = 0; i < m.length; i++) {
    var minute = m[i]
    if (minute === null || minute === undefined) continue
    if (!minute || typeof minute !== "object" || Array.isArray(minute)) return null
    if (minute.ts != null && (!Number.isSafeInteger(minute.ts) || minute.ts < 0)) return null
    var v = minute.downTyp
    if (v != null && !nonnegative(v)) return null
    var n = minute.n
    if (n != null && (!Number.isSafeInteger(n) || n < 0)) return null
    var d = minute.drop
    if (d != null && (!nonnegative(d) || d > 1)) return null
  }
  if (typeof expectedDate === "string" && expectedDate !== "" && doc.date !== expectedDate) return null
  return doc
}

// The local calendar day `days` away from the Date `base`, as a new Date
// (base is left alone). setDate on a clone is calendar arithmetic and
// crosses a DST change as one day; taking 86,400,000 ms off is not, and
// in the small hours after a short day it lands on the wrong date.
function dateOffset(base, days) {
  var d = new Date(base.getTime())
  d.setDate(d.getDate() + days)
  return d
}

// Walk elapsed minutes, just like dayOutageBins. Day files are indexed in
// local clock minutes. A stamped slot belongs to exactly one elapsed minute.
// For legacy records leave both occurrences of a repeated clock minute blank,
// even when only one is visible. Offsets need not differ by a whole hour.
function rolling24h(prevDay, todayDay, nowS, olderDay) {
  var days = {}
  for (var day of [olderDay, prevDay, todayDay]) {
    if (day) days[day.date] = day.minutes
  }
  var last = Math.floor(nowS / 60)
  var first = last - DAY_MINUTES + 1
  var before = new Date((first - DAY_MINUTES) * 60000).getTimezoneOffset()
  var after = new Date((last + DAY_MINUTES) * 60000).getTimezoneOffset()
  var values = [], drops = [], samples = 0
  var date = "", minutes = null
  for (var i = first; i <= last; i++) {
    var time = new Date(i * 60000)
    var slot = time.getHours() * 60 + time.getMinutes()
    if (i === first || time.getDate() !== date) {
      date = time.getDate()
      minutes = days[localDate(i * 60)]
    }
    var m = minutes && minutes[slot]
    if (m && m.ts > 0) {
      if (m.ts !== i * 60) m = null
    } else if (m && after > before) {
      var offset = time.getTimezoneOffset()
      var other = offset === before ? after : before
      if (new Date((i + other - offset) * 60000).getTimezoneOffset() === other) m = null
    }
    var sampled = m && m.n > 0 && m.n <= 60
    values.push(sampled && m.downTyp > 0 ? m.downTyp : null)
    drops.push(sampled ? m.drop || 0 : -1)
    if (sampled) samples += m.n
  }
  return { values: values, drops: drops, samples: samples }
}


// The average and the peak of a series, over the entries that are finite
// numbers, in one pass — the summary the Last 24h header gives its
// window — or both null when there is no such entry.
function seriesStats(values) {
  var sum = 0, count = 0, peak = null
  if (values) for (var i = 0; i < values.length; i++) {
    var n = num(values[i])
    if (n === null) continue
    sum += n
    count++
    if (peak === null || n > peak) peak = n
  }
  return { avg: count ? sum / count : null, peak: peak }
}

// The Last 24h header's value line, as seriesStats gives it: the window's
// average and peak, each a number as fmtMbps prints one and the unit once
// at the end — "avg 84.2 · peak 133 Mbps" — as the latency header prints
// "p50 25 · p95 28 ms". A window with nothing to summarize is a dash.
function fmtDaySummary(stats) {
  var avg = stats ? num(stats.avg) : null
  var peak = stats ? num(stats.peak) : null
  if (avg === null && peak === null) return "—"
  var parts = []
  if (avg !== null) parts.push("avg " + mbpsText(avg))
  if (peak !== null) parts.push("peak " + mbpsText(peak))
  return parts.join(" · ") + " Mbps"
}

// Aggregate the trailing 24 h series into fixed buckets for the envelope plot.
// Unlike bucketSeries(), uses `dayDrops` (-1 = unrecorded, >=0 = online) to
// distinguish online-idle buckets (plotted continuously at 0 Mbps so idle
// stretches don't break the curve) from truly unrecorded buckets (null gaps).
function bucketDaySeries(values, dayDrops, buckets) {
  if (!Array.isArray(values) || !values.length) return []
  var count = Math.max(1, Math.min(512, Math.floor(num(buckets, 96))))
  var drops = Array.isArray(dayDrops) && dayDrops.length === values.length ? dayDrops : null
  var out = []
  var size = values.length / count
  for (var b = 0; b < count; b++) {
    var start = Math.floor(b * size)
    var end = Math.min(values.length, Math.floor((b + 1) * size))
    var total = end - start
    var sum = 0, activeN = 0, min = null, max = null
    var sampledN = 0, missingN = 0
    for (var i = start; i < end; i++) {
      var v = num(values[i])
      if (v !== null) {
        sum += v
        activeN++
        if (min === null || v < min) min = v
        if (max === null || v > max) max = v
      }
      if (drops) {
        var dr = num(drops[i])
        if (dr === null || dr < 0) missingN++
        else sampledN++
      }
    }
    if (activeN > 0) {
      out.push({ min: min, avg: sum / activeN, max: max, count: activeN })
    } else if (drops && sampledN > 0 && missingN * 2 < total) {
      // Online & idle (<1 Mbps): keep the line continuous on the 0 baseline.
      out.push({ min: 0, avg: 0, max: 0, count: 0 })
    } else {
      out.push(null)
    }
  }
  return out
}

// v8 has already merged observations, normalized epochs and closed gaps.
// Never grow an ongoing interval from the UI clock, even on a failed poll.
function recentOutages(rows, nowS) {
  if (!Array.isArray(rows) || rows.length > 24) return []
  var out = []
  for (var i = 0; i < rows.length; i++) {
    var o = rows[i]
    if (!o || (o.source !== "dish" && o.source !== "daemon")
        || !nonnegative(o.start) || !nonnegative(o.end) || !nonnegative(o.durS)
        || o.start > nowS || o.end > nowS || o.end <= nowS - 86400
        || o.end < o.start || o.durS > o.end - o.start + 1
        || typeof o.cause !== "string" || o.cause.length > 128
        || ["ongoing", "leftNetwork", "dishSwitched", "softwareUpdate", "reboot"].some(
          function(k) { return o[k] !== undefined && typeof o[k] !== "boolean" })) continue
    var local = o.source === "daemon" || o.leftNetwork === true || o.dishSwitched === true
    var cause = o.dishSwitched ? "Dish switched" : o.leftNetwork ? "Left network"
      : local ? "Unreachable" : formatOutageCause(o.cause)
    if (o.softwareUpdate) cause += " (software update)"
    else if (o.reboot) cause += " (reboot)"
    out.push({
      start: o.start, end: o.end, durS: o.durS, ongoing: !!o.ongoing,
      label: (local ? "Local: " : "Dish: ") + cause.replace(/\s+/g, " "),
      local: local, source: o.source
    })
  }
  return out
}

function sameOutages(a, b) {
  if (!a || !b) return !a && !b
  if (a.length !== b.length) return false
  for (var i = 0; i < a.length; i++) {
    var x = a[i], y = b[i]
    if (!x || !y) {
      if (x !== y) return false
      continue
    }
    if (x.start !== y.start || x.label !== y.label
        || x.ongoing !== y.ongoing || x.source !== y.source
        || x.end !== y.end || x.durS !== y.durS) {
      return false
    }
  }
  return true
}

// Per-bucket status + tooltip metadata over the trailing 24 h window, aligned
// 1:1 with bucketDaySeries():
//   state 0 = online & healthy (including idle minutes with samples recorded)
//   state 1 = no data (>= 50% of minutes had n == 0, or daemon left-network event)
//   state 2 = confirmed dish outage OR any minute drop >= 5%
function dayOutageBins(dayDrops, outages, nowS, buckets) {
  var count = Math.max(1, Math.min(512, Math.floor(num(buckets, 96))))
  var now = num(nowS)
  var winEnd = now !== null ? Math.floor(now / 60) * 60 + 60 : null
  var bucketDurS = (DAY_MINUTES * 60) / count
  var winStart = winEnd !== null ? winEnd - DAY_MINUTES * 60 : null

  var out = []
  for (var k = 0; k < count; k++) {
    out.push({
      state: dayDrops && dayDrops.length ? 0 : 1,
      startTs: winStart !== null ? winStart + k * bucketDurS : null,
      endTs: winStart !== null ? winStart + (k + 1) * bucketDurS : null,
      missingMins: 0,
      totalMins: Math.round(DAY_MINUTES / count),
      maxDrop: 0,
      cause: "",
      outageDurS: 0
    })
  }

  if (Array.isArray(dayDrops) && dayDrops.length) {
    var size = dayDrops.length / count
    for (var b = 0; b < count; b++) {
      var start = Math.floor(b * size)
      var end = Math.min(dayDrops.length, Math.floor((b + 1) * size))
      var total = end - start
      var missing = 0
      var maxDrop = 0
      for (var i = start; i < end; i++) {
        var dr = num(dayDrops[i])
        if (dr === null || dr < 0) missing++
        else if (dr > maxDrop) maxDrop = dr
      }
      out[b].missingMins = missing
      out[b].totalMins = total
      out[b].maxDrop = maxDrop
      if (maxDrop >= 0.05) out[b].state = 2
      else if (total > 0 && missing * 2 >= total) out[b].state = 1
    }
  }

  if (winStart !== null && Array.isArray(outages)) {
    for (var oi = 0; oi < outages.length && oi < 24; oi++) {
      var o = outages[oi]
      var oStart = o.start, oEnd = o.end
      if (oEnd <= winStart || oStart >= winEnd) continue
      var b0 = Math.max(0, Math.floor((oStart - winStart) / bucketDurS))
      var b1 = Math.min(count - 1, Math.ceil((oEnd - winStart) / bucketDurS) - 1)
      for (var ob = b0; ob <= b1; ob++) {
        var bin = out[ob]
        if ((bin.state === 2 && (bin.cause || o.local)) || (o.local && bin.cause)) continue
        bin.state = o.local ? 1 : 2
        bin.cause = o.label
        bin.outageDurS = o.durS
      }
    }
  }

  return out
}

// Human-readable hover tooltip for one Last 24h OutageStrip bin.
// Empty/healthy bins (state 0) return "" so hovering blank track stays quiet.
function dayOutageTooltip(b) {
  if (!b || (b.state !== 1 && b.state !== 2)) return ""
  var range = b.startTs !== null && b.endTs !== null
    ? fmtClock(b.startTs, false) + "–" + fmtClock(b.endTs, false) + " · "
    : ""
  if (b.state === 2) {
    if (b.cause) return range + "Outage: " + b.cause + " (" + humanDur(b.outageDurS) + ")"
    return range + "Drops (peak " + fmtPct(b.maxDrop * 100, 0) + " loss)"
  }
  if (b.cause) {
    return range + b.cause + " (" + humanDur(b.outageDurS) + ")"
  }
  return range + "No data (" + b.missingMins + "/" + b.totalMins + "m — off Starlink, sleep, or reboot)"
}

// True when two series draw the same line: equal length and element-wise
// equal (a gap equals a gap). The day series is rebuilt on every reload, so
// identity cannot answer this — only a series that changed replaces the last.
function sameSeries(a, b) {
  if (!a || !b) return !a && !b
  if (a.length !== b.length) return false
  for (var i = 0; i < a.length; i++) {
    if (a[i] !== b[i]) return false
  }
  return true
}

// "City, Region, CC" from the daemon's egress lookup; null when unknown.
function geoPlace(geo) {
  var parts = geo ? [geo.city, geo.region, geo.country] : []
  var out = []
  for (var i = 0; i < parts.length; i++)
    if (parts[i]) out.push(String(parts[i]))
  return out.length ? out.join(", ") : null
}

// Mirror backend/dish.go for the identity check before opening day files.
function dishDirName(id) {
  var s = String(id || "").toLowerCase().replace(/[^a-z0-9._-]/gu, "-").substring(0, 64)
  if (s === "" || s === "." || s === "..") return "unknown"
  return s
}

// The daemon's state dir — mirror of its XDG_STATE_HOME handling: a set
// XDG_STATE_HOME wins, else ~/.local/state under the home dir.
function stateDirFor(xdgStateHome, home) {
  return (xdgStateHome || home + "/.local/state") + "/starlinkd"
}

// Where the daemon publishes its real state dir as a symlink at start —
// absent until it has run this session, and nowhere to publish when there is
// no runtime dir: "" then.
function linkedStateDirFor(xdgRuntimeDir) {
  return xdgRuntimeDir ? xdgRuntimeDir + "/starlinkd" : ""
}

// The two sources the daemon's state can be read from: the runtime symlink
// above, and the XDG_STATE_HOME mirror (stateDirFor).
var SOURCE_RUNTIME = "runtime"
var SOURCE_MIRROR = "mirror"

// The source to start on: the daemon's own dir whenever it has published one
// (hasRuntimeStatus: its status.json is there) — fresh or not, that is where
// its config.json lives — else the mirror. The ticks take freshness from
// there.
function startSource(hasRuntimeStatus) {
  return hasRuntimeStatus ? SOURCE_RUNTIME : SOURCE_MIRROR
}

// One tick's choice of source, as a pure decision over an injected reader.
// read(source) returns the status parsed from that source — null when
// missing — as the file is NOW; a reader that throws reads as missing. The
// current source is always read. Only when its status is missing or stale is
// the other one read, once, and taken only when it is fresh: that read is
// then the new source's first, so its data shows in this same tick rather
// than one later, with no third read. When neither is fresh the widget stays
// where it is, on the stale styling it already has. With hasRuntime false
// there is no other source to fall over to. Returns { source, status,
// switched, reads }.
function pickSource(current, read, nowS, hasRuntime) {
  var status = null
  try { status = read(current) } catch (e) { status = null }
  var result = { source: current, status: status, switched: false, reads: 1 }
  if (!hasRuntime || !isStale(status, nowS)) return result
  var other = current === SOURCE_RUNTIME ? SOURCE_MIRROR : SOURCE_RUNTIME
  var otherStatus = null
  try { otherStatus = read(other) } catch (e) { otherStatus = null }
  result.reads = 2
  if (!isStale(otherStatus, nowS)) {
    result.source = other
    result.status = otherStatus
    result.switched = true
  }
  return result
}

// One-line bar tooltip: the state first, then what asks for attention — up
// to MAX_ROW_LABELS alerts, "+N more" for the rest, and the update notice —
// and only then the live numbers, so trouble is read before the line runs
// long. One line without wrapping: the bar draws it as a single Text.
function summary(status, nowS) {
  if (!status) return "Starlink — waiting for starlinkd"
  if (!status.ok) return "Starlink — unreachable"
  var st = String(status.state || "NO_DATA")
  if (st === "NO_DATA" || st === "") return "Starlink — waiting for starlinkd"
  var live = liveValues(status)
  var parts = [titleCase(st)]
  var alerts = allAlertLabels(status)
  for (var i = 0; i < alerts.length && i < MAX_ROW_LABELS; i++) parts.push("⚠ " + alerts[i])
  if (alerts.length > MAX_ROW_LABELS) parts.push("⚠ +" + (alerts.length - MAX_ROW_LABELS) + " more")
  var notice = updateNotice(status)
  if (notice !== "") parts.push(notice)
  if (live.latencyMs !== null && live.latencyMs !== undefined) parts.push(fmtMs(live.latencyMs))
  if (live.downMbps !== null && live.downMbps !== undefined)
    parts.push("↓" + fmtMbps(live.downMbps) + " ↑" + fmtMbps(live.upMbps))
  // Power only when the dish meters it: an unmetered one has no reading
  // (v1.8.0 omits it; a v1.7.0 daemon wrote 0), and that is no "0.0 W".
  var pw = livePowerW(status, nowS)
  if (pw !== null) parts.push(fmtW(pw))
  return plain(parts.join("  ·  "))
}
