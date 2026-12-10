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
// `status`); hist.json is read ONLY while the panel is open (on open + 2s),
// from the daemon's state dir as the bar widget resolved it.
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
  onStateDirChanged: root.cancelEventsRead()
  readonly property string binPath: decodeURIComponent(
    Qt.resolvedUrl("backend/bin/starlinkd").toString().replace(/^file:\/\//, ""))

  // status.json mirror (kept fresh by the bar widget's own timer).
  readonly property var s: status ? status.statusData : null
  readonly property bool sStale: status ? status.stale : true
  readonly property string level: status ? status.level : "none"
  // good/warn: contrast-adaptive okColor / warnColor; bad: the palette's urgent;
  // none: the palette's muted with its colour taken out. Muted itself is a
  // tinted blue on some themes, a step from the accent — not the grey the
  // no-data dot is meant to be.
  readonly property color stateColor: level === "good" ? root.okColor
    : level === "warn" ? root.warnColor
    : level === "bad" ? Commons.Color.urgent
    : Qt.hsla(0, 0, Commons.Color.muted.hslLightness, 1)
  readonly property bool hasData: s !== null && !sStale
  readonly property bool isOnlineNow: root.hasData && !!root.s && root.s.state === "ONLINE"
  // Monotonic Unix-seconds watermark of proven ONLINE status; never reset on
  // close() so a single missed poll later cannot revive an older orphaned
  // outage_start in events.jsonl.
  property real lastOnlineTs: 0
  function recordOnlineWatermark() {
    // Check raw s / sStale / s.state directly rather than the derived
    // isOnlineNow binding, which can still hold its pre-change value while
    // onSChanged runs during an ONLINE -> OFFLINE transition.
    if (!root.s || root.sStale || root.s.state !== "ONLINE") return
    var ts = Model.num(root.s.ts, root.panelNowS)
    if (ts !== null && ts > root.lastOnlineTs) root.lastOnlineTs = ts
  }
  onIsOnlineNowChanged: root.recordOnlineWatermark()
  onSChanged: root.recordOnlineWatermark()
  // Live wall-clock seconds updated on open() and at the top of every 2 s tick
  // so ongoing outage durations, "ago" timestamps, and the Last 24h strip keep
  // advancing even when hist.json's h.ts freezes during an RPC outage.
  property real panelNowS: Math.floor(Date.now() / 1000)

  // The header's alert row, as chips: the alert labels that fit beside the
  // title, "+N more" for the rest, then the update notice (Model.fitChips).
  // Measured with the chip's own font, so what it counts as fitting is what
  // the chips draw; the room is the header less the glyph and the title.
  readonly property var alertChips: Model.fitChips(
    Model.allAlertLabels(s), Model.updateNotice(s),
    function(text) { return chipFont.advanceWidth(text) },
    header.width - (heroGlyph.width + Style.space(14) + heroTitle.implicitWidth) - Style.space(10),
    root.styleSpacing.sm, Style.space(6))

  FontMetrics {
    id: chipFont
    font.family: root.fontFamily
    font.pixelSize: root.styleFont.bodySmall
  }

  // The controls' width: a button as the shell sizes it for the armed label,
  // which every control is given.
  Button {
    id: confirmProbe
    visible: false
    text: "Confirm?"
    fontSize: root.styleFont.bodySmall
    fontFamily: root.fontFamily
    bordered: true
  }

  // hist.json: parsed only while open; null = unreadable, oversize or
  // malformed.
  // map is its obstruction map after Model.validMap (null when absent or
  // rejected). It is replaced only when the content differs, so the Canvas
  // repaints on a real change — the daemon refreshes the map every 60 s —
  // and not on every 2 s reload, whose parse yields a fresh, identical array.
  property var h: null
  property var map: null
  function reloadHist() {
    try {
      histFile.reload()
      // Bounded and shape-checked: the dish endpoint behind this file is
      // unauthenticated, so one past the daemon's contract size is dropped
      // before the parse and one whose series are not the ring's is dropped
      // after it — both as unreadable, so the loops over h scale with the
      // ring, never with the file.
      root.h = Model.validHist(Model.parseBounded(histFile.text(), Model.MAX_HIST_CHARS))
    } catch (e) {
      root.h = null
    }
    var next = Model.validMap(root.h ? root.h.map : null)
    if (!Model.sameMap(root.map, next)) root.map = next
    root.refreshRecentOutages()
  }

  // events.jsonl: daemon-recorded offline / left-network transitions over the
  // last 24 h, merged with hist.json's dish outages so router/dish reboots
  // appear alongside dish-reported events even after the dish ring resets.
  // Read asynchronously out-of-process via `starlinkd read-events` (strictly
  // read-only, O_NOFOLLOW|O_NONBLOCK, regular-file & 600 KB pre-read cap) so
  // an oversized or non-regular path can never stall the shared shell thread.
  // Raw file text and recovery watermark are cached so unchanged 2 s ticks
  // skip reparsing unless an ongoing outage can be reconciled by newer ONLINE
  // evidence (ongoing outage durations are computed live from panelNowS);
  // recentOutages is updated only when Model.sameOutages() detects a real
  // change so Repeater delegates and row hover state survive 2 s ticks.
  property var eventOutages: []
  property string eventsRawCache: ""
  property real eventsRecoveredCache: 0
  property bool eventsHasOngoing: false
  property int eventsReadGen: 0
  property var recentOutages: []
  function refreshRecentOutages() {
    var next = Model.mergeOutages(
      root.h ? root.h.outages : [], root.eventOutages, root.panelNowS)
    if (!Model.sameOutages(root.recentOutages, next)) root.recentOutages = next
  }
  function cancelEventsRead() {
    root.eventsReadGen++
    eventsProc.active = false
    eventsProc.exited = false
    eventsProc.streamDone = false
    eventsProc.exitCode = -1
    eventsProc.exitStatus = -1
    if (eventsProc.running) eventsProc.running = false
  }
  function applyEventsRaw(raw, ok) {
    if (!root.opened) return
    root.recordOnlineWatermark()
    var recTs = root.lastOnlineTs
    if (!ok) {
      root.eventsRawCache = ""
      root.eventsRecoveredCache = 0
      root.eventsHasOngoing = false
      root.eventOutages = []
      root.refreshRecentOutages()
      return
    }
    var text = raw === null || raw === undefined ? "" : String(raw)
    if (text !== root.eventsRawCache || (root.eventsHasOngoing && recTs > root.eventsRecoveredCache)) {
      root.eventsRawCache = text
      root.eventsRecoveredCache = recTs
      root.eventOutages = text !== ""
        ? Model.parseRecentEventOutages(text, root.panelNowS, undefined, recTs)
        : []
      let ongoing = false
      for (let i = 0; i < root.eventOutages.length; i++) {
        if (root.eventOutages[i] && root.eventOutages[i].ongoing) {
          ongoing = true
          break
        }
      }
      root.eventsHasOngoing = ongoing
    }
    root.refreshRecentOutages()
  }
  function reloadEvents() {
    root.recordOnlineWatermark()
    // Reconcile any cached ongoing outage immediately on newer ONLINE evidence
    // without waiting for the async read to finish.
    if (root.eventsHasOngoing && root.lastOnlineTs > root.eventsRecoveredCache) {
      root.applyEventsRaw(root.eventsRawCache, true)
    }
    if (!root.opened || eventsProc.running || eventsProc.active) return
    if (root.stateDir === "") {
      root.applyEventsRaw("", false)
      return
    }
    eventsProc.gen = ++root.eventsReadGen
    eventsProc.active = true
    eventsProc.exited = false
    eventsProc.streamDone = false
    eventsProc.exitCode = -1
    eventsProc.exitStatus = -1
    eventsProc.command = [root.binPath, "read-events"]
    eventsProc.running = true
    if (!eventsProc.running && eventsProc.active && !eventsProc.exited) {
      eventsProc.active = false
      eventsProc.exited = false
      eventsProc.streamDone = false
      eventsProc.exitCode = -1
      eventsProc.exitStatus = -1
      root.applyEventsRaw("", false)
    }
  }

  // day-YYYYMMDD.json: per-minute day aggregates, read only while open;
  // null = missing, unreadable, oversize, or not a day file of the day
  // asked for (Model.validDay) — then that day reads as no data.
  // The Last 24h plot is a trailing window with "now" at its right edge
  // (Model.rolling24h): the minutes after "now" from yesterday's file,
  // then today's up to "now". So two day files are read — today's on
  // every reload, yesterday's from the cache below.
  // The files live in the current dish's partition (CONTRACT.md v4): the
  // daemon's own `dish.dir` names it (Model.dishDir), which during an
  // identity switch is the current dish's partition, not the pending
  // id's. Only older daemons lack the field; they get the sanitized id as
  // a fallback. With no dish known there is no partition to name, and the
  // paths stay empty: a ≤ v1.2 top-level day file may be another dish's.
  // The stamps re-bind at local midnight; the paths follow the dish.
  property var dayData: null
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
    var dir = Model.dishDir(s)
    return dir === "" ? "" : root.stateDir + "/dishes/" + dir + "/day-"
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
    var now = new Date()
    var yesterday = Model.dateOffset(now, -1)
    root.dayStamp = Qt.formatDateTime(now, "yyyyMMdd")
    root.dayIso = Qt.formatDateTime(now, "yyyy-MM-dd")
    root.prevDayStamp = Qt.formatDateTime(yesterday, "yyyyMMdd")
    root.prevDayIso = Qt.formatDateTime(yesterday, "yyyy-MM-dd")
    var cur = now.getHours() * 60 + now.getMinutes()
    // Yesterday: read when its path is new to the panel, or while the day
    // is under two minutes old; with no path there is nothing to keep.
    var prevPath = root.prevDayPath
    if (prevPath === "" || root.prevDayLoadedPath !== prevPath || cur < 2) {
      root.prevDayData = prevPath !== "" ? root.readDay(prevDayFile, root.prevDayIso) : null
      root.prevDayLoadedPath = prevPath
    }
    root.dayData = root.dayPath !== "" ? root.readDay(dayFile, root.dayIso) : null
    var next = Model.rolling24h(root.prevDayData, root.dayData, cur)
    if (!Model.sameSeries(root.daySeries, next)) root.daySeries = next
    var nextDrops = Model.rolling24hDrops(root.prevDayData, root.dayData, cur)
    if (!Model.sameSeries(root.dayDropSeries, nextDrops)) root.dayDropSeries = nextDrops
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
  property bool ctlBusy: false
  property bool ctlFailed: false
  property string ctlResult: ""
  property string ctlOutput: ""
  property string ctlErrText: ""

  // Panel <-> daemon cadence link: opening the dashboard asks starlinkd for
  // an immediate refresh and opens the fast-poll lease; a 60 s heartbeat
  // keeps the lease alive while open; close returns it to idle at once. The
  // lease itself (90 s) covers a crashed shell (CONTRACT.md "Panel control
  // socket"). Best-effort: errors only mean the daemon runs at idle cadence.
  function notifyPanel(mode) {
    if (ctlLink.running) return
    ctlLink.command = [root.binPath, "panel", mode]
    ctlLink.running = true
  }

  onOpenedChanged: {
    root.notifyPanel(root.opened ? "open" : "close")
    if (!root.opened) root.cancelEventsRead()
  }
  Component.onDestruction: {
    root.cancelEventsRead()
    if (root.opened) root.notifyPanel("close")
  }

  function runCtl(action) {
    if (root.ctlBusy) return
    root.armedAction = ""
    root.ctlFailed = false
    root.ctlResult = "Running " + action + "…"
    root.ctlOutput = ""
    root.ctlErrText = ""
    ctl.action = action
    ctl.command = [root.binPath, action]
    root.ctlBusy = true
    ctl.running = true
  }

  function open() {
    root.panelNowS = Math.floor(Date.now() / 1000)
    root.recordOnlineWatermark()
    root.controller.show()
  }
  function close() {
    root.cancelEventsRead()
    root.controller.hide()
    root.h = null
    root.map = null
    root.eventOutages = []
    root.eventsRawCache = ""
    root.eventsRecoveredCache = 0
    root.eventsHasOngoing = false
    root.recentOutages = []
    // Day files are parsed only while open. Yesterday's cached parse goes
    // with its path, so reopening reads it afresh.
    root.dayData = null
    root.prevDayData = null
    root.prevDayLoadedPath = ""
    root.ctlResult = ""
    root.armedAction = ""
    root.hoveredOutage = null
  }
  function toggle() { root.opened ? root.close() : root.open() }

  function scrollBy(dy) {
    var max = Math.max(0, dashScroll.contentHeight - dashScroll.height)
    dashScroll.contentY = Math.max(0, Math.min(max, dashScroll.contentY + dy * 80))
  }

  // mean/p50/p95: lat5m when fresh, else derived from the series. The mean is
  // drawn as a single dashed guide across the latency envelope.
  readonly property var latencyP: {
    var lat = s && s.lat5m ? s.lat5m : {}
    var series = h ? h.latencyMs : []
    return {
      mean: lat.mean !== undefined && lat.mean !== null ? lat.mean : Model.seriesStats(series).avg,
      p50: lat.p50 !== undefined && lat.p50 !== null ? lat.p50 : Model.percentile(series, 50),
      p95: lat.p95 !== undefined && lat.p95 !== null ? lat.p95 : Model.percentile(series, 95)
    }
  }
  readonly property var latencyGuides: latencyP.mean !== null
    ? [{ value: latencyP.mean, color: String(root.fg), alpha: 0.55 }]
    : []
  // "avg 22 · p95 26 ms": only the stats there are, the unit once.
  readonly property string latencyGuideText: {
    var parts = []
    if (latencyP.mean !== null) parts.push("avg " + Math.round(latencyP.mean))
    if (latencyP.p95 !== null) parts.push("p95 " + Math.round(latencyP.p95))
    return parts.length ? parts.join(" · ") + " ms" : ""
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
    // The dashboard's own height, capped: the card ends where its content
    // does instead of holding a fixed height with an empty band under it.
    // Until the daemon answers, it is sized to the two waiting lines.
    // The cap is the card's, the shell's 32 px of padding and border
    // included: 620 keeps the dashboard (including Controls) visible with up to
    // 6 recent outages while still clamping to the screen via PopupCard.
    contentHeight: panel.fittedContentHeight(
      root.hasData ? dashColumn.implicitHeight : waitingColumn.implicitHeight, Style.space(620))

    PanelKeyCatcher {
      id: keyCatcher
      anchors.fill: parent
      onMoveRequested: function(dx, dy) { if (dy !== 0) root.scrollBy(dy) }
      onCloseRequested: root.close()
      onTabRequested: function(direction) { if (root.barObj) root.barObj.switchPanelFrom(root.barIdentity, direction) }
      onTextKey: function(t) { if (t === "q" || t === "Q") root.close() }

      // Waiting for the daemon.
      Column {
        id: waitingColumn
        anchors.centerIn: parent
        visible: !root.hasData
        spacing: Style.space(8)

        Text {
          anchors.horizontalCenter: parent.horizontalCenter
          text: "Waiting for starlinkd data…"
          textFormat: Text.PlainText
          color: root.dim
          font.family: root.fontFamily
          font.pixelSize: root.styleFont.subtitle
        }

        Text {
          anchors.horizontalCenter: parent.horizontalCenter
          text: "systemctl --user start starlinkd"
          textFormat: Text.PlainText
          color: root.dim
          font.family: root.fontFamily
          font.pixelSize: root.styleFont.bodySmall
        }
      }

      // Dashboard.
      Flickable {
        id: dashScroll
        anchors.fill: parent
        visible: root.hasData
        contentWidth: width
        contentHeight: dashColumn.implicitHeight
        clip: true
        boundsBehavior: Flickable.StopAtBounds
        interactive: contentHeight > height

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
                      width: chipFont.advanceWidth(alertChip.modelData) + 2 * Style.space(6)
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
                        // No elide: the chip is as wide as this label's
                        // measured advance, so one too long for the row is
                        // never shortened: it runs over the title, to the
                        // card's edge and no further.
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
                text: Model.headerSegments(root.hasData ? root.s : null).join(" · ").toUpperCase()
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
                text: root.hasData && root.s.dish
                  ? String(root.s.dish.id || "").substring(0, 8) + " · " + (root.s.dish.hw || "—")
                    + " · " + String(root.s.dish.sw || "—").split(".").slice(0, 3).join(".")
                  : ""
                textFormat: Text.PlainText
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
          Row {
            width: parent.width
            spacing: Style.space(14)

            // Latency: framed plot with integrated drop strip + drops footer.
            Column {
              width: (parent.width - parent.spacing) / 2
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
                  text: Model.fmtMs(root.hasData && root.s.live ? root.s.live.latencyMs : null)
                  textFormat: Text.PlainText
                  color: root.fg
                  font.family: root.fontFamily
                  font.pixelSize: root.styleFont.body
                  font.bold: true
                }
              }

              Rectangle {
                width: parent.width
                height: Style.space(54)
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
                  showLiveDot: true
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
                  color: Qt.rgba(Commons.Color.urgent.r, Commons.Color.urgent.g, Commons.Color.urgent.b, 0.55)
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
                  cells: root.h ? Model.clockLatencyHeat(root.h.latencyMs, root.h.dropRate, root.recentOutages, root.h.ts, root.h.intervalS, 8, root.panelNowS) : []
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
                  text: root.hasData && root.s.drop15m
                    ? "drops " + Model.fmtPct(root.s.drop15m.ratio * 100, 2) + " · "
                      + (root.s.drop15m.count15m || 0) + " events · " + Model.humanDur(root.s.drop15m.totalOutageS) + " out"
                    : ""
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
              width: (parent.width - parent.spacing) / 2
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
                  text: root.hasData && root.s.live ? "↑" + Model.fmtMbps(root.s.live.upMbps) : ""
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
                  text: root.hasData && root.s.live ? "↓" + Model.fmtMbps(root.s.live.downMbps) : ""
                  color: Commons.Color.accent
                  font.family: root.fontFamily
                  font.pixelSize: root.styleFont.body
                  font.bold: true
                }
              }

              Rectangle {
                width: parent.width
                height: Style.space(54)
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
                  showLiveDot: true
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
                  text: root.throughputPeakText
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
          Row {
            width: parent.width
            spacing: Style.space(14)

            GraphSection {
              readonly property int dayBins: width > Style.space(420) ? 96 : 48
              width: root.hasPower ? (parent.width - parent.spacing) / 2 : parent.width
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
              gridColumns: 4
              scaleUnit: "Mbps"
              emptyText: root.dayStats && root.dayStats.peak === null ? "no active traffic in last 24h" : ""
              axisTicks: root.hasPower
                ? ["-24h", "-12h", "now"]
                : ["-24h", "-18h", "-12h", "-6h", "now"]
            }

            GraphSection {
              visible: root.hasPower
              width: (parent.width - parent.spacing) / 2
              title: "Power"
              // A reading above zero only: an unmetered dish is a dash, never
              // "0.0 W" (v1.8.0 omits live.powerW; a v1.7.0 daemon wrote 0).
              valueText: Model.fmtW(root.hasData && root.s.live && Model.num(root.s.live.powerW) > 0
                ? root.s.live.powerW : null)
              series: Model.decimate(root.h ? root.h.powerW : [], Math.max(1, width))
              autoScale: true
              maxValue: 60
              plotHeight: 50
              area: true
              showLiveDot: true
              gridColumns: 3
              scaleUnit: "W"
              axisTicks: ["-15m", "-10m", "-5m", "now"]
            }
          }

          // ---- Outages (compact; newest first) ----
          Column {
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
                text: root.recentOutages.length + " recent"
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
                  const s = list[i].ongoing ? "ongoing" : Model.humanDur(list[i].durS)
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
                readonly property real colGap: Style.space(16)
                readonly property real agoW: Math.ceil(outAgoMetrics.advanceWidth) + Style.space(2)
                readonly property real durW: Math.ceil(outDurMetrics.advanceWidth) + Style.space(2)
                readonly property real causeW: Math.min(
                  Math.ceil(outCauseMetrics.advanceWidth) + Style.space(2),
                  Math.max(Style.space(90), parent.width - agoW - durW - colGap * 2 - Style.space(23)))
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
                  color: outRow.modelData.leftNetwork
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
                  text: outRow.modelData.ongoing ? "ongoing" : Model.humanDur(outRow.modelData.durS)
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
                  onEntered: {
                    root.hoveredOutage = {
                      start: outRow.modelData.start,
                      end: outRow.modelData.end,
                      leftNetwork: !!outRow.modelData.leftNetwork,
                      ongoing: !!outRow.modelData.ongoing
                    }
                  }
                  onExited: {
                    if (root.hoveredOutage && root.hoveredOutage.start === outRow.modelData.start)
                      root.hoveredOutage = null
                  }
                }
              }
            }
          }

          // ---- Obstruction | Connection side by side ----
          Row {
            width: parent.width
            spacing: Style.space(10)

            Column {
              width: parent.width * 0.55 - parent.spacing / 2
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
                    model: root.hasData && root.s.obs ? [
                      { label: "Obstructed", value: Model.fmtPct(root.s.obs.fraction * 100, 2) },
                      { label: "Time obstructed", value: Model.humanDur(root.s.obs.timeObstructedS) },
                      { label: "Valid for", value: Model.humanDur(root.s.obs.validS) },
                      { label: "Field of view", value: "θ ≤ " + (root.map ? root.map.maxThetaDeg : 90) + "°" }
                    ] : []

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
              width: parent.width * 0.45 - parent.spacing / 2
              spacing: Style.space(3)

              PanelSectionHeader {
                text: "Connection"
                foreground: root.fg
                fontFamily: root.fontFamily
              }

              Column {
                width: parent.width
                spacing: 0
                visible: !!(root.hasData && root.s.geo)

                KVRow {
                  small: true
                  label: "IP"
                  value: root.hasData && root.s.geo ? String(root.s.geo.ip || "—") : ""
                }
                KVRow {
                  small: true
                  label: "Exit"
                  value: root.hasData && root.s.geo ? (Model.geoPlace(root.s.geo) || "—") : ""
                }
                KVRow {
                  small: true
                  label: "Carrier"
                  value: root.hasData && root.s.geo
                    ? (root.s.geo.org ? String(root.s.geo.org) : "—") + (root.s.geo.asn ? " (" + root.s.geo.asn + ")" : "")
                    : ""
                }

                Text {
                  width: parent.width
                  text: "approximate egress"
                  textFormat: Text.PlainText
                  elide: Text.ElideRight
                  color: root.dim
                  font.family: root.fontFamily
                  font.pixelSize: root.styleFont.bodySmall
                }
              }

              Text {
                visible: !(root.hasData && root.s.geo)
                width: parent.width
                text: "no egress data yet"
                textFormat: Text.PlainText
                color: root.dim
                font.family: root.fontFamily
                font.pixelSize: root.styleFont.bodySmall
              }
            }
          }

          // ---- Usage / availability grid ----
          Row {
            width: parent.width
            spacing: Style.space(12)

            UsageCell {
              width: (parent.width - 2 * parent.spacing) * 0.32
              label: "Today"
              value: root.hasData && root.s.usage
                ? "↓ " + Model.fmtGB(root.s.usage.downGB) + " ↑ " + Model.fmtGB(root.s.usage.upGB) : ""
            }

            UsageCell {
              width: (parent.width - 2 * parent.spacing) * 0.32
              label: "All-time"
              value: root.hasData && root.s.usage
                ? "↓ " + Model.fmtGB(root.s.usage.allTimeDownGB) + " ↑ " + Model.fmtGB(root.s.usage.allTimeUpGB) : ""
            }

            // 36 %: the widest cell, so "99.5% today / 100.0% session" fits.
            UsageCell {
              width: (parent.width - 2 * parent.spacing) * 0.36
              label: "Avail"
              value: root.hasData && root.s.avail
                ? Model.fmtPct(root.s.avail.todayPct, 1) + " today / " + Model.fmtPct(root.s.avail.sessionPct, 1) + " session" : ""
            }
          }

          // ---- Controls (owner-approved): inline title + two-step confirm ----
          Column {
            width: parent.width
            spacing: Style.space(3)

            Row {
              spacing: Style.space(8)

              PanelSectionHeader {
                anchors.verticalCenter: parent.verticalCenter
                text: "Controls"
                foreground: root.fg
                fontFamily: root.fontFamily
              }

              Repeater {
                // drops: the control takes the link down.
                model: [
                  { action: "stow", title: "Stow", drops: true },
                  { action: "unstow", title: "Unstow", drops: false },
                  { action: "reboot", title: "Reboot", drops: true }
                ]

                Button {
                  required property var modelData
                  readonly property bool armed: root.armedAction === modelData.action
                  // Sized for the armed label, the longest one, so arming a
                  // button moves nothing under the pointer.
                  width: confirmProbe.implicitWidth
                  text: armed ? "Confirm?" : modelData.title
                  fontSize: root.styleFont.bodySmall
                  fontFamily: root.fontFamily
                  bordered: true
                  // Stow and Reboot drop the link, so they are urgent at
                  // rest, as the shell marks a destructive choice; armed
                  // is urgent whatever the control is.
                  foreground: armed || modelData.drops ? Commons.Color.urgent : root.fg
                  accent: armed ? Commons.Color.urgent : Commons.Color.accent
                  active: armed
                  onClicked: {
                    if (root.ctlBusy) return
                    if (!armed) root.armedAction = modelData.action
                    else root.runCtl(modelData.action)
                  }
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
    interval: 4000
    running: root.armedAction !== ""
    repeat: false
    onTriggered: root.armedAction = ""
  }

  Timer {
    interval: 2000
    running: root.opened
    repeat: true
    triggeredOnStart: true
    onTriggered: {
      root.panelNowS = Math.floor(Date.now() / 1000)
      root.reloadHist()
      root.reloadEvents()
      root.reloadDay()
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
    command: []
  }

  // No read here logs a failure: a missing file is normal — hist.json
  // until the daemon's first dashboard-open tick, today's day file until
  // the first minute of the day has been written, yesterday's on a fresh
  // install — and Quickshell would log a load error on every such reload.
  FileView { id: histFile; path: root.stateDir + "/hist.json"; blockLoading: true; printErrors: false }
  // events.jsonl is read asynchronously out-of-process via `starlinkd read-events`
  // so an oversized or non-regular path can never block the shared shell GUI
  // thread. Wait for both onExited and StdioCollector.onStreamFinished because
  // Quickshell can emit them in either order.
  Process {
    id: eventsProc
    property int gen: 0
    property bool active: false
    property bool exited: false
    property bool streamDone: false
    property int exitCode: -1
    property int exitStatus: -1
    command: []
    // qmllint disable incompatible-type
    environment: ({ STARLINKD_STATE_DIR: root.stateDir })
    // qmllint enable incompatible-type
    function maybeFinish() {
      if (!active || !exited || !streamDone) return
      var runGen = gen
      var ok = exitCode === 0 && exitStatus === 0
      var text = eventsStdout.text
      active = false
      exited = false
      streamDone = false
      exitCode = -1
      exitStatus = -1
      if (!root.opened || runGen !== root.eventsReadGen) return
      root.applyEventsRaw(ok ? text : "", ok)
    }
    stdout: StdioCollector {
      id: eventsStdout
      waitForEnd: true
      onStreamFinished: {
        eventsProc.streamDone = true
        eventsProc.maybeFinish()
      }
    }
    onExited: function(exitCode, exitStatus) {
      eventsProc.exitCode = exitCode
      eventsProc.exitStatus = exitStatus === undefined ? 0 : exitStatus
      eventsProc.exited = true
      eventsProc.maybeFinish()
    }
    // Quickshell reports FailedToStart via runningChanged(false) without
    // emitting exited or streamFinished. Defer via Qt.callLater so any
    // normal-exit signals queued in the same tick settle first; only a true
    // start failure clears active and fails closed so later ticks can recover.
    onRunningChanged: {
      if (!running && active && !exited && !streamDone) {
        const runGen = eventsProc.gen
        Qt.callLater(function() {
          if (!eventsProc.running && eventsProc.active && eventsProc.gen === runGen
              && !eventsProc.exited && !eventsProc.streamDone) {
            eventsProc.active = false
            eventsProc.exited = false
            eventsProc.streamDone = false
            eventsProc.exitCode = -1
            eventsProc.exitStatus = -1
            if (root.opened && runGen === root.eventsReadGen) {
              root.applyEventsRaw("", false)
            }
          }
        })
      }
    }
  }
  // The day files are read as the bar widget reads status.json (its "One
  // status reader per source"): preload off and blockAllReads on, so a
  // reload()+text() pair is one synchronous read of the file as it is now,
  // and an empty path is no read at all. On preload and blockLoading alone
  // a path change — midnight, a dish switch — went on serving the previous
  // file's text until an async read landed: the reload right after it
  // parsed the other day's file, which validDay refuses, for a tick.
  FileView { id: dayFile; path: root.dayPath; preload: false; blockAllReads: true; printErrors: false }
  FileView { id: prevDayFile; path: root.prevDayPath; preload: false; blockAllReads: true; printErrors: false }

  Process {
    id: ctl
    property string action: ""
    command: []
    // STARLINKD_STATE_DIR, as in the bar widget's hostSet: the controls read
    // config.json for their target, so the CLI is pointed at the directory
    // this panel reads.
    // qmllint disable incompatible-type
    environment: ({ STARLINKD_STATE_DIR: root.stateDir })
    // qmllint enable incompatible-type
    stdout: StdioCollector { onStreamFinished: root.ctlOutput = text.trim() }
    stderr: StdioCollector { onStreamFinished: root.ctlErrText = text.trim() }
    onExited: function(exitCode) {
      root.ctlBusy = false
      root.ctlFailed = exitCode !== 0
      root.ctlResult = exitCode === 0
        ? (root.ctlOutput !== "" ? root.ctlOutput : "Done")
        : (root.ctlErrText !== "" ? root.ctlErrText
                                  : "Failed (exit " + exitCode + ")")
    }
  }

  // One usage figure: a dim label and a bold value on one line, as every
  // other label/value pair in the panel; the value elides when the cell is
  // too narrow for it.
  component UsageCell: Row {
    id: cell
    property string label: ""
    property string value: ""

    spacing: Style.space(4)

    Text {
      id: cellLabel
      textFormat: Text.PlainText
      text: cell.label
      color: root.dim
      font.family: root.fontFamily
      font.pixelSize: root.styleFont.bodySmall
    }

    Text {
      anchors.baseline: cellLabel.baseline
      textFormat: Text.PlainText
      text: cell.value
      elide: Text.ElideRight
      width: Math.max(0, Math.min(implicitWidth, cell.width - cellLabel.width - cell.spacing))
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
      height: Style.space(gs.plotHeight)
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
      height: visible ? axisProbe.implicitHeight : 0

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
      width: parent.width - kvValue.implicitWidth - Style.space(8)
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
    readonly property real linkedEnd: linkedRange
      ? (linkedRange.ongoing ? Math.max(linkedRange.start + 1, root.panelNowS) : linkedRange.end)
      : 0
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
    readonly property bool linkedIsNoData: !!(linkedRange && linkedRange.leftNetwork)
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
            const isNoData = le.state === 1 || (linkedRange.leftNetwork && le.state !== 2)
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
      text: strip.hoverText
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
    readonly property real linkedEnd: linkedRange
      ? (linkedRange.ongoing ? Math.max(linkedRange.start + 1, root.panelNowS) : linkedRange.end)
      : 0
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
            ctx.fillStyle = rgbaCss(alertColor, 1.0)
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
      text: strip.hoverText
      x: Math.max(0, Math.min(strip.width - width, strip.hoverX - width / 2))
      y: -height - Style.space(6)
    }
  }
}
