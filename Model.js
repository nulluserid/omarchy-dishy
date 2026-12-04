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
var MAX_EVENTS_CHARS = 600000  // events.jsonl, rotated at 512KB (CONTRACT.md)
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

function isLeftNetworkCause(raw) {
  return String(raw || "").toLowerCase().indexOf("left network") >= 0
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

// Starlink's DishOutage.start_timestamp_ns uses the GPS epoch (1980-01-06 UTC,
// trailing Unix time by 315,964,800 - 18 leap seconds = 315,964,782 s).
// starlinkd currently divides by 1e9 without adding that offset, yielding
// ~2016 timestamps. Convert GPS-epoch values to Unix seconds while staying
// forwards-compatible if the daemon emits Unix seconds directly; return null
// for implausible/uninitialized values.
var GPS_TO_UNIX_S = 315964782
var MIN_PLAUSIBLE_UNIX_S = 1609459200 // 2021-01-01T00:00:00Z

function outageStartUnix(rawStart, nowS) {
  var s = num(rawStart)
  if (s === null || s <= 0) return null
  var ceil = num(nowS)
  if (ceil === null) ceil = Date.now() / 1000
  ceil += 60
  if (s > MIN_PLAUSIBLE_UNIX_S && s <= ceil) return s
  var shifted = s + GPS_TO_UNIX_S
  if (shifted > MIN_PLAUSIBLE_UNIX_S && shifted <= ceil) return shifted
  return null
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

// Per-bucket latency heat (in standard deviations above the window mean),
// drop fraction, and outage overlap on fixed wall-clock buckets aligned to
// endTs (matching clockBucketStats). liveNowS (optional) supplies the current
// wall clock for ongoing outage durations even when endTs (h.ts) is frozen
// during an RPC outage. Each cell holds { startTs, endTs, avg, max, z, drop,
// outage, cause, outageDurS } or null when empty.
function clockLatencyHeat(latSeries, dropSeries, outages, endTs, intervalS, bucketS, liveNowS) {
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
    var winEnd = (lastBucket + 1) * winS
    var liveNow = num(liveNowS)
    if (liveNow === null) liveNow = end
    var parseCeil = Math.max(end, liveNow)
    for (var oi = 0; oi < outages.length && oi < 20; oi++) {
      var o = outages[oi]
      if (!o || typeof o !== "object") continue
      var oStart = outageStartUnix(o.start, parseCeil)
      if (oStart === null) continue
      var oDur = o.ongoing ? Math.max(1, Math.round(liveNow - oStart)) : Math.max(1, num(o.durS, 1))
      var oEnd = oStart + oDur
      if (oEnd <= winStart || oStart >= winEnd) continue
      var oCause = o.cause ? formatOutageCause(o.cause) : "Outage"
      var b0 = Math.max(0, Math.floor(oStart / winS) - firstBucket)
      var b1 = Math.min(count - 1, Math.floor((oEnd - 0.001) / winS) - firstBucket)
      for (var ob = b0; ob <= b1; ob++) {
        if (!acc[ob]) acc[ob] = { latSum: 0, latN: 0, latMax: null, dropSum: 0, dropN: 0, outage: true, cause: oCause, outageDurS: oDur }
        else {
          acc[ob].outage = true
          if (!acc[ob].cause) { acc[ob].cause = oCause; acc[ob].outageDurS = oDur }
        }
      }
    }
  }

  var out = []
  for (var j = 0; j < count; j++) {
    var bStartTs = (firstBucket + j) * winS
    var bEndTs = bStartTs + winS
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
      cause: c.cause,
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
    return when + " · Outage / heavy drops (" + fmtPct(c.drop * 100, 0) + " loss)"
  }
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

// Unix timestamp (seconds) of the newest finite numeric (non-null) latencyMs
// sample in a validated hist.json object, or 0 when none exists. Proves the
// dish answered pings (ONLINE) at that timestamp even on a cold panel open
// during a single missed poll.
function lastAnsweredPingTs(hist) {
  if (!hist || typeof hist !== "object") return 0
  var lat = Array.isArray(hist.latencyMs) ? hist.latencyMs : null
  if (!lat || !lat.length) return 0
  var end = num(hist.ts)
  if (end === null || end <= 0) return 0
  var stepS = num(hist.intervalS, 1)
  if (stepS === null || stepS <= 0) stepS = 1
  var n = lat.length
  for (var i = n - 1; i >= 0; i--) {
    var v = lat[i]
    if (typeof v === "number" && isFinite(v)) {
      var ts = end - (n - 1 - i) * stepS
      return ts > 0 ? ts : 0
    }
  }
  return 0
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
// minute without data (null) or an object whose optional downTyp, n, and
// drop fields (when present and non-null) are finite numbers — and whose
// date is expectedDate when one is given. The panel names the day it asks
// for, so a file of another day is refused: name and content must agree.
// Only downTyp, n, and drop are checked, as they are what the panel reads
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
    var v = minute.downTyp
    if (v !== undefined && v !== null && (typeof v !== "number" || !isFinite(v))) return null
    var n = minute.n
    if (n !== undefined && n !== null && (typeof n !== "number" || !isFinite(n))) return null
    var d = minute.drop
    if (d !== undefined && d !== null && (typeof d !== "number" || !isFinite(d))) return null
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

// Trailing 24 h per-minute link health aligned 1:1 with rolling24h():
//   -1     = no samples recorded for that minute (n == 0: reboot, sleep, off-network)
//    0     = online with zero drops
//    0..1  = online with mean drop fraction > 0
function rolling24hDrops(prevDay, today, curMinute) {
  var prev = prevDay && Array.isArray(prevDay.minutes) ? prevDay.minutes : []
  var curr = today && Array.isArray(today.minutes) ? today.minutes : []
  var cur = Math.min(Math.max(0, Math.floor(num(curMinute, 0))), DAY_MINUTES - 1)
  var out = []
  var i, m, n, v
  for (i = cur + 1; i < DAY_MINUTES; i++) {
    m = i < prev.length ? prev[i] : null
    n = m && typeof m === "object" && !Array.isArray(m) ? num(m.n, 0) : 0
    if (n <= 0) { out.push(-1); continue }
    v = num(m.drop)
    out.push(v !== null && v > 0 ? Math.min(1, v) : 0)
  }
  for (i = 0; i <= cur; i++) {
    m = i < curr.length ? curr[i] : null
    n = m && typeof m === "object" && !Array.isArray(m) ? num(m.n, 0) : 0
    if (n <= 0) { out.push(-1); continue }
    v = num(m.drop)
    out.push(v !== null && v > 0 ? Math.min(1, v) : 0)
  }
  return out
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

// Parse recent daemon-recorded outage events (outage_end + any open trailing
// outage_start) from events.jsonl within the last windowS seconds (default 24h),
// and annotate outages that coincide with `install_pending` clearing (software
// update reboot) or a `BOOTING` state transition (reboot).
// Unmatched outage_start entries (e.g. daemon restarted mid-outage, losing its
// in-memory openOutage) are reconciled against newer recovery events
// (state_change -> ONLINE or dish_switch) or a monotonic recovery watermark
// (recoveredTs: Unix seconds of proven ONLINE state, or boolean for callers
// passing isOnlineNow) so recovered links never produce ghost ongoing outages
// over healthy time — and a later missed poll cannot revive an old start.
// Walks backwards from the end of the file with bounded line/size caps so even
// a full 512 KB log stays O(recent lines) on the GUI thread.
function parseRecentEventOutages(text, nowS, windowS, recoveredTs) {
  if (!text) return []
  var raw = String(text)
  if (raw.length > MAX_EVENTS_CHARS) return []
  var now = num(nowS, Math.floor(Date.now() / 1000))
  var recTs = typeof recoveredTs === "boolean"
    ? (recoveredTs ? now : 0)
    : num(recoveredTs, 0)
  if (recTs < 0) recTs = 0
  var win = Math.max(60, num(windowS, DAY_MINUTES * 60))
  var cutoff = now - win
  var scanCutoff = cutoff - 600
  var out = []
  var updateClearedTs = []
  var bootingTs = []
  var latestEndTs = -1
  var nextRecoveryTs = null
  var scanned = 0
  var pos = raw.length
  while (pos > 0 && scanned < 512 && out.length < 32) {
    var nl = raw.lastIndexOf("\n", pos - 1)
    var line = raw.substring(nl + 1, pos).trim()
    pos = nl
    if (!line) continue
    scanned++
    var ev = parse(line)
    if (!ev) continue
    var ts = num(ev.ts)
    if (ts === null || ts <= 0) continue
    if (ts < scanCutoff) break
    if (ev.type === "alert_cleared" && ev.id === "install_pending") {
      updateClearedTs.push(ts)
    } else if (ev.type === "state_change") {
      if (ev.to === "BOOTING" || ev.from === "BOOTING") bootingTs.push(ts)
      if (ev.to === "ONLINE") nextRecoveryTs = ts
    } else if (ev.type === "dish_switch") {
      nextRecoveryTs = ts
    } else if (ev.type === "outage_end") {
      var dur = Math.max(1, num(ev.durS, 1))
      var start = ts - dur
      if (ts > latestEndTs) latestEndTs = ts
      if (ts < cutoff) continue
      var cause = String(ev.cause || "OFFLINE")
      out.push({
        start: start,
        end: ts,
        durS: dur,
        cause: cause,
        label: formatOutageCause(cause),
        leftNetwork: isLeftNetworkCause(cause),
        softwareUpdate: false,
        reboot: false,
        ongoing: false,
        source: "daemon"
      })
    } else if (ev.type === "outage_start") {
      if (ts < cutoff) continue
      // Include a trailing outage_start only if no newer outage_end closed it.
      if (latestEndTs < ts) {
        var openCause = String(ev.cause || "OFFLINE")
        if (nextRecoveryTs !== null && nextRecoveryTs >= ts) {
          var recDur = Math.max(1, Math.round(nextRecoveryTs - ts))
          out.push({
            start: ts,
            end: nextRecoveryTs,
            durS: recDur,
            cause: openCause,
            label: formatOutageCause(openCause),
            leftNetwork: isLeftNetworkCause(openCause),
            softwareUpdate: false,
            reboot: false,
            ongoing: false,
            source: "daemon"
          })
        } else if (recTs < ts) {
          var openDur = Math.max(1, Math.round(now - ts))
          out.push({
            start: ts,
            end: Math.max(ts + 1, now),
            durS: openDur,
            cause: openCause,
            label: formatOutageCause(openCause),
            leftNetwork: isLeftNetworkCause(openCause),
            softwareUpdate: false,
            reboot: false,
            ongoing: true,
            source: "daemon"
          })
        }
        latestEndTs = ts
      }
    }
  }

  for (var k = 0; k < out.length; k++) {
    var item = out[k]
    if (item.leftNetwork) continue
    var hasUpdate = false
    for (var u = 0; u < updateClearedTs.length; u++) {
      if (updateClearedTs[u] >= item.start - 5 && updateClearedTs[u] <= item.end + 5) {
        hasUpdate = true
        break
      }
    }
    var hasBoot = false
    for (var b = 0; b < bootingTs.length; b++) {
      if (bootingTs[b] >= item.start - 5 && bootingTs[b] <= item.end + 5) {
        hasBoot = true
        break
      }
    }
    if (hasUpdate) {
      item.softwareUpdate = true
      if (item.label.indexOf("(") < 0) item.label = item.label + " (software update)"
    } else if (hasBoot) {
      item.reboot = true
      if (item.cause.toUpperCase() === "OFFLINE" && item.label.indexOf("(") < 0)
        item.label = item.label + " (reboot)"
    }
  }
  return out
}

// Merge dish-reported outages (hist.json, GPS-epoch normalized) with daemon
// events (events.jsonl, last 24h), deduplicating overlapping events in favor of
// the dish's more specific cause. Sorted newest first.
function mergeOutages(dishOutages, eventOutages, nowS) {
  var now = num(nowS, Math.floor(Date.now() / 1000))
  var merged = []
  if (Array.isArray(dishOutages)) {
    for (var i = 0; i < dishOutages.length && i < 20; i++) {
      var o = dishOutages[i]
      if (!o || typeof o !== "object") continue
      var s = outageStartUnix(o.start, now)
      if (s === null) continue
      var dur = Math.max(1, num(o.durS, 1))
      var cause = String(o.cause || "")
      merged.push({
        start: s,
        end: s + dur,
        durS: dur,
        cause: cause,
        label: formatOutageCause(cause),
        leftNetwork: isLeftNetworkCause(cause),
        ongoing: false,
        source: "dish"
      })
    }
  }
  if (Array.isArray(eventOutages)) {
    for (var j = 0; j < eventOutages.length && j < 32; j++) {
      var ev = eventOutages[j]
      if (!ev || typeof ev !== "object") continue
      var es = num(ev.start)
      var ee = num(ev.end)
      if (es === null || ee === null) continue
      var dup = false
      for (var k = 0; k < merged.length; k++) {
        if (es <= merged[k].end + 15 && ee >= merged[k].start - 15) {
          if (ev.softwareUpdate && merged[k].label.indexOf("(") < 0)
            merged[k].label = merged[k].label + " (software update)"
          dup = true
          break
        }
      }
      if (!dup) {
        merged.push({
          start: es,
          end: ee,
          durS: Math.max(1, num(ev.durS, ee - es)),
          cause: String(ev.cause || "OFFLINE"),
          label: ev.label || formatOutageCause(ev.cause || "OFFLINE"),
          leftNetwork: !!(ev.leftNetwork || isLeftNetworkCause(ev.cause)),
          ongoing: !!ev.ongoing,
          source: "daemon"
        })
      }
    }
  }
  merged.sort(function(a, b) { return b.start - a.start })
  return merged.slice(0, 24)
}

// True when two mergeOutages() lists contain the same entries in order.
// Used by Panel.qml to avoid replacing root.recentOutages (and tearing down
// Repeater delegates / hover state) on unchanged 2 s ticks. For ongoing
// outages, elapsed time is computed live from the panel clock so end/durS
// differences alone do not replace the model.
function sameOutages(a, b) {
  if (!a || !b) return !a && !b
  if (a.length !== b.length) return false
  for (var i = 0; i < a.length; i++) {
    var x = a[i], y = b[i]
    if (!x || !y) {
      if (x !== y) return false
      continue
    }
    var xOngoing = !!x.ongoing
    var yOngoing = !!y.ongoing
    if (x.start !== y.start || x.label !== y.label
        || !!x.leftNetwork !== !!y.leftNetwork
        || xOngoing !== yOngoing || x.source !== y.source) {
      return false
    }
    if (!xOngoing && (x.end !== y.end || x.durS !== y.durS)) {
      return false
    }
  }
  return true
}

// Per-bucket status + tooltip metadata over the trailing 24 h window, aligned
// 1:1 with bucketDaySeries():
//   state 0 = online & healthy (including idle minutes with samples recorded)
//   state 1 = no data (>= 50% of minutes had n == 0, or daemon left-network event)
//   state 2 = confirmed outage (plausible dish/daemon outage OR any minute drop >= 5%)
function dayOutageBins(dayDrops, outages, nowS, buckets) {
  var count = Math.max(1, Math.min(512, Math.floor(num(buckets, 96))))
  var now = num(nowS)
  var winEnd = now !== null ? Math.floor(now / 60) * 60 + 60 : null
  var bucketDurS = (DAY_MINUTES * 60) / count
  var winStart = winEnd !== null ? winEnd - DAY_MINUTES * 60 : null

  var out = []
  for (var k = 0; k < count; k++) {
    out.push({
      state: 0,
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
    for (var oi = 0; oi < outages.length && oi < 40; oi++) {
      var o = outages[oi]
      if (!o || typeof o !== "object") continue
      var oStart = outageStartUnix(o.start, now)
      if (oStart === null) continue
      var oDur = o.ongoing ? Math.max(1, Math.round(now - oStart)) : Math.max(1, num(o.durS, 1))
      var oEnd = oStart + oDur
      if (oEnd <= winStart || oStart >= winEnd) continue
      var oCause = o.label || (o.cause ? formatOutageCause(o.cause) : "Outage")
      var leftNet = !!(o.leftNetwork || isLeftNetworkCause(o.cause))
      var b0 = Math.max(0, Math.floor((oStart - winStart) / bucketDurS))
      var b1 = Math.min(count - 1, Math.floor((oEnd - 0.001 - winStart) / bucketDurS))
      for (var ob = b0; ob <= b1; ob++) {
        if (leftNet) {
          if (out[ob].state === 0) out[ob].state = 1
          if (out[ob].state === 1 && !out[ob].cause) {
            out[ob].cause = oCause
            out[ob].outageDurS = oDur
          }
        } else {
          out[ob].state = 2
          if (!out[ob].cause) { out[ob].cause = oCause; out[ob].outageDurS = oDur }
        }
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
    return range + "Outage / drops (peak " + fmtPct(b.maxDrop * 100, 0) + " loss)"
  }
  if (b.cause) {
    if (b.missingMins > 0)
      return range + b.cause + " (" + b.missingMins + "/" + b.totalMins + "m no data)"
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
