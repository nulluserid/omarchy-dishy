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
  if (!status) return true
  var ts = num(status.ts, 0)
  return ts <= 0 || nowS - ts > 30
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
  if (u.state === "FETCHING" || u.state === "WRITING")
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
  var st = titleCase(status.state)
  if (st) out.push(st)
  var dish = status.dish
  var up = dish ? num(dish.uptimeS) : null
  if (up !== null && up > 0) out.push("up " + humanDur(up))
  var gps = status.gps
  var sats = gps && gps.valid ? num(gps.sats) : null
  if (sats !== null && sats > 0) out.push("GPS " + sats + " sats")
  var eth = dish ? num(dish.ethMbps) : null
  if (eth !== null && eth > 0) out.push("eth " + fmtMbps(eth))
  return out
}

// Nearest-rank percentile over non-null entries; null when no data.
function percentile(values, p) {
  var vals = []
  if (values) for (var i = 0; i < values.length; i++) {
    var n = num(values[i])
    if (n !== null) vals.push(n)
  }
  if (!vals.length) return null
  vals.sort(function(a, b) { return a - b })
  var idx = Math.min(vals.length - 1, Math.max(0, Math.ceil(p / 100 * vals.length) - 1))
  return vals[idx]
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

// hist.json after parseBounded, or null when its shape is off: n an integer
// in 1..900 (the daemon's ring is fixed at 900; CONTRACT.md: all five series
// have exactly n entries), each of the five series an array of exactly n
// entries that are null or finite numbers, intervalS a finite number > 0,
// ts a finite number, and outages — absent or null when there are none —
// at most 20 objects (the daemon emits the newest 20) whose start and durS,
// when present, are finite numbers. The panel walks these on every 2 s
// reload, so they must scale with the ring and the daemon's cap, never with
// the file: a tampered hist.json degrades exactly like an unreadable one.
function validHist(h) {
  if (!h || typeof h !== "object") return null
  var n = h.n
  if (typeof n !== "number" || !isFinite(n) || Math.floor(n) !== n) return null
  if (n < 1 || n > 900) return null
  if (typeof h.intervalS !== "number" || !isFinite(h.intervalS) || h.intervalS <= 0) return null
  if (typeof h.ts !== "number" || !isFinite(h.ts)) return null
  var names = ["latencyMs", "downMbps", "upMbps", "powerW", "dropRate"]
  for (var i = 0; i < names.length; i++) {
    var series = h[names[i]]
    if (!Array.isArray(series) || series.length !== n) return null
    for (var j = 0; j < series.length; j++) {
      var v = series[j]
      if (v !== null && (typeof v !== "number" || !isFinite(v))) return null
    }
  }
  var outages = h.outages
  if (outages !== undefined && outages !== null) {
    if (!Array.isArray(outages) || outages.length > 20) return null
    for (var k = 0; k < outages.length; k++) {
      var o = outages[k]
      if (!o || typeof o !== "object" || Array.isArray(o)) return null
      if (o.start !== undefined && (typeof o.start !== "number" || !isFinite(o.start))) return null
      if (o.durS !== undefined && (typeof o.durS !== "number" || !isFinite(o.durS))) return null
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
// minute without data (null, or an object with no downTyp) or an object
// whose downTyp is a finite number — and whose date is expectedDate when
// one is given. The panel names the day it asks for, so a file of another
// day is refused: name and content must agree. Only downTyp is checked,
// as it is all the panel reads from a day file. The panel walks the file
// on every 2 s reload, so it must scale with the day and never with the
// file: a tampered one degrades exactly like an unreadable one.
function validDay(doc, expectedDate) {
  if (!doc || typeof doc !== "object" || Array.isArray(doc)) return null
  var m = doc.minutes
  if (!Array.isArray(m) || m.length !== DAY_MINUTES) return null
  for (var i = 0; i < m.length; i++) {
    var minute = m[i]
    if (minute === null || minute === undefined) continue
    if (!minute || typeof minute !== "object" || Array.isArray(minute)) return null
    var v = minute.downTyp
    if (v !== undefined && v !== null && (typeof v !== "number" || !isFinite(v))) return null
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

// The last 24 hours of typical downlink as the panel plots it: exactly
// DAY_MINUTES entries with "now" at the right end — the day before's
// minutes curMinute + 1 … 1439, then the current day's 0 … curMinute —
// each the minute's downTyp when num() gives a finite number above zero,
// and null otherwise: a minute without data, one not in its file yet, a
// day file that is missing. curMinute is floored and clamped into the
// day (it goes through num(): a numeric string or boolean is converted,
// anything that is not a finite number reads as 0), and a day that is
// missing or has no minutes array reads as no data at all, so the result
// is DAY_MINUTES entries for every input. "Now" always sits at the right
// edge: the plot does not blank at local midnight, the window slides.
function rolling24h(prevDay, todayDay, curMinute) {
  var last = Math.min(DAY_MINUTES - 1, Math.max(0, Math.floor(num(curMinute, 0))))
  var prev = prevDay && Array.isArray(prevDay.minutes) ? prevDay.minutes : []
  var today = todayDay && Array.isArray(todayDay.minutes) ? todayDay.minutes : []
  var out = []
  for (var i = last + 1; i < DAY_MINUTES; i++) out.push(minuteTyp(prev[i]))
  for (var j = 0; j <= last; j++) out.push(minuteTyp(today[j]))
  return out
}

// A minute record's typical downlink, or null — the gap — without a
// record or without a usable value in it.
function minuteTyp(minute) {
  var n = minute ? num(minute.downTyp) : null
  return n !== null && n > 0 ? n : null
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

// Fallback partition directory for a dish id — for status.json without
// `dish.dir`, i.e. older daemons (see dishDir). A re-implementation of
// starlinkd's dishDirName (backend/dish.go): lowercase, [a-z0-9._-] only
// (anything else becomes "-"), capped at 64 chars, "."/".."/"" mapped to
// "unknown" so a hostile id cannot escape the dishes/ directory. It counts
// UTF-16 units where Go counts runes, so a non-ASCII id can name a
// partition the daemon never wrote — which is why the daemon's own name is
// preferred.
function dishDirName(id) {
  var s = String(id || "").toLowerCase().replace(/[^a-z0-9._-]/g, "-").substring(0, 64)
  if (s === "" || s === "." || s === "..") return "unknown"
  return s
}

// Partition directory of the dish a status.json describes (CONTRACT.md v4:
// dishes/<dir>/ under the state dir); "" when no dish is known. The
// daemon's own `dish.dir` is used when it is a sane name: it is the
// partition the daemon is ACTUALLY writing, which during an identity switch
// is the current dish's, not the pending id's. Older daemons do not publish
// it, and only then does the sanitized id stand in (dishDirName).
function dishDir(status) {
  var dish = status && status.dish ? status.dish : null
  var dir = dish ? dish.dir : null
  var id = dish ? String(dish.id || "") : ""
  var fallback = id !== "" ? dishDirName(id) : ""
  if (typeof dir !== "string" || !/^[a-z0-9._-]{1,64}$/.test(dir)) return fallback
  return dir === "." || dir === ".." ? fallback : dir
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
function summary(status) {
  if (!status) return "Starlink — waiting for starlinkd"
  var st = String(status.state || "NO_DATA")
  if (st === "NO_DATA" || st === "") return "Starlink — waiting for starlinkd"
  var live = status.live || {}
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
  var pw = num(live.powerW)
  if (pw !== null && pw > 0) parts.push(fmtW(pw))
  return parts.join("  ·  ")
}
