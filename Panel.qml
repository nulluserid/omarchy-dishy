pragma ComponentBehavior: Bound
import QtQuick
import Quickshell
import Quickshell.Io
import qs.Commons
// The palette is reached as Commons.Color: Qt 6.12 ships its own `Color`
// type, which the bare name resolves to.
import qs.Commons as Commons
import qs.Ui
import "Model.js" as Model

// Starlink dashboard. status.json flows in from the bar widget (injected as
// `status`); hist.json is read ONLY while the panel is open (on open, when
// the daemon publishes a status, and every 2 s as the fallback), from the
// daemon's state dir as the bar widget resolved it.
Panel {
  id: root
  moduleName: "io.github.nulluserid.dishy"
  ipcTarget: "dishy"
  manageIpc: false

  property var anchorItem: null
  property var hostWidget: null
  property var status: null
  readonly property var barIdentity: hostWidget || root

  readonly property var popupColors: Commons.Color.popups
  readonly property var styleFont: Style.font
  readonly property var styleSpacing: Style.spacing
  readonly property var barObj: root.bar

  readonly property color fg: root.barForeground
  readonly property color panelBg: root.popupColors.background.a > 0.05
    ? root.popupColors.background : Commons.Color.background
  readonly property bool lightSurface: Model.isLightRgb(panelBg.r, panelBg.g, panelBg.b)
  // Alpha-based dimming works symmetrically on dark and light themes (whereas
  // Qt.darker(fg, 1.4) makes dark text on light themes darker/stronger).
  readonly property color dim: Qt.rgba(root.fg.r, root.fg.g, root.fg.b, root.lightSurface ? 0.68 : 0.62)
  // Contrast-adaptive semantic status colors (>= 4.6:1 WCAG AA against panelBg).
  readonly property color okColor: Model.adaptiveStatusColor(
    "ok", panelBg.r, panelBg.g, panelBg.b, Commons.Color.accent.hslSaturation)
  readonly property color warnColor: Model.adaptiveStatusColor(
    "warn", panelBg.r, panelBg.g, panelBg.b, Commons.Color.accent.hslSaturation)
  // The up-link series and its header value: the foreground at 55 %, beside
  // the accent-coloured downlink. It was amber, which is the attention colour.
  readonly property color upColor: Qt.rgba(root.fg.r, root.fg.g, root.fg.b, 0.55)
  readonly property string fontFamily: root.barObj ? root.barObj.fontFamily : root.styleFont.family
  // The daemon's state dir as the bar widget resolved it (it follows the
  // daemon: XDG_STATE_HOME, else ~/.local/state, then the runtime-dir symlink
  // once the daemon has published it). A binding, not a constant: a late
  // switch in the bar widget rebinds histFile/dayFile with it.
  readonly property string stateDir: root.hostWidget ? root.hostWidget.stateDir
    : Model.stateDirFor(Quickshell.env("XDG_STATE_HOME"), Quickshell.env("HOME"))
  readonly property string binPath: decodeURIComponent(
    Qt.resolvedUrl("backend/bin/starlinkd").toString().replace(/^file:\/\//, ""))

  // Also expire a snapshot on the panel clock when the bar interval is long.
  property real panelNowS: Date.now() / 1000
  readonly property real nowS: Math.max(panelNowS, status ? status.nowS || 0 : 0)
  readonly property var s: Model.snapshot(status ? status.statusData : null, nowS)
  readonly property bool hasData: !!s
  readonly property var live: Model.liveValues(s)
  readonly property var usage: Model.usageFor(s, nowS)
  readonly property var avail: s && s.avail && Model.localDate(s.ts) === Model.localDate(nowS) ? s.avail : {}
  readonly property var obs: s && s.ok && s.obs ? s.obs : {}
  readonly property string level: s && s.ok ? Model.level(s) : "none"
  readonly property string watch: s ? JSON.stringify([stateDir, s.watchId, s.dish.id]) : ""
  readonly property bool canControl: !!(s && s.ok && !Model.isOffNetwork(s))
  readonly property string guard: canControl && usage && Model.token(usage.resetGuard) ? usage.resetGuard : ""
  onCanControlChanged: if (!canControl) disarm()
  onWatchChanged: {
    clearWatch()
    if (opened) refreshRecentOutages()
  }
  onGuardChanged: if (armedAction === "reset-usage") disarm()
  onSChanged: if (opened) refreshRecentOutages()
  // good/warn: contrast-adaptive okColor / warnColor; bad: the palette's urgent;
  // none: the palette's muted with its colour taken out. Muted itself is a
  // tinted blue on some themes, a step from the accent — not the grey the
  // no-data dot is meant to be.
  readonly property color stateColor: level === "good" ? root.okColor
    : level === "warn" ? root.warnColor
    : level === "bad" ? Commons.Color.urgent
    : Qt.hsla(0, 0, Commons.Color.muted.hslLightness, 1)
  // The header's alert row, as chips: the alert labels that fit beside the
  // title, "+N more" for the rest, then the update notice (Model.fitChips).
  // Measured with the chip's own font, so what it counts as fitting is what
  // the chips draw; the room is the header less the glyph and the title.
  readonly property var alertChips: Model.fitChips(
    Model.allAlertLabels(s && s.ok ? s : null), Model.updateNotice(s && s.ok ? s : null),
    function(text) { return chipFont.advanceWidth(text) },
    header.width - (heroGlyph.width + Style.space(14) + heroTitle.implicitWidth) - Style.space(10),
    root.styleSpacing.sm, Style.space(6))

  FontMetrics {
    id: chipFont
    font.family: root.fontFamily
    font.pixelSize: root.styleFont.bodySmall
  }

  // Measure both labels with the shell's own padding so arming never
  // changes the pointer target or pushes a button onto a second line.
  Button {
    id: confirmProbe
    visible: false
    text: "Confirm?"
    fontSize: root.styleFont.bodySmall
    fontFamily: root.fontFamily
    bordered: true
  }
  Button {
    id: resetProbe
    visible: false
    text: "Clear prior days"
    fontSize: root.styleFont.bodySmall
    fontFamily: root.fontFamily
    bordered: true
  }

  property var recentOutages: []
  function refreshRecentOutages() {
    var next = Model.recentOutages(root.s ? root.s.outages : null, root.nowS)
    if (!Model.sameOutages(root.recentOutages, next)) {
      root.hoveredOutage = null
      root.recentOutages = next
    }
  }

  // hist.json: parsed only while open; null = unreadable, oversize or
  // malformed.
  // map is its obstruction map after Model.validMap (null when absent or
  // rejected). It is replaced only when the content differs, so the Canvas
  // repaints on a real change — the daemon refreshes the map every 60 s —
  // and not on every 2 s reload, whose parse yields a fresh, identical array.
  property var h: null
  property var map: null
  // Runs only inside a refresh, right after the status reread it pairs with
  // (refreshOpen). The daemon renames history over before status, so a
  // publication is a consistent pair by the time its status is read. The bar
  // can still be a tick out of phase with the daemon — a status read that
  // lands between the two renames — and a mismatch is retried on the next
  // refresh; never loop over either file.
  function reloadHist() {
    if (!root.opened) return
    if (!root.s || !root.s.histRevision || !root.s.sampleTs) {
      root.h = null
      root.map = null
      return
    }
    if (Model.matchesHist(root.h, root.s)) return
    var candidate = null
    try {
      histFile.reload()
      // Bounded and shape-checked: the dish endpoint behind this file is
      // unauthenticated, so one past the daemon's contract size is dropped
      // before the parse and one whose series are not the ring's is dropped
      // after it — both as unreadable, so the loops over h scale with the
      // ring, never with the file.
      const file = Model.parseBounded(histFile.text(), Model.MAX_HIST_CHARS)
      candidate = Model.validHist(file, root.s)
    } catch (e) { }
    // During publication a newer file can precede its status. Leave a
    // previously matched, dated chart in place until the next normal tick.
    if (!candidate && root.h && root.h.watchId === root.s.watchId
        && root.h.histRevision < root.s.histRevision && root.h.ts <= root.s.sampleTs) return
    root.h = candidate
    var next = Model.validMap(root.h ? root.h.map : null)
    if (!Model.sameMap(root.map, next)) root.map = next
  }

  // day-YYYYMMDD.json: per-minute day aggregates, read only while open;
  // null = missing, unreadable, oversize, or not a day file of the day
  // asked for (Model.validDay) — then that day reads as no data.
  // A trailing day may span three local dates just after a short DST day.
  property var dayData: null
  property var olderDayData: null
  // Yesterday's file, parsed once per path. The daemon writes its final
  // version — the last minute closed out — on its first sample after
  // midnight, up to a minute later with the panel closed. So it is read on
  // a path change (the opening tick, a dish switch, midnight) and again
  // while the day is under two minutes old, and kept the rest of the day:
  // a 2 s reload parses one day file, not two.
  property var prevDayData: null
  property string prevDayLoadedPath: ""
  // Each day's two names: the stamp in its file name, and the `date` its
  // file must carry. reloadDay takes both days from one clock reading;
  // yesterday is one calendar day back (Model.dateOffset), which is not
  // always 24 hours back.
  property string dayStamp: Qt.formatDateTime(new Date(), "yyyyMMdd")
  property string dayIso: Qt.formatDateTime(new Date(), "yyyy-MM-dd")
  property string prevDayStamp: Qt.formatDateTime(Model.dateOffset(new Date(), -1), "yyyyMMdd")
  property string prevDayIso: Qt.formatDateTime(Model.dateOffset(new Date(), -1), "yyyy-MM-dd")
  readonly property string dayBase: {
    return root.s ? root.stateDir + "/dishes/" + root.s.dish.dir + "/day-" : ""
  }
  readonly property string dayPath: root.dayBase === "" ? "" : root.dayBase + root.dayStamp + ".json"
  readonly property string prevDayPath: root.dayBase === "" ? "" : root.dayBase + root.prevDayStamp + ".json"
  // One day file as the plot reads it, or null. Bounded and shape-checked:
  // one past its ceiling is dropped before the parse, and one whose minutes
  // are not a day's — or whose date is not the day asked for — after it;
  // both as missing, so the loops over it scale with the day, never with
  // the file.
  function readDay(file, iso) {
    try {
      file.reload()
      return Model.validDay(Model.parseBounded(file.text(), Model.MAX_DAY_CHARS), iso)
    } catch (e) {
      return null
    }
  }
  function reloadDay() {
    // One clock reading names today, yesterday and the window's last
    // minute: separate ones could straddle a midnight between naming a
    // file and indexing into it.
    if (!root.s) return
    var now = new Date(root.panelNowS * 1000)
    var yesterday = Model.dateOffset(now, -1)
    root.dayStamp = Qt.formatDateTime(now, "yyyyMMdd")
    root.dayIso = Qt.formatDateTime(now, "yyyy-MM-dd")
    root.prevDayStamp = Qt.formatDateTime(yesterday, "yyyyMMdd")
    root.prevDayIso = Qt.formatDateTime(yesterday, "yyyy-MM-dd")
    var cur = now.getHours() * 60 + now.getMinutes()
    // Yesterday: read when its path is new to the panel, or while the day
    // is under two minutes old; with no path there is nothing to keep.
    var prevPath = root.prevDayPath
    var firstDate = Model.localDate(root.panelNowS - 1439 * 60)
    if (firstDate !== root.dayIso && firstDate !== root.prevDayIso) {
      if (!root.olderDayData || root.olderDayData.date !== firstDate) {
        olderDayFile.path = root.dayBase + firstDate.replace(/-/g, "") + ".json"
        root.olderDayData = root.readDay(olderDayFile, firstDate)
      }
    } else root.olderDayData = null
    if (prevPath === "" || root.prevDayLoadedPath !== prevPath || cur < 2) {
      root.prevDayData = prevPath !== "" ? root.readDay(prevDayFile, root.prevDayIso) : null
      root.prevDayLoadedPath = prevPath
    }
    root.dayData = root.dayPath !== "" ? root.readDay(dayFile, root.dayIso) : null
    var next = Model.rolling24h(root.prevDayData, root.dayData, root.panelNowS, root.olderDayData)
    if (!Model.sameSeries(root.daySeries, next.values)) root.daySeries = next.values
    if (!Model.sameSeries(root.dayDropSeries, next.drops)) root.dayDropSeries = next.drops
    root.daySamples = next.samples
  }

  // The last 24 hours of typical downlink, one entry per minute with "now"
  // at the right end (Model.rolling24h); null is a gap — a minute without
  // data, or a day file that is missing. It is replaced only when its
  // content differs (Model.sameSeries): the Canvas repaints on a real
  // change — the daemon's write of the minute in progress, the window
  // sliding at a minute boundary — and not on every 2 s reload, whose
  // parse yields a fresh, identical series.
  property var daySeries: []
  property var dayDropSeries: []
  property int daySamples: 0

  // Shared chart-well surface tokens derived from the active foreground so
  // every graph shares the same subtle recessed frame on dark and light themes.
  readonly property color plotBg: Qt.rgba(root.fg.r, root.fg.g, root.fg.b, 0.035)
  readonly property color plotBorder: Qt.rgba(root.fg.r, root.fg.g, root.fg.b, 0.13)
  readonly property color plotScaleColor: Qt.rgba(root.fg.r, root.fg.g, root.fg.b, 0.45)
  readonly property int plotRadius: Math.min(Style.cornerRadius, Style.space(4))

  // The window's average and peak, for the section's value line.
  readonly property var dayStats: Model.seriesStats(root.daySeries)
  readonly property var dayGuides: root.dayStats && root.dayStats.avg !== null
    ? [{ value: root.dayStats.avg, color: String(root.fg), alpha: 0.45 }]
    : []

  // Dish controls (dial-on-demand CLI). Each button needs an inline
  // two-step confirm before anything is spawned; nothing auto-fires.
  property var hoveredOutage: null
  property string armedAction: ""
  property string armedGuard: ""
  property var activeCtl: null
  readonly property bool ctlBusy: activeCtl !== null
  property bool ctlFailed: false
  property string ctlResult: ""

  function disarm() {
    root.armedAction = ""
    root.armedGuard = ""
  }

  function clearWatch() {
    root.disarm()
    root.ctlResult = ""
    if (root.activeCtl) root.activeCtl.obsolete = true
    root.hoveredOutage = null
    root.recentOutages = []
    root.h = null
    root.map = null
    root.refreshedFor = null
    root.dayData = null
    root.prevDayData = null
    root.prevDayLoadedPath = ""
    root.olderDayData = null
    root.daySeries = []
    root.dayDropSeries = []
    root.daySamples = 0
  }

  function refreshStatus() {
    if (root.hostWidget) root.hostWidget.refreshStatus()
    root.panelNowS = Date.now() / 1000
  }

  // ---- refresh while open ----
  // The status the last refresh loaded for: source, watch, revision, sample
  // time and poll time. A refresh that meets the same status again — the 2 s
  // tick after a publication it has just displayed — only retries a
  // hist.json that did not match; it does not parse the day file a second
  // time.
  property var refreshedFor: null
  function statusKey() {
    var s = root.s
    return s ? [root.watch, s.histRevision, s.sampleTs, s.ts].join("\n") : ""
  }

  // One guarded refresh while the panel is open. The status reread comes
  // first, through the bar widget's refreshStatus (a read, never a settings
  // push), then what depends on it in the same call: the recent outages, the
  // history matching that status, and the day data. The opening height is not
  // measured again — it was latched on open, and later data scrolls.
  function refreshOpen() {
    if (!root.opened) return
    root.refreshStatus()
    root.refreshRecentOutages()
    var key = root.statusKey()
    var same = key === root.refreshedFor
    root.refreshedFor = key
    root.reloadHist()
    if (!same) root.reloadDay()
  }

  // The daemon published a status.json while the panel is open (the bar
  // widget's watcher raised statusPublished). One publication can raise more
  // than one change signal, so they coalesce into one refresh on the next
  // turn of the event loop, and that refresh belongs to the source and watch
  // it was queued for: it is dropped once the panel has closed, or either
  // has changed.
  property string refreshKey: ""
  function queueRefresh() {
    if (!root.opened) return
    root.refreshKey = root.stateDir + "\n" + root.watch
    Qt.callLater(root.runQueuedRefresh)
  }
  function runQueuedRefresh() {
    var key = root.refreshKey
    root.refreshKey = ""
    if (!root.opened || key !== root.stateDir + "\n" + root.watch) return
    root.refreshOpen()
  }

  Connections {
    target: root.hostWidget
    function onStatusPublished() { root.queueRefresh() }
  }

  function controlClick(action) {
    if (root.ctlBusy || !root.opened) return
    var watch = root.watch
    var confirming = root.armedAction === action
    var reset = action === "reset-usage"
    root.refreshStatus()
    if (!root.opened || !root.canControl || root.watch !== watch || (reset && !root.guard)) return
    if (!confirming) {
      root.ctlResult = ""
      root.armedGuard = reset ? root.guard : ""
      root.armedAction = action
      confirmTimeout.restart()
      return
    }
    if (root.armedAction !== action || (reset && root.guard !== root.armedGuard)) return
    var args = reset ? [root.binPath, "panel", "reset-usage", root.armedGuard] : [root.binPath, action]
    root.disarm()
    root.ctlFailed = false
    root.ctlResult = reset ? "Clearing prior days…" : "Running " + action + "…"
    root.activeCtl = controlProcess.createObject(root, {
      command: args, reset: reset, day: Model.localDate(root.nowS)
    })
    if (!root.activeCtl) {
      root.ctlFailed = true
      root.ctlResult = "Could not start command"
      return
    }
    ctlTimeout.restart()
    root.activeCtl.running = true
  }

  function finishCtl(proc, ok) {
    if (!proc || proc !== root.activeCtl) return
    ctlTimeout.stop()
    root.activeCtl = null
    if (proc.running) proc.signal(9)
    if (root.opened && !proc.obsolete) {
      const watch = root.watch
      root.refreshStatus()
      // CLI exit 0 for reset requires the daemon's commit reply. On a lost
      // reply show the refreshed ledger but never retry or infer success.
      if (root.opened && watch === root.watch && proc.day === Model.localDate(root.nowS)) {
        root.ctlFailed = !ok
        root.ctlResult = proc.reset
          ? (ok ? "Prior days cleared. Today kept." : "Reset unconfirmed. Check All-time.")
          : (ok ? "Done" : (proc.errorText || "Command failed"))
      } else root.ctlResult = ""
    }
    proc.destroy()
  }

  // Panel <-> daemon cadence link: opening the dashboard asks starlinkd for
  // an immediate refresh and opens the fast-poll lease; a 60 s heartbeat
  // keeps the lease alive while open; close returns it to idle at once. The
  // lease itself (90 s) covers a crashed shell (CONTRACT.md "Panel control
  // socket"). Best-effort: errors only mean the daemon runs at idle cadence.
  function notifyPanel(mode) {
    if (ctlLink.running) {
      ctlLink.pending = mode
      return
    }
    ctlLink.pending = ""
    ctlLink.command = [root.binPath, "panel", mode]
    ctlLink.running = true
  }

  onOpenedChanged: {
    root.notifyPanel(root.opened ? "open" : "close")
    if (!root.opened) root.clearWatch()
  }
  Component.onDestruction: {
    if (root.opened) root.notifyPanel("close")
  }

  // Measure bottom-up, including Repeater delegates that were just created.
  // Only the natural opening size is latched. The fitted cap and insets
  // remain bound to KeyboardPanel so a screen change can still clamp it.
  property real openingHeight: 0
  property real openingEvents: 0
  readonly property real eventHeight: recentOutages.length ? outageSection.implicitHeight + dashColumn.spacing : 0
  readonly property bool narrow: dashScroll.width < Style.space(644)
  readonly property int plotExtra: Math.max(0, Math.floor(Math.min(dashScroll.height, openingHeight)
    - openingHeight + openingEvents - eventHeight))
  readonly property int topExtra: Math.floor(plotExtra / (narrow ? 3 : 2))
  readonly property int dayExtra: plotExtra - topExtra * (narrow ? 2 : 1)
  readonly property int scaleUnit: Style.space(100)
  onScaleUnitChanged: if (opened) Qt.callLater(root.measureDashboard)

  function layoutTree(item) {
    for (let i = 0; i < item.children.length; i++) root.layoutTree(item.children[i])
    if (item instanceof Column || item instanceof Row || item instanceof Flow) item.forceLayout()
  }

  function measureDashboard() {
    root.openingEvents = 0
    root.layoutTree(dashColumn)
    root.openingHeight = dashColumn.implicitHeight
    root.openingEvents = root.eventHeight
  }

  function open() {
    if (root.opened) return
    root.refreshStatus()
    if (root.hostWidget && root.hostWidget.autoHide && root.hostWidget.offNetwork) return
    root.refreshRecentOutages()
    root.measureDashboard()
    dashScroll.cancelFlick()
    dashScroll.contentY = 0
    root.controller.show()
  }
  function close() { root.controller.hide() }
  function toggle() { root.opened ? root.close() : root.open() }

  function scrollBy(dy) {
    var max = Math.max(0, dashScroll.contentHeight - dashScroll.height)
    dashScroll.contentY = Math.max(0, Math.min(max, dashScroll.contentY + dy * 80))
  }

  readonly property bool matched: Model.matchesHist(h, s)
  readonly property bool freshPlot: !!(matched && h && s && s.ok && nowS - h.ts <= 30)
  readonly property var latencyP: {
    var lat = root.s && root.s.sampleTs ? root.s.lat5m : null
    var valid = lat && Number.isInteger(lat.samples) && lat.samples > 0 && lat.samples <= 300
    return {
      mean: valid && Model.nonnegative(lat.mean) && lat.mean > 0 ? lat.mean : null,
      p95: valid && Model.nonnegative(lat.p95) && lat.p95 > 0 ? lat.p95 : null
    }
  }
  readonly property var latencyGuides: root.matched && latencyP.mean !== null
    ? [{ value: latencyP.mean, color: String(root.fg), alpha: 0.55 }]
    : []
  // "avg 22 · p95 26 ms": only the stats there are, the unit once.
  readonly property string latencyGuideText: {
    var parts = []
    if (latencyP.mean !== null) parts.push("avg " + Math.round(latencyP.mean))
    if (latencyP.p95 !== null) parts.push("p95 " + Math.round(latencyP.p95))
    return parts.length ? "5m " + parts.join(" · ") + " ms" : "5m —"
  }

  readonly property string dropText: {
    var d = root.s && root.s.sampleTs ? root.s.drop15m : null
    if (!d || !Number.isInteger(d.samples) || d.samples < 1 || d.samples > 900) return "Dish drops —"
    var loss = Model.nonnegative(d.ratio) && d.ratio <= 1 ? Model.fmtPct(d.ratio * 100, 2) : "—"
    var count = Number.isSafeInteger(d.count15m) && d.count15m >= 0 ? d.count15m : "—"
    var duration = Model.nonnegative(d.totalOutageS) && d.totalOutageS <= 900 ? Model.humanDur(d.totalOutageS) : "—"
    return "Dish drops " + loss + " · " + count + " events · " + duration + " out"
  }

  // One shared y-scale for down+up so the two series are comparable, plus
  // 15-minute peaks for the throughput footer beside latency's drop summary.
  readonly property var downPeak15m: Model.peak(h ? h.downMbps : [])
  readonly property var upPeak15m: Model.peak(h ? h.upMbps : [])
  readonly property real throughputMax: Math.max(1, root.downPeak15m || 0, root.upPeak15m || 0)
  readonly property string throughputPeakText: {
    if (root.downPeak15m !== null && root.upPeak15m !== null)
      return "peak ↓" + Model.mbpsText(root.downPeak15m) + " · ↑" + Model.fmtMbps(root.upPeak15m)
    if (root.downPeak15m !== null) return "peak ↓" + Model.fmtMbps(root.downPeak15m)
    if (root.upPeak15m !== null) return "peak ↑" + Model.fmtMbps(root.upPeak15m)
    return ""
  }

  // Whether the dish meters power — hist.json has a sample above zero
  // (Model.hasPower). False hides the Power block and the chart beside it
  // takes the whole row, on an unmetered dish whatever daemon writes the
  // file: one since v1.8.0 publishes nulls, one before it zeros.
  readonly property bool hasPower: Model.hasPower(root.h)

  KeyboardPanel {
    id: panel
    anchorItem: root.anchorItem
    owner: root.barIdentity
    bar: root.bar
    open: root.opened
    centerOnBar: true
    focusTarget: keyCatcher
    contentWidth: panel.fittedContentWidth(Style.space(720))
    contentHeight: panel.fittedContentHeight(root.openingHeight, Style.space(620))
    onContentWidthChanged: if (root.opened) Qt.callLater(root.measureDashboard)

    PanelKeyCatcher {
      id: keyCatcher
      anchors.fill: parent
      onMoveRequested: function(dx, dy) { if (dy !== 0) root.scrollBy(dy) }
      onCloseRequested: root.close()
      onTabRequested: function(direction) { if (root.barObj) root.barObj.switchPanelFrom(root.barIdentity, direction) }
      onTextKey: function(t) { if (t === "q" || t === "Q") root.close() }

      // Dashboard.
      Flickable {
        id: dashScroll
        anchors.fill: parent
        contentWidth: width
        contentHeight: dashColumn.implicitHeight
        clip: true
        boundsBehavior: Flickable.StopAtBounds
        interactive: contentHeight > height
        onContentHeightChanged: {
          if (root.ctlBusy && root.ctlResult) contentY = Math.max(0, contentHeight - height)
          else root.scrollBy(0)
        }
        onHeightChanged: root.scrollBy(0)

        Column {
          id: dashColumn
          width: dashScroll.width
          spacing: Style.space(6)

          // ---- Header: hero (glyph · title · status · identity), alerts at right ----
          Item {
            id: header
            width: parent.width
            implicitHeight: heroLabels.implicitHeight

            Text {
              id: heroGlyph
              anchors.left: parent.left
              anchors.verticalCenter: parent.verticalCenter
              textFormat: Text.PlainText
              text: Model.GLYPH
              color: root.stateColor
              font.family: root.fontFamily
              font.pixelSize: root.styleFont.display
            }

            Column {
              id: heroLabels
              anchors.left: heroGlyph.right
              anchors.leftMargin: Style.space(14)
              anchors.right: parent.right
              anchors.verticalCenter: parent.verticalCenter
              spacing: Style.space(2)

              // As tall as an alert chip whether or not one is showing, so
              // the bands below never move when alerts set or clear.
              Item {
                width: parent.width
                implicitHeight: Math.max(heroTitle.implicitHeight, heroIdentity.implicitHeight + Style.space(6))

                Text {
                  id: heroTitle
                  anchors.left: parent.left
                  anchors.verticalCenter: parent.verticalCenter
                  textFormat: Text.PlainText
                  text: "Starlink"
                  elide: Text.ElideRight
                  width: Math.max(0, Math.min(implicitWidth, parent.width - alertRow.width - Style.space(10)))
                  color: root.fg
                  font.family: root.fontFamily
                  font.pixelSize: root.styleFont.title
                  font.bold: true
                }

                // One line that never wraps: the alerts that fit beside the
                // title, "+N more" for the rest, then the update notice.
                Row {
                  id: alertRow
                  anchors.right: parent.right
                  anchors.verticalCenter: parent.verticalCenter
                  spacing: root.styleSpacing.sm

                  Repeater {
                    model: root.alertChips

                    Rectangle {
                      id: alertChip
                      required property string modelData
                      width: Math.min(chipFont.advanceWidth(alertChip.modelData) + 2 * Style.space(6),
                                      Math.max(0, heroLabels.width - heroTitle.implicitWidth - Style.space(10)))
                      implicitHeight: chipLabel.implicitHeight + Style.space(6)
                      radius: height / 2
                      color: Qt.rgba(root.warnColor.r, root.warnColor.g, root.warnColor.b, root.lightSurface ? 0.12 : 0.14)
                      border.width: 1
                      border.color: Qt.rgba(root.warnColor.r, root.warnColor.g, root.warnColor.b, root.lightSurface ? 0.65 : 0.85)

                      Text {
                        id: chipLabel
                        anchors.fill: parent
                        anchors.leftMargin: Style.space(6)
                        anchors.rightMargin: Style.space(6)
                        horizontalAlignment: Text.AlignHCenter
                        verticalAlignment: Text.AlignVCenter
                        textFormat: Text.PlainText
                        text: alertChip.modelData
                        elide: Text.ElideRight
                        maximumLineCount: 1
                        color: root.warnColor
                        font.family: root.fontFamily
                        font.pixelSize: root.styleFont.bodySmall
                      }
                    }
                  }
                }
              }

              Text {
                width: parent.width
                textFormat: Text.PlainText
                text: root.hasData ? Model.headerSegments(root.s).join(" · ").toUpperCase()
                  : "Waiting for starlinkd data…"
                elide: Text.ElideRight
                color: root.dim
                font.family: root.fontFamily
                font.pixelSize: root.styleFont.caption
                font.bold: true
                font.letterSpacing: 1.2
              }

              Text {
                id: heroIdentity
                width: parent.width
                text: root.s && root.s.dish
                  ? Model.sampleLabel(root.h ? root.h.ts : root.s.sampleTs, root.nowS) + " · "
                    + String(root.s.dish.id || "").substring(0, 8) + " · " + (root.s.dish.hw || "—")
                    + " · " + String(root.s.dish.sw || "—").split(".").slice(0, 3).join(".")
                  : "—"
                textFormat: Text.PlainText
                maximumLineCount: 1
                elide: Text.ElideRight
                color: root.dim
                font.family: root.fontFamily
                font.pixelSize: root.styleFont.bodySmall
              }
            }
          }

          // ---- Graph grid (two columns, 80s-readout dense) ----
          // Each plot spans at least its unit's floor and auto-scales for
          // peaks above it: 50 ms of latency; 100 Mbps of downlink, the order
          // of a healthy Starlink link, so an idle one sits low instead of
          // filling the plot; over the last 24 hours 100 Mbps; and 60 W.
          Flow {
            width: parent.width
            spacing: Style.space(14)

            // Latency: framed plot with integrated drop strip + drops footer.
            Column {
              width: root.narrow ? parent.width : (parent.width - parent.spacing) / 2
              spacing: Style.space(3)

              Item {
                width: parent.width
                height: Math.max(latTitle.implicitHeight, latGuides.implicitHeight, latValue.implicitHeight)

                PanelSectionHeader {
                  id: latTitle
                  text: "Latency"
                  foreground: root.fg
                  fontFamily: root.fontFamily
                  anchors.left: parent.left
                }

                Text {
                  id: latGuides
                  anchors.left: latTitle.right
                  anchors.leftMargin: Style.space(8)
                  anchors.baseline: latTitle.baseline
                  anchors.right: latValue.left
                  anchors.rightMargin: Style.space(4)
                  elide: Text.ElideRight
                  textFormat: Text.PlainText
                  text: root.latencyGuideText
                  color: root.dim
                  font.family: root.fontFamily
                  font.pixelSize: root.styleFont.caption
                }

                Text {
                  id: latValue
                  anchors.right: parent.right
                  anchors.baseline: latTitle.baseline
                  text: Model.fmtMs(root.live.latencyMs)
                  textFormat: Text.PlainText
                  color: root.fg
                  font.family: root.fontFamily
                  font.pixelSize: root.styleFont.body
                  font.bold: true
                }
              }

              Rectangle {
                width: parent.width
                height: Style.space(54) + root.topExtra
                radius: root.plotRadius
                color: root.plotBg
                border.width: 1
                border.color: root.plotBorder
                clip: true

                Sparkline {
                  id: latPlot
                  anchors.top: parent.top
                  anchors.left: parent.left
                  anchors.right: parent.right
                  anchors.bottom: dropDivider.top
                  anchors.margins: 1
                  anchors.bottomMargin: 0
                  mode: "envelope"
                  bars: root.h ? Model.clockBucketStats(root.h.latencyMs, root.h.ts, root.h.intervalS, 8) : []
                  guides: root.latencyGuides
                  autoScale: true
                  maxValue: 50
                  lineColor: Commons.Color.accent
                  lineW: 1.55
                  showGrid: true
                  gridColumns: 3
                  gridColor: root.fg
                  showLiveDot: root.freshPlot
                  padX: 3
                }

                PlotScaleLabel {
                  text: Math.round(latPlot.effectiveMax) + " ms"
                }

                Rectangle {
                  visible: heatStrip.linkedIdx >= 0 && heatStrip.cells && heatStrip.cells.length > 0
                  anchors.top: latPlot.top
                  anchors.bottom: dropDivider.top
                  x: 1 + Math.round((heatStrip.linkedIdx + 0.5) * (heatStrip.width / Math.max(1, heatStrip.cells ? heatStrip.cells.length : 1)))
                  width: 1
                  color: root.hoveredOutage && root.hoveredOutage.local ? root.dim : Commons.Color.urgent
                  z: 1
                }

                Rectangle {
                  id: dropDivider
                  anchors.left: parent.left
                  anchors.right: parent.right
                  anchors.bottom: heatStrip.top
                  anchors.leftMargin: 1
                  anchors.rightMargin: 1
                  height: 1
                  color: Qt.rgba(root.fg.r, root.fg.g, root.fg.b, 0.10)
                }

                LatencyHeatStrip {
                  id: heatStrip
                  anchors.left: parent.left
                  anchors.right: parent.right
                  anchors.bottom: parent.bottom
                  anchors.margins: 1
                  anchors.topMargin: 0
                  height: Style.space(6)
                  cells: root.h ? Model.clockLatencyHeat(root.h.latencyMs, root.h.dropRate, root.recentOutages, root.h.ts, root.h.intervalS, 8) : []
                  linkedRange: root.hoveredOutage
                }
              }

              Item {
                width: parent.width
                height: Math.max(latFooterLeft.implicitHeight, latFooterRight.implicitHeight)

                Text {
                  id: latFooterLeft
                  anchors.left: parent.left
                  width: Math.max(0, parent.width - latFooterRight.implicitWidth - Style.space(6))
                  text: root.dropText
                  textFormat: Text.PlainText
                  elide: Text.ElideRight
                  color: root.dim
                  font.family: root.fontFamily
                  font.pixelSize: root.styleFont.caption
                }

                Text {
                  id: latFooterRight
                  anchors.right: parent.right
                  anchors.baseline: latFooterLeft.baseline
                  text: "15m"
                  textFormat: Text.PlainText
                  color: root.dim
                  font.family: root.fontFamily
                  font.pixelSize: root.styleFont.caption
                }
              }
            }

            // Throughput: down (fill) + up (line), keyed by colour in the header.
            Column {
              width: root.narrow ? parent.width : (parent.width - parent.spacing) / 2
              spacing: Style.space(3)

              Item {
                width: parent.width
                height: Math.max(thrTitle.implicitHeight, thrDown.implicitHeight, thrUp.implicitHeight)

                PanelSectionHeader {
                  id: thrTitle
                  text: "Throughput"
                  foreground: root.fg
                  fontFamily: root.fontFamily
                  anchors.left: parent.left
                }

                // The two series differ by colour alone, so each value is
                // printed in its own series' colour. Siblings of the title,
                // so each can sit on its baseline.
                Text {
                  id: thrUp
                  anchors.right: parent.right
                  anchors.baseline: thrTitle.baseline
                  textFormat: Text.PlainText
                  text: "↑" + Model.fmtMbps(root.live.upMbps)
                  width: Math.max(0, Math.min(implicitWidth, (parent.width - thrTitle.width - Style.space(12)) / 2))
                  elide: Text.ElideRight
                  color: root.upColor
                  font.family: root.fontFamily
                  font.pixelSize: root.styleFont.body
                  font.bold: true
                }

                Text {
                  id: thrDown
                  anchors.right: thrUp.left
                  anchors.rightMargin: Style.space(6)
                  anchors.baseline: thrTitle.baseline
                  textFormat: Text.PlainText
                  text: "↓" + Model.fmtMbps(root.live.downMbps)
                  width: Math.max(0, Math.min(implicitWidth, parent.width - thrTitle.width - thrUp.width - Style.space(12)))
                  elide: Text.ElideRight
                  color: Commons.Color.accent
                  font.family: root.fontFamily
                  font.pixelSize: root.styleFont.body
                  font.bold: true
                }
              }

              Rectangle {
                width: parent.width
                height: Style.space(54) + root.topExtra
                radius: root.plotRadius
                color: root.plotBg
                border.width: 1
                border.color: root.plotBorder
                clip: true

                Sparkline {
                  id: downPlot
                  anchors.fill: parent
                  anchors.margins: 1
                  mode: "envelope"
                  bars: root.h ? Model.clockBucketStats(root.h.downMbps, root.h.ts, root.h.intervalS, 8) : []
                  maxValue: Math.max(root.throughputMax, 100)
                  lineColor: Commons.Color.accent
                  lineW: 1.55
                  showGrid: true
                  gridColumns: 3
                  gridColor: root.fg
                  showLiveDot: root.freshPlot
                  padX: 3
                }

                Sparkline {
                  anchors.fill: parent
                  anchors.margins: 1
                  values: root.h ? Model.bucketAvgs(Model.clockBucketStats(root.h.upMbps, root.h.ts, root.h.intervalS, 8)) : []
                  maxValue: Math.max(root.throughputMax, 100)
                  lineColor: root.upColor
                  lineW: 1.15
                  area: false
                  showGrid: false
                  showLiveDot: false
                  padX: 3
                }

                PlotScaleLabel {
                  text: Math.round(downPlot.effectiveMax) + " Mbps"
                }
              }

              Item {
                width: parent.width
                height: Math.max(thrFooterLeft.implicitHeight, thrFooterRight.implicitHeight)

                Text {
                  id: thrFooterLeft
                  anchors.left: parent.left
                  width: Math.max(0, parent.width - thrFooterRight.implicitWidth - Style.space(6))
                  text: root.throughputPeakText || "peak —"
                  textFormat: Text.PlainText
                  elide: Text.ElideRight
                  color: root.dim
                  font.family: root.fontFamily
                  font.pixelSize: root.styleFont.caption
                }

                Text {
                  id: thrFooterRight
                  anchors.right: parent.right
                  anchors.baseline: thrFooterLeft.baseline
                  text: "15m"
                  textFormat: Text.PlainText
                  color: root.dim
                  font.family: root.fontFamily
                  font.pixelSize: root.styleFont.caption
                }
              }
            }
          }

          // ---- Last 24h | Power grid ----
          Flow {
            width: parent.width
            spacing: Style.space(14)

            GraphSection {
              readonly property int dayBins: width > Style.space(420) ? 96 : 48
              width: root.hasPower && !root.narrow ? (parent.width - parent.spacing) / 2 : parent.width
              title: "Last 24h"
              // The window's average and peak (Model.fmtDaySummary), or a
              // dash. The live rate is the throughput header's, not here too.
              valueText: Model.fmtDaySummary(root.dayStats)
              mode: "envelope"
              bars: Model.bucketDaySeries(root.daySeries, root.dayDropSeries, dayBins)
              outageStrip: Model.dayOutageBins(
                root.dayDropSeries, root.recentOutages, root.panelNowS, dayBins)
              linkedRange: root.hoveredOutage
              guides: root.dayGuides
              autoScale: true
              maxValue: 100
              plotHeight: 50
              extraHeight: root.dayExtra
              gridColumns: 4
              scaleUnit: "Mbps"
              emptyText: !root.daySamples ? "No data" : root.dayStats.peak === null ? "No active traffic" : ""
              axisTicks: root.hasPower
                ? ["-24h", "-12h", "now"]
                : ["-24h", "-18h", "-12h", "-6h", "now"]
            }

            GraphSection {
              visible: root.hasPower
              width: root.narrow ? parent.width : (parent.width - parent.spacing) / 2
              title: "Power"
              // Status's own reading (Model.livePowerW), not the chart's: the
              // bar reads status on its own timer, so the chart trails by a
              // revision between reads and valid watts must not blank until
              // it catches up. Above zero only: an unmetered dish is a dash,
              // never "0.0 W" (v1.8.0 omits live.powerW; a v1.7.0 daemon
              // wrote 0).
              valueText: Model.fmtW(Model.livePowerW(root.s, root.nowS))
              series: Model.decimate(root.h ? root.h.powerW : [], Math.max(1, width))
              autoScale: true
              maxValue: 60
              plotHeight: 50
              extraHeight: root.narrow ? 0 : root.dayExtra
              area: true
              // The live dot follows the number's rule: a missing latest sample
              // (a firmware gap) is no current reading, and the chart must not
              // mark an earlier or averaged one as live beside the dash. The
              // line itself stays, gaps included.
              showLiveDot: root.freshPlot && Model.livePowerW(root.s, root.nowS) !== null
              gridColumns: 3
              scaleUnit: "W"
              axisTicks: ["-15m", "-10m", "-5m", root.h ? Model.fmtClock(root.h.ts, true) : "—"]
            }
          }

          // ---- Outages (compact; newest first) ----
          Column {
            id: outageSection
            width: parent.width
            spacing: Style.space(2)
            visible: root.recentOutages.length > 0

            Row {
              width: parent.width
              spacing: Style.space(6)

              PanelSectionHeader {
                id: outTitle
                text: "Outages"
                foreground: root.fg
                fontFamily: root.fontFamily
              }

              Text {
                anchors.baseline: outTitle.baseline
                text: Math.min(root.recentOutages.length, 6) + " of " + root.recentOutages.length + " · 24h"
                textFormat: Text.PlainText
                color: root.dim
                font.family: root.fontFamily
                font.pixelSize: root.styleFont.bodySmall
              }
            }

            TextMetrics {
              id: outCauseMetrics
              font.family: root.fontFamily
              font.pixelSize: root.styleFont.bodySmall
              text: {
                var list = root.recentOutages.slice(0, 6)
                var longest = ""
                for (let i = 0; i < list.length; i++) {
                  const lbl = String(list[i].label || "")
                  if (lbl.length > longest.length) longest = lbl
                }
                return longest
              }
            }

            TextMetrics {
              id: outAgoMetrics
              font.family: root.fontFamily
              font.pixelSize: root.styleFont.bodySmall
              text: {
                var list = root.recentOutages.slice(0, 6)
                var ref = root.panelNowS
                var longest = ""
                for (let i = 0; i < list.length; i++) {
                  const s = Model.agoText(list[i].start, ref)
                  if (s.length > longest.length) longest = s
                }
                return longest
              }
            }

            TextMetrics {
              id: outDurMetrics
              font.family: root.fontFamily
              font.pixelSize: root.styleFont.bodySmall
              text: {
                var list = root.recentOutages.slice(0, 6)
                var longest = ""
                for (let i = 0; i < list.length; i++) {
                  const s = Model.humanDur(list[i].durS) + (list[i].ongoing ? " ongoing" : "")
                  if (s.length > longest.length) longest = s
                }
                return longest
              }
            }

            Repeater {
              model: root.recentOutages.slice(0, 6)

              Rectangle {
                id: outRow
                required property var modelData
                readonly property real refNow: root.panelNowS
                readonly property real colGap: Style.space(root.narrow ? 5 : 16)
                readonly property real agoW: Math.ceil(outAgoMetrics.advanceWidth) + Style.space(2)
                readonly property real durW: Math.ceil(outDurMetrics.advanceWidth) + Style.space(2)
                readonly property real causeW: Math.min(
                  Math.ceil(outCauseMetrics.advanceWidth) + Style.space(2),
                  Math.max(0, parent.width - agoW - durW - colGap * 2 - Style.space(23)))
                width: Math.min(parent.width, Style.space(23) + causeW + colGap * 2 + agoW + durW)
                implicitHeight: outCause.implicitHeight + Style.space(2)
                radius: Math.min(Style.cornerRadius, Style.space(3))
                color: outHover.containsMouse
                  ? Style.hoverFillFor(root.fg, Commons.Color.accent, Commons.Color.urgent)
                  : "transparent"

                Rectangle {
                  id: outDot
                  anchors.left: parent.left
                  anchors.leftMargin: Style.space(4)
                  anchors.verticalCenter: parent.verticalCenter
                  width: Style.space(5)
                  height: width
                  radius: width / 2
                  color: outRow.modelData.local
                    ? Qt.rgba(root.fg.r, root.fg.g, root.fg.b, 0.36)
                    : Qt.rgba(Commons.Color.urgent.r, Commons.Color.urgent.g, Commons.Color.urgent.b, 0.90)
                }

                Text {
                  id: outCause
                  anchors.left: outDot.right
                  anchors.leftMargin: Style.space(8)
                  anchors.verticalCenter: parent.verticalCenter
                  width: outRow.causeW
                  text: outRow.modelData.label
                  textFormat: Text.PlainText
                  elide: Text.ElideRight
                  color: root.fg
                  font.family: root.fontFamily
                  font.pixelSize: root.styleFont.bodySmall
                }

                Text {
                  id: outAgo
                  anchors.left: outCause.right
                  anchors.leftMargin: outRow.colGap
                  anchors.baseline: outCause.baseline
                  width: outRow.agoW
                  horizontalAlignment: Text.AlignRight
                  text: Model.agoText(outRow.modelData.start, outRow.refNow)
                  textFormat: Text.PlainText
                  color: root.dim
                  font.family: root.fontFamily
                  font.pixelSize: root.styleFont.bodySmall
                }

                Text {
                  id: outDur
                  anchors.left: outAgo.right
                  anchors.leftMargin: outRow.colGap
                  anchors.baseline: outCause.baseline
                  width: outRow.durW
                  horizontalAlignment: Text.AlignLeft
                  text: Model.humanDur(outRow.modelData.durS) + (outRow.modelData.ongoing ? " ongoing" : "")
                  textFormat: Text.PlainText
                  color: root.fg
                  font.family: root.fontFamily
                  font.pixelSize: root.styleFont.bodySmall
                }

                MouseArea {
                  id: outHover
                  anchors.fill: parent
                  hoverEnabled: true
                  acceptedButtons: Qt.NoButton
                  onEntered: root.hoveredOutage = outRow.modelData
                  onExited: {
                    if (root.hoveredOutage && root.hoveredOutage.start === outRow.modelData.start)
                      root.hoveredOutage = null
                  }
                }
                PanelToolTip {
                  visible: root.opened && outHover.containsMouse
                  fontFamily: root.fontFamily
                  width: Math.min(implicitWidth, dashScroll.width)
                  text: Model.plain(outRow.modelData.label) + " · " + Model.fmtClock(outRow.modelData.start, true)
                    + "–" + Model.fmtClock(outRow.modelData.end, true)
                    + (outRow.modelData.local ? "\nObserved here; not a confirmed dish outage." : "\nReported by this dish.")
                }
              }
            }
          }

          // ---- Obstruction | Connection side by side ----
          Flow {
            width: parent.width
            spacing: Style.space(10)

            Column {
              width: root.narrow ? parent.width : parent.width * 0.55 - parent.spacing / 2
              spacing: Style.space(3)

              PanelSectionHeader {
                text: "Obstruction"
                foreground: root.fg
                fontFamily: root.fontFamily
              }

              Row {
                width: parent.width
                spacing: Style.space(8)

                ObsMap {
                  id: obsMapPlot
                  anchors.verticalCenter: parent.verticalCenter
                  width: Style.space(84)
                  height: Style.space(84)
                  snr: root.map ? root.map.snr : []
                  rows: root.map ? root.map.rows : 0
                  cols: root.map ? root.map.cols : 0
                  maxThetaDeg: root.map ? root.map.maxThetaDeg : 90
                  baseColor: root.fg
                }

                Column {
                  anchors.verticalCenter: parent.verticalCenter
                  width: parent.width - obsMapPlot.width - parent.spacing
                  spacing: 0

                  Repeater {
                    model: [
                      { label: "Obstructed", value: Model.nonnegative(root.obs.fraction) && root.obs.fraction <= 1 ? Model.fmtPct(root.obs.fraction * 100, 2) : "—" },
                      { label: "Time obstructed", value: Model.nonnegative(root.obs.timeObstructedS) ? Model.humanDur(root.obs.timeObstructedS) : "—" },
                      { label: "Valid for", value: Model.nonnegative(root.obs.validS) ? Model.humanDur(root.obs.validS) : "—" },
                      { label: "Field of view", value: root.map ? "θ ≤ " + root.map.maxThetaDeg + "°" : "—" }
                    ]

                    KVRow {
                      required property var modelData
                      small: true
                      label: modelData.label
                      value: modelData.value
                    }
                  }
                }
              }
            }

            Column {
              width: root.narrow ? parent.width : parent.width * 0.45 - parent.spacing / 2
              spacing: Style.space(3)

              PanelSectionHeader {
                text: "Connection"
                foreground: root.fg
                fontFamily: root.fontFamily
              }

              Column {
                width: parent.width
                spacing: 0

                KVRow {
                  small: true
                  label: "IP"
                  value: root.hasData && root.s.geo ? String(root.s.geo.ip || "—") : "—"
                }
                KVRow {
                  small: true
                  label: "Exit"
                  value: root.hasData && root.s.geo ? (Model.geoPlace(root.s.geo) || "—") : "—"
                }
                KVRow {
                  small: true
                  label: "Carrier"
                  value: root.hasData && root.s.geo
                    ? (root.s.geo.org ? String(root.s.geo.org) : "—") + (root.s.geo.asn ? " (" + root.s.geo.asn + ")" : "")
                    : "—"
                }

                Text {
                  width: parent.width
                  text: root.hasData && root.s.geo ? "approximate egress" : "no egress data yet"
                  textFormat: Text.PlainText
                  elide: Text.ElideRight
                  color: root.dim
                  font.family: root.fontFamily
                  font.pixelSize: root.styleFont.bodySmall
                }
              }

            }
          }

          // ---- Usage / availability grid ----
          Flow {
            width: parent.width
            spacing: Style.space(8)

            UsageCell {
              width: root.narrow ? parent.width : Math.floor((parent.width - 2 * parent.spacing) * 0.28)
              label: "Today" + Model.coverageLabel(root.s, root.usage, false)
              value: Model.usageText(root.usage, false)
              tip: Model.coverageTip(root.s, root.usage, false)
            }

            UsageCell {
              width: root.narrow ? parent.width : Math.floor((parent.width - 2 * parent.spacing) * 0.38)
              label: "All-time" + (root.usage ? " since " + Model.localDate(root.usage.since) : "")
              value: Model.usageText(root.usage, true) + Model.coverageLabel(root.s, root.usage, true)
              tip: Model.coverageTip(root.s, root.usage, true)
            }

            UsageCell {
              width: root.narrow ? parent.width : Math.floor((parent.width - 2 * parent.spacing) * 0.34)
              label: "Availability · observed"
              value: Model.observedPct(root.avail.todayPct, root.avail.todayS) + " today / "
                + Model.observedPct(root.avail.sessionPct, root.avail.sessionS) + " session"
              tip: "Online during observed time only. Gaps are unknown.\nToday: "
                + (root.avail.todayS > 0 ? Model.humanDur(root.avail.todayS) : "—")
                + " · this watch: " + (root.avail.sessionS > 0 ? Model.humanDur(root.avail.sessionS) : "—")
            }
          }

          // ---- Controls (owner-approved): inline title + two-step confirm ----
          Column {
            width: parent.width
            spacing: Style.space(3)

            Flow {
              width: parent.width
              spacing: Style.space(8)

              PanelSectionHeader {
                text: "Controls"
                height: confirmProbe.implicitHeight
                verticalAlignment: Text.AlignVCenter
                foreground: root.fg
                fontFamily: root.fontFamily
              }

              Repeater {
                // drops: the control takes the link down.
                model: [
                  { action: "stow", title: "Stow", drops: true },
                  { action: "unstow", title: "Unstow", drops: false },
                  { action: "reboot", title: "Reboot", drops: true },
                  { action: "reset-usage", title: "Clear prior days", drops: false }
                ]

                Button {
                  required property var modelData
                  readonly property bool armed: root.armedAction === modelData.action
                  readonly property bool resetUsage: modelData.action === "reset-usage"
                  width: resetUsage ? Math.max(confirmProbe.implicitWidth, resetProbe.implicitWidth) : confirmProbe.implicitWidth
                  text: armed ? "Confirm?" : modelData.title
                  tooltipText: resetUsage ? "Keep Today. All-time for this dish starts at local midnight." : ""
                  enabled: root.canControl && !root.ctlBusy && (!resetUsage || root.guard !== "")
                  opacity: enabled ? 1 : 0.5
                  fontSize: root.styleFont.bodySmall
                  fontFamily: root.fontFamily
                  bordered: true
                  // Stow and Reboot drop the link, so they are urgent at
                  // rest, as the shell marks a destructive choice; armed
                  // is urgent whatever the control is.
                  foreground: armed || modelData.drops ? Commons.Color.urgent : root.fg
                  accent: armed ? Commons.Color.urgent : Commons.Color.accent
                  active: armed
                  onClicked: root.controlClick(modelData.action)
                }
              }
            }

            Text {
              visible: root.ctlResult !== ""
              width: parent.width
              text: root.ctlResult
              textFormat: Text.PlainText
              elide: Text.ElideRight
              color: root.ctlBusy ? root.dim : (root.ctlFailed ? Commons.Color.urgent : root.okColor)
              font.family: root.fontFamily
              font.pixelSize: root.styleFont.bodySmall
            }
          }
        }
      }
    }
  }

  Timer {
    id: confirmTimeout
    interval: 4000
    repeat: false
    onTriggered: root.disarm()
  }

  Timer {
    id: ctlTimeout
    interval: 10000
    onTriggered: root.finishCtl(root.activeCtl, false)
  }

  Timer {
    interval: 2000
    running: root.opened
    repeat: true
    triggeredOnStart: true
    // The fallback for a publication whose change signal did not arrive, and
    // the panel's clock: ages, expiry and the stale indicators advance on
    // every tick. A tick that meets the same status again is one small read.
    onTriggered: {
      root.panelNowS = Date.now() / 1000
      root.refreshOpen()
    }
  }

  Timer {
    interval: 60000
    running: root.opened
    repeat: true
    onTriggered: root.notifyPanel("open") // heartbeat: keep the fast lease
  }

  Process {
    id: ctlLink
    property string pending: ""
    command: []
    onRunningChanged: if (!running && pending) Qt.callLater(function() {
      if (!ctlLink.running && ctlLink.pending) root.notifyPanel(ctlLink.pending)
    })
  }

  // No read here logs a failure: a missing file is normal — hist.json
  // until the daemon's first dashboard-open tick, today's day file until
  // the first minute of the day has been written, yesterday's on a fresh
  // install — and Quickshell would log a load error on every such reload.
  FileView { id: histFile; path: root.stateDir + "/hist.json"; preload: false; blockAllReads: true; printErrors: false }
  // The day files are read as the bar widget reads status.json (its "One
  // status reader per source"): preload off and blockAllReads on, so a
  // reload()+text() pair is one synchronous read of the file as it is now,
  // and an empty path is no read at all. On preload and blockLoading alone
  // a path change — midnight, a dish switch — went on serving the previous
  // file's text until an async read landed: the reload right after it
  // parsed the other day's file, which validDay refuses, for a tick.
  FileView { id: dayFile; path: root.dayPath; preload: false; blockAllReads: true; printErrors: false }
  FileView { id: prevDayFile; path: root.prevDayPath; preload: false; blockAllReads: true; printErrors: false }
  FileView { id: olderDayFile; preload: false; blockAllReads: true; printErrors: false }

  // Per invocation: a late exit or stream belongs only to its own process.
  Component {
    id: controlProcess
    Process {
      id: ctl
      property bool reset: false
      property bool obsolete: false
      property string day: ""
      property string errorText: ""
      // qmllint disable incompatible-type
      environment: ({ STARLINKD_STATE_DIR: root.stateDir })
      // qmllint enable incompatible-type
      stderr: StdioCollector { onStreamFinished: ctl.errorText = text.trim().substring(0, 256) }
      onExited: function(exitCode, exitStatus) {
        root.finishCtl(ctl, exitCode === 0 && exitStatus === 0)
      }
      // FailedToStart can emit only runningChanged; normal exit signals
      // finish first within this same event-loop turn.
      onRunningChanged: if (!running) Qt.callLater(function() {
        if (ctl && root.activeCtl === ctl && !ctl.running) root.finishCtl(ctl, false)
      })
    }
  }

  component UsageCell: Column {
    id: cell
    property string label: ""
    property string value: ""

    property string tip: ""
    spacing: Style.space(1)
    HoverHandler { id: usageHover }
    PanelToolTip {
      visible: root.opened && usageHover.hovered && cell.tip !== ""
      fontFamily: root.fontFamily
      width: Math.min(implicitWidth, dashScroll.width)
      text: Model.plain(cell.tip)
    }

    Text {
      width: cell.width
      elide: Text.ElideRight
      textFormat: Text.PlainText
      text: cell.label
      color: root.dim
      font.family: root.fontFamily
      font.pixelSize: root.styleFont.bodySmall
    }

    Text {
      textFormat: Text.PlainText
      text: cell.value
      elide: Text.ElideRight
      width: cell.width
      color: root.fg
      font.family: root.fontFamily
      font.pixelSize: root.styleFont.bodySmall
      font.bold: true
    }
  }

  // Subtle top-left Y-scale ceiling label inside a chart well.
  component PlotScaleLabel: Text {
    anchors.left: parent.left
    anchors.top: parent.top
    anchors.leftMargin: Style.space(5)
    anchors.topMargin: Style.space(2)
    textFormat: Text.PlainText
    color: root.plotScaleColor
    font.family: root.fontFamily
    font.pixelSize: Math.max(8, root.styleFont.caption - 1)
    z: 2
  }

  // Section title + readout on one line, framed plot well + optional axis below.
  component GraphSection: Column {
    id: gs
    property string title: ""
    property string valueText: ""
    property string mode: "line"
    property var series: []
    property var bars: []
    property var guides: []
    property bool autoScale: false
    property real maxValue: 100
    property int plotHeight: 40
    property int extraHeight: 0
    property bool area: true
    property bool showLiveDot: false
    property int gridColumns: 0
    property string scaleUnit: ""
    property string emptyText: ""
    property var axisTicks: []
    property var outageStrip: null
    property var linkedRange: null
    readonly property bool hasStrip: outageStrip !== null

    width: parent ? parent.width : 0
    spacing: Style.space(3)

    Item {
      width: parent.width
      height: Math.max(gsTitle.implicitHeight, gsValue.implicitHeight)

      PanelSectionHeader {
        id: gsTitle
        text: gs.title
        foreground: root.fg
        fontFamily: root.fontFamily
        anchors.left: parent.left
      }

      Text {
        id: gsValue
        // Bounded by the title on the left: a value longer than the rest
        // of the row ends there, elided, instead of running over it.
        anchors.left: gsTitle.right
        anchors.leftMargin: Style.space(8)
        anchors.right: parent.right
        anchors.baseline: gsTitle.baseline
        horizontalAlignment: Text.AlignRight
        elide: Text.ElideRight
        text: gs.valueText
        textFormat: Text.PlainText
        color: root.fg
        font.family: root.fontFamily
        font.pixelSize: root.styleFont.body
        font.bold: true
      }
    }

    Rectangle {
      width: parent.width
      height: Style.space(gs.plotHeight) + gs.extraHeight
      radius: root.plotRadius
      color: root.plotBg
      border.width: 1
      border.color: root.plotBorder
      clip: true

      Sparkline {
        id: gsPlot
        anchors.top: parent.top
        anchors.left: parent.left
        anchors.right: parent.right
        anchors.bottom: gs.hasStrip ? gsStripDivider.top : parent.bottom
        anchors.margins: 1
        anchors.bottomMargin: gs.hasStrip ? 0 : 1
        mode: gs.mode
        values: gs.series
        bars: gs.bars
        guides: gs.guides
        autoScale: gs.autoScale
        maxValue: gs.maxValue
        lineColor: Commons.Color.accent
        area: gs.area
        showGrid: true
        gridColumns: gs.gridColumns
        gridColor: root.fg
        showLiveDot: gs.showLiveDot
        padX: gs.showLiveDot ? 3 : 2
      }

      Rectangle {
        visible: gs.hasStrip && gsOutageStrip.linkedCenterIdx >= 0 && gsOutageStrip.flags && gsOutageStrip.flags.length > 0
        anchors.top: gsPlot.top
        anchors.bottom: gsStripDivider.top
        x: 1 + Math.round(gsOutageStrip.linkedCenterIdx * (gsOutageStrip.width / Math.max(1, gsOutageStrip.flags ? gsOutageStrip.flags.length : 1)))
        width: 1
        color: gsOutageStrip.linkedIsNoData
          ? Qt.rgba(root.fg.r, root.fg.g, root.fg.b, 0.45)
          : Qt.rgba(Commons.Color.urgent.r, Commons.Color.urgent.g, Commons.Color.urgent.b, 0.55)
        z: 1
      }

      Rectangle {
        id: gsStripDivider
        visible: gs.hasStrip
        anchors.left: parent.left
        anchors.right: parent.right
        anchors.bottom: gsOutageStrip.top
        anchors.leftMargin: 1
        anchors.rightMargin: 1
        height: 1
        color: Qt.rgba(root.fg.r, root.fg.g, root.fg.b, 0.10)
      }

      OutageStrip {
        id: gsOutageStrip
        visible: gs.hasStrip
        anchors.left: parent.left
        anchors.right: parent.right
        anchors.bottom: parent.bottom
        anchors.margins: 1
        anchors.topMargin: 0
        height: Style.space(6)
        flags: gs.outageStrip || []
        linkedRange: gs.linkedRange
      }

      PlotScaleLabel {
        visible: gs.scaleUnit !== ""
        text: Math.round(gsPlot.effectiveMax) + " " + gs.scaleUnit
      }

      Text {
        visible: gs.emptyText !== ""
        anchors.horizontalCenter: parent.horizontalCenter
        anchors.verticalCenter: gsPlot.verticalCenter
        text: gs.emptyText
        textFormat: Text.PlainText
        color: root.plotScaleColor
        font.family: root.fontFamily
        font.pixelSize: root.styleFont.caption
        z: 2
      }
    }

    Item {
      visible: gs.axisTicks && gs.axisTicks.length > 0
      width: parent.width
      height: axisProbe.implicitHeight

      Text {
        id: axisProbe
        visible: false
        text: "now"
        textFormat: Text.PlainText
        font.family: root.fontFamily
        font.pixelSize: root.styleFont.caption
      }

      Repeater {
        model: gs.axisTicks || []

        Text {
          required property string modelData
          required property int index
          readonly property int tickCount: gs.axisTicks ? gs.axisTicks.length : 0
          x: tickCount <= 1 || index === 0 ? 0
            : index === tickCount - 1 ? Math.max(0, parent.width - implicitWidth)
            : Math.round(parent.width * (index / (tickCount - 1)) - implicitWidth / 2)
          text: modelData
          textFormat: Text.PlainText
          color: root.dim
          font.family: root.fontFamily
          font.pixelSize: root.styleFont.caption
        }
      }
    }
  }

  // Label / value row (wrapper Item: Row children may not use anchors).
  component KVRow: Item {
    id: kv
    property string label: ""
    property string value: ""
    property bool bold: false
    property bool small: false

    width: parent ? parent.width : 0
    implicitHeight: Math.max(kvLabel.implicitHeight, kvValue.implicitHeight)

    Text {
      id: kvLabel
      width: Math.max(0, Math.min(implicitWidth, parent.width * 0.57))
      text: kv.label
      textFormat: Text.PlainText
      elide: Text.ElideRight
      color: root.dim
      font.family: root.fontFamily
      font.pixelSize: kv.small ? root.styleFont.bodySmall : root.styleFont.body
      font.bold: kv.bold
    }

    Text {
      id: kvValue
      anchors.right: parent.right
      width: Math.max(0, Math.min(implicitWidth, parent.width - kvLabel.width - Style.space(8)))
      maximumLineCount: 1
      elide: Text.ElideRight
      text: kv.value
      textFormat: Text.PlainText
      color: root.fg
      font.family: root.fontFamily
      font.pixelSize: kv.small ? root.styleFont.bodySmall : root.styleFont.body
      font.bold: kv.bold
    }
  }

  // Bottom outage + no-data strip aligned 1:1 with a graph's buckets:
  //   state 0 = quiet neutral track (online & healthy, including idle)
  //   state 1 = muted foreground tint (no data: off-network, sleep, or reboot)
  //   state 2 = urgent color (confirmed outage or >= 5% minute drop)
  // Hovering any block highlights it and shows a PanelToolTip explaining it.
  component OutageStrip: Canvas {
    id: strip
    property var flags: []
    property var linkedRange: null
    property color alertColor: Commons.Color.urgent
    property color trackColor: root.fg
    property int hoverIdx: -1
    property real hoverX: 0
    readonly property real linkedEnd: linkedRange ? linkedRange.end : 0
    readonly property var linkedSpan: {
      if (!linkedRange) return null
      var list = flags || []
      var endTs = linkedEnd
      var first = -1, last = -1
      for (let i = 0; i < list.length; i++) {
        const e = list[i]
        if (e && typeof e === "object" && e.startTs !== null && e.endTs !== null
            && linkedRange.start < e.endTs && endTs > e.startTs) {
          if (first < 0) first = i
          last = i
        }
      }
      return first >= 0 ? { first: first, last: last } : null
    }
    readonly property real linkedCenterIdx: linkedSpan ? (linkedSpan.first + linkedSpan.last + 1) * 0.5 : -1
    readonly property bool linkedIsNoData: !!(linkedRange && linkedRange.local)
    readonly property string hoverText: {
      var list = flags || []
      if (hoverIdx < 0 || hoverIdx >= list.length) return ""
      return Model.dayOutageTooltip(list[hoverIdx])
    }
    implicitHeight: Style.space(6)

    onFlagsChanged: requestPaint()
    onLinkedRangeChanged: requestPaint()
    onLinkedEndChanged: requestPaint()
    onAlertColorChanged: requestPaint()
    onTrackColorChanged: requestPaint()
    onHoverIdxChanged: requestPaint()
    onWidthChanged: requestPaint()
    onHeightChanged: requestPaint()
    Component.onCompleted: requestPaint()

    Connections {
      target: root
      function onOpenedChanged() { if (!root.opened) strip.hoverIdx = -1 }
      function onWatchChanged() { strip.hoverIdx = -1 }
    }

    function rgbaCss(c, a) {
      return "rgba(" + Math.round(c.r * 255) + "," + Math.round(c.g * 255)
        + "," + Math.round(c.b * 255) + "," + a + ")"
    }

    function updateHover(mx) {
      var list = flags || []
      if (!list.length || width <= 0) { hoverIdx = -1; return }
      hoverX = Math.max(0, Math.min(width, mx))
      hoverIdx = Math.max(0, Math.min(list.length - 1, Math.floor((hoverX / width) * list.length)))
    }

    onPaint: {
      var ctx = getContext("2d")
      ctx.reset()
      if (width <= 0 || height <= 0) return
      ctx.fillStyle = rgbaCss(trackColor, 0.04)
      ctx.fillRect(0, 0, width, height)
      var list = flags || []
      var n = list.length
      if (!n) return
      var cellW = width / n
      var drawW = Math.max(2, cellW - 0.5)
      var noDataFill = rgbaCss(trackColor, 0.24)
      var outageFill = rgbaCss(alertColor, 0.92)
      for (let i = 0; i < n; i++) {
        const entry = list[i]
        const state = entry && typeof entry === "object" ? entry.state : entry
        if (state === 2) {
          ctx.fillStyle = outageFill
          ctx.fillRect(i * cellW, 0, Math.max(drawW, Math.ceil(cellW)), height)
        } else if (state === 1) {
          ctx.fillStyle = noDataFill
          ctx.fillRect(i * cellW, 0, drawW, height)
        }
      }
      if (linkedRange) {
        const linkedEndTs = linkedEnd
        ctx.strokeStyle = rgbaCss(trackColor, 0.95)
        ctx.lineWidth = 1.5
        for (let j = 0; j < n; j++) {
          const le = list[j]
          if (le && typeof le === "object" && le.startTs !== null && le.endTs !== null
              && linkedRange.start < le.endTs && linkedEndTs > le.startTs) {
            const isNoData = le.state === 1 || linkedRange.local
            ctx.fillStyle = isNoData ? rgbaCss(trackColor, 0.48) : rgbaCss(alertColor, 1.0)
            ctx.fillRect(j * cellW, 0, Math.max(drawW, Math.ceil(cellW)), height)
            ctx.strokeRect(j * cellW + 0.5, 0.5, Math.max(3, Math.ceil(cellW) - 1), Math.max(1, height - 1))
          }
        }
      }
      if (hoverIdx >= 0 && hoverIdx < n && strip.hoverText !== "") {
        ctx.strokeStyle = rgbaCss(trackColor, 0.85)
        ctx.lineWidth = 1
        ctx.strokeRect(hoverIdx * cellW + 0.5, 0.5, Math.max(2, cellW - 1), Math.max(1, height - 1))
      }
    }

    MouseArea {
      id: stripHover
      anchors.fill: parent
      anchors.topMargin: -Style.space(4)
      hoverEnabled: true
      acceptedButtons: Qt.NoButton
      onEntered: strip.updateHover(mouseX)
      onPositionChanged: function(mouse) { strip.updateHover(mouse.x) }
      onExited: strip.hoverIdx = -1
    }

    PanelToolTip {
      visible: stripHover.containsMouse && strip.hoverText !== ""
      delay: 100
      timeout: -1
      fontFamily: root.fontFamily
      text: Model.plain(strip.hoverText)
      width: Math.min(implicitWidth, dashScroll.width)
      x: Math.max(0, Math.min(strip.width - width, strip.hoverX - width / 2))
      y: -height - Style.space(6)
    }
  }

  // Bottom heatmap strip aligned 1:1 with the latency envelope bins, driven
  // purely by theme tokens and dynamic z-scores (standard deviations above the
  // window mean): subtle accent heat within +2σ, urgent tint above +2σ or on
  // isolated drops, and full urgent red for outages / severe packet loss.
  // Hovering any block highlights it and shows a PanelToolTip with details.
  component LatencyHeatStrip: Canvas {
    id: strip
    property var cells: []
    property var linkedRange: null
    property color normalColor: Commons.Color.accent
    property color alertColor: Commons.Color.urgent
    property color trackColor: root.fg
    property int hoverIdx: -1
    property real hoverX: 0
    readonly property real linkedEnd: linkedRange ? linkedRange.end : 0
    readonly property int linkedIdx: {
      if (!linkedRange) return -1
      var list = cells || []
      var endTs = linkedEnd
      for (let i = 0; i < list.length; i++) {
        const c = list[i]
        if (c && c.startTs !== null && c.endTs !== null
            && linkedRange.start < c.endTs && endTs > c.startTs)
          return i
      }
      return -1
    }
    readonly property string hoverText: {
      var list = cells || []
      if (hoverIdx < 0 || hoverIdx >= list.length) return ""
      return Model.latencyHeatTooltip(list[hoverIdx])
    }
    implicitHeight: Style.space(6)

    onCellsChanged: requestPaint()
    onLinkedRangeChanged: requestPaint()
    onLinkedEndChanged: requestPaint()
    onNormalColorChanged: requestPaint()
    onAlertColorChanged: requestPaint()
    onTrackColorChanged: requestPaint()
    onHoverIdxChanged: requestPaint()
    onWidthChanged: requestPaint()
    onHeightChanged: requestPaint()
    Component.onCompleted: requestPaint()

    Connections {
      target: root
      function onOpenedChanged() { if (!root.opened) strip.hoverIdx = -1 }
      function onWatchChanged() { strip.hoverIdx = -1 }
    }

    function rgbaCss(c, a) {
      return "rgba(" + Math.round(c.r * 255) + "," + Math.round(c.g * 255)
        + "," + Math.round(c.b * 255) + "," + a + ")"
    }

    function updateHover(mx) {
      var list = cells || []
      if (!list.length || width <= 0) { hoverIdx = -1; return }
      hoverX = Math.max(0, Math.min(width, mx))
      hoverIdx = Math.max(0, Math.min(list.length - 1, Math.floor((hoverX / width) * list.length)))
    }

    onPaint: {
      var ctx = getContext("2d")
      ctx.reset()
      if (width <= 0 || height <= 0) return
      ctx.fillStyle = rgbaCss(trackColor, 0.04)
      ctx.fillRect(0, 0, width, height)
      var list = cells || []
      var n = list.length
      if (!n) return
      var cellW = width / n
      var drawW = Math.max(1.5, cellW - 0.5)
      for (let i = 0; i < n; i++) {
        const c = list[i]
        if (!c) continue
        const cx = i * cellW
        if (c.outage) {
          ctx.fillStyle = rgbaCss(alertColor, 0.95)
          ctx.fillRect(cx, 0, Math.max(drawW, Math.ceil(cellW)), height)
        } else if (c.cause) {
          ctx.fillStyle = rgbaCss(trackColor, 0.24)
          ctx.fillRect(cx, 0, drawW, height)
        } else if (c.drop > 0) {
          ctx.fillStyle = rgbaCss(alertColor, 0.72)
          ctx.fillRect(cx, 0, drawW, height)
        } else if (c.z !== null && c.z !== undefined) {
          if (c.z > 2.0) {
            const u = Math.min(1, (c.z - 2.0) / 2.0)
            ctx.fillStyle = rgbaCss(alertColor, 0.38 + u * 0.34)
          } else {
            const t = Math.max(0, Math.min(1, (c.z + 0.5) / 2.5))
            ctx.fillStyle = rgbaCss(normalColor, 0.10 + t * 0.34)
          }
          ctx.fillRect(cx, 0, drawW, height)
        }
      }
      if (linkedRange) {
        const linkedEndTs = linkedEnd
        ctx.strokeStyle = rgbaCss(trackColor, 0.95)
        ctx.lineWidth = 1.5
        for (let j = 0; j < n; j++) {
          const lc = list[j]
          if (lc && lc.startTs !== null && lc.endTs !== null
              && linkedRange.start < lc.endTs && linkedEndTs > lc.startTs) {
            ctx.fillStyle = linkedRange.local ? rgbaCss(trackColor, 0.48) : rgbaCss(alertColor, 1.0)
            ctx.fillRect(j * cellW, 0, Math.max(drawW, Math.ceil(cellW)), height)
            ctx.strokeRect(j * cellW + 0.5, 0.5, Math.max(3, Math.ceil(cellW) - 1), Math.max(1, height - 1))
          }
        }
      }
      if (hoverIdx >= 0 && hoverIdx < n && strip.hoverText !== "") {
        ctx.strokeStyle = rgbaCss(trackColor, 0.85)
        ctx.lineWidth = 1
        ctx.strokeRect(hoverIdx * cellW + 0.5, 0.5, Math.max(2, cellW - 1), Math.max(1, height - 1))
      }
    }

    MouseArea {
      id: heatHover
      anchors.fill: parent
      anchors.topMargin: -Style.space(4)
      hoverEnabled: true
      acceptedButtons: Qt.NoButton
      onEntered: strip.updateHover(mouseX)
      onPositionChanged: function(mouse) { strip.updateHover(mouse.x) }
      onExited: strip.hoverIdx = -1
    }

    PanelToolTip {
      visible: heatHover.containsMouse && strip.hoverText !== ""
      delay: 100
      timeout: -1
      fontFamily: root.fontFamily
      text: Model.plain(strip.hoverText)
      width: Math.min(implicitWidth, dashScroll.width)
      x: Math.max(0, Math.min(strip.width - width, strip.hoverX - width / 2))
      y: -height - Style.space(6)
    }
  }
}
