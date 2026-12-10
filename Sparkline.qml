import QtQuick
// The palette is reached as Commons.Color: Qt 6.12 ships its own `Color`
// type, which the bare name resolves to.
import qs.Commons as Commons

// Line/area graph, min-max envelope + mean trace, or binned bar chart over a
// series where null entries are gaps. Supports subtle gridlines, vertical
// gradient area fills, dashed reference guides, isolated-point preservation,
// and a live endpoint dot.
Canvas {
  id: root

  property string mode: "line" // "line" | "bars" | "envelope"
  property var values: []      // numbers or nulls (mode === "line")
  property var bars: []        // [{ min?, avg, max, count }] or nulls ("bars" | "envelope")
  property real maxValue: 100
  property bool autoScale: false
  property color lineColor: Commons.Color.accent
  property bool area: false
  property color fillColor: Qt.rgba(lineColor.r, lineColor.g, lineColor.b, 0.24)
  property var guides: []      // [{ value, color, alpha? }]
  property real lineW: 1.5
  property bool showGrid: true
  property int gridColumns: 0
  property color gridColor: Commons.Color.foreground
  property bool showLiveDot: false
  property real padTop: 5
  property real padBottom: 2
  property real padX: 0

  readonly property real effectiveMax: {
    var m = maxValue
    if (autoScale) {
      if (mode === "bars" || mode === "envelope") {
        const b = bars || []
        for (let j = 0; j < b.length; j++) {
          const entry = b[j]
          if (!entry) continue
          const bv = entry.max !== null && entry.max !== undefined ? entry.max : entry.avg
          if (bv !== null && bv !== undefined && bv > m) m = bv
        }
      } else {
        const vals = values || []
        for (let i = 0; i < vals.length; i++) {
          const v = vals[i]
          if (v !== null && v !== undefined && v > m) m = v
        }
      }
    }
    return m > 0 ? m : 1
  }

  implicitHeight: 28

  onModeChanged: requestPaint()
  onValuesChanged: requestPaint()
  onBarsChanged: requestPaint()
  onMaxValueChanged: requestPaint()
  onAutoScaleChanged: requestPaint()
  onLineColorChanged: requestPaint()
  onAreaChanged: requestPaint()
  onFillColorChanged: requestPaint()
  onGuidesChanged: requestPaint()
  onShowGridChanged: requestPaint()
  onGridColumnsChanged: requestPaint()
  onGridColorChanged: requestPaint()
  onShowLiveDotChanged: requestPaint()
  onWidthChanged: requestPaint()
  onHeightChanged: requestPaint()
  Component.onCompleted: requestPaint()

  function rgbaCss(c, a) {
    return "rgba(" + Math.round(c.r * 255) + "," + Math.round(c.g * 255)
      + "," + Math.round(c.b * 255) + "," + a + ")"
  }

  function plotTop() { return padTop }
  function plotBottom() { return Math.max(padTop + 1, height - padBottom) }

  function yFor(v) {
    var topY = plotTop()
    var baseY = plotBottom()
    var t = Math.max(0, Math.min(1, v / effectiveMax))
    return baseY - t * (baseY - topY)
  }

  function drawGrid(ctx, plotLeft, plotRight, baseY) {
    if (!showGrid) return
    var plotW = plotRight - plotLeft

    // Vertical time divisions (aligned with footer axis ticks).
    if (gridColumns > 1) {
      ctx.save()
      ctx.lineWidth = 1
      ctx.strokeStyle = rgbaCss(gridColor, 0.06)
      for (let c = 1; c < gridColumns; c++) {
        const gx = Math.round(plotLeft + plotW * c / gridColumns) + 0.5
        ctx.beginPath()
        ctx.moveTo(gx, 0)
        ctx.lineTo(gx, height)
        ctx.stroke()
      }
      ctx.restore()
    }

    // Mid-scale (50%) dashed reference hairline.
    ctx.save()
    ctx.lineWidth = 1
    ctx.strokeStyle = rgbaCss(gridColor, 0.11)
    ctx.setLineDash([2, 3])
    var midY = Math.round(yFor(effectiveMax * 0.5)) + 0.5
    ctx.beginPath()
    ctx.moveTo(plotLeft, midY)
    ctx.lineTo(plotRight, midY)
    ctx.stroke()
    ctx.restore()

    // Crisp 0-level baseline.
    ctx.save()
    ctx.lineWidth = 1
    ctx.strokeStyle = rgbaCss(gridColor, 0.16)
    var by = Math.round(baseY) + 0.5
    ctx.beginPath()
    ctx.moveTo(plotLeft, by)
    ctx.lineTo(plotRight, by)
    ctx.stroke()
    ctx.restore()
  }

  function drawGuides(ctx, plotLeft, plotRight) {
    var list = guides || []
    for (let g = 0; g < list.length; g++) {
      const guide = list[g]
      if (!guide || guide.value === null || guide.value === undefined) continue
      const gy = Math.round(yFor(guide.value)) + 0.5
      ctx.save()
      ctx.globalAlpha = guide.alpha !== undefined ? guide.alpha : 0.65
      ctx.setLineDash([4, 3])
      ctx.lineWidth = 1
      ctx.strokeStyle = guide.color
      ctx.beginPath()
      ctx.moveTo(plotLeft, gy)
      ctx.lineTo(plotRight, gy)
      ctx.stroke()
      ctx.restore()
    }
  }

  function fillTopRoundedBar(ctx, bx, by, bw, bh, r) {
    if (bh <= 0 || bw <= 0) return
    var rad = Math.min(r, bw * 0.5, bh)
    if (rad <= 0.4) {
      ctx.fillRect(bx, by, bw, bh)
      return
    }
    ctx.beginPath()
    ctx.moveTo(bx, by + bh)
    ctx.lineTo(bx, by + rad)
    ctx.quadraticCurveTo(bx, by, bx + rad, by)
    ctx.lineTo(bx + bw - rad, by)
    ctx.quadraticCurveTo(bx + bw, by, bx + bw, by + rad)
    ctx.lineTo(bx + bw, by + bh)
    ctx.closePath()
    ctx.fill()
  }

  function paintBars(ctx, plotLeft, plotRight, topY, baseY) {
    var list = bars || []
    var n = list.length
    if (n < 1) {
      drawGuides(ctx, plotLeft, plotRight)
      return
    }
    var plotW = plotRight - plotLeft
    var slotW = plotW / n
    var gap = slotW >= 5 ? 1.5 : (slotW >= 3 ? 1.0 : 0.5)
    var barW = Math.max(1.5, slotW - gap)

    var avgGrad = ctx.createLinearGradient(0, topY, 0, baseY)
    avgGrad.addColorStop(0, rgbaCss(lineColor, 0.92))
    avgGrad.addColorStop(1, rgbaCss(lineColor, 0.52))
    var peakFill = rgbaCss(lineColor, 0.26)
    var peakCap = rgbaCss(lineColor, 0.68)

    for (let i = 0; i < n; i++) {
      const entry = list[i]
      if (!entry) continue
      const maxV = entry.max !== null && entry.max !== undefined ? entry.max : entry.avg
      const avgV = entry.avg !== null && entry.avg !== undefined ? entry.avg : maxV
      if (maxV === null || maxV === undefined) continue

      const bx = plotLeft + i * slotW + gap * 0.5
      const maxY = Math.min(baseY - 2, yFor(maxV))
      const avgY = Math.min(baseY - 2, yFor(avgV))

      // Subtle peak envelope behind the active-average bar when the bucket
      // had spikes noticeably above its mean.
      if (maxY < avgY - 1.2) {
        ctx.fillStyle = peakFill
        fillTopRoundedBar(ctx, bx, maxY, barW, baseY - maxY, 1.5)
        ctx.fillStyle = peakCap
        ctx.fillRect(bx, maxY, barW, Math.min(1.5, baseY - maxY))
      }

      ctx.fillStyle = avgGrad
      fillTopRoundedBar(ctx, bx, avgY, barW, baseY - avgY, 1.5)
    }

    drawGuides(ctx, plotLeft, plotRight)
  }

  function paintEnvelope(ctx, plotLeft, plotRight, topY, baseY) {
    var list = bars || []
    var n = list.length
    if (n < 2) {
      drawGuides(ctx, plotLeft, plotRight)
      if (n === 1 && list[0] && list[0].avg !== null && list[0].avg !== undefined) {
        ctx.fillStyle = lineColor
        ctx.beginPath()
        ctx.arc(plotRight, yFor(list[0].avg), Math.max(1.5, lineW), 0, 2 * Math.PI)
        ctx.fill()
      }
      return
    }

    var plotW = plotRight - plotLeft
    var step = plotW / (n - 1)
    var bandFill = rgbaCss(lineColor, 0.24)
    var peakRim = rgbaCss(lineColor, 0.42)

    // Min..max translucent envelope ribbon + subtle upper peak rim per run.
    var i = 0
    while (i < n) {
      if (!list[i]) { i++; continue }
      let j = i
      while (j < n && list[j]) j++
      if (j - i >= 2) {
        ctx.save()
        ctx.beginPath()
        for (let k = i; k < j; k++) {
          const rx = plotLeft + k * step
          const ryMax = yFor(list[k].max !== undefined ? list[k].max : list[k].avg)
          if (k === i) ctx.moveTo(rx, ryMax)
          else ctx.lineTo(rx, ryMax)
        }
        for (let m = j - 1; m >= i; m--) {
          const lx = plotLeft + m * step
          const ryMin = yFor(list[m].min !== undefined ? list[m].min : list[m].avg)
          ctx.lineTo(lx, ryMin)
        }
        ctx.closePath()
        ctx.fillStyle = bandFill
        ctx.fill()

        ctx.beginPath()
        for (let r = i; r < j; r++) {
          const px = plotLeft + r * step
          const py = yFor(list[r].max !== undefined ? list[r].max : list[r].avg)
          if (r === i) ctx.moveTo(px, py)
          else ctx.lineTo(px, py)
        }
        ctx.strokeStyle = peakRim
        ctx.lineWidth = 0.85
        ctx.lineJoin = "round"
        ctx.lineCap = "round"
        ctx.stroke()
        ctx.restore()
      } else {
        const sx = plotLeft + i * step
        const syMax = yFor(list[i].max !== undefined ? list[i].max : list[i].avg)
        const syMin = yFor(list[i].min !== undefined ? list[i].min : list[i].avg)
        ctx.save()
        ctx.strokeStyle = peakRim
        ctx.lineWidth = 1.5
        ctx.beginPath()
        ctx.moveTo(sx, syMin)
        ctx.lineTo(sx, syMax)
        ctx.stroke()
        ctx.restore()
      }
      i = j
    }

    // Crisp mean trace on top of the range envelope.
    ctx.lineWidth = lineW
    ctx.lineJoin = "round"
    ctx.lineCap = "round"
    ctx.strokeStyle = lineColor
    ctx.fillStyle = lineColor

    var runLen = 0
    var singleX = 0
    var singleY = 0
    ctx.beginPath()
    for (let t = 0; t < n; t++) {
      const entry = list[t]
      if (!entry || entry.avg === null || entry.avg === undefined) {
        if (runLen === 1) {
          ctx.stroke()
          ctx.beginPath()
          ctx.arc(singleX, singleY, Math.max(1.2, lineW * 0.85), 0, 2 * Math.PI)
          ctx.fill()
          ctx.beginPath()
        }
        runLen = 0
        continue
      }
      const tx = plotLeft + t * step
      const ty = yFor(entry.avg)
      if (runLen === 0) {
        ctx.moveTo(tx, ty)
        singleX = tx
        singleY = ty
      } else {
        ctx.lineTo(tx, ty)
      }
      runLen++
    }
    ctx.stroke()
    if (runLen === 1) {
      ctx.beginPath()
      ctx.arc(singleX, singleY, Math.max(1.2, lineW * 0.85), 0, 2 * Math.PI)
      ctx.fill()
    }

    // Reference guides (e.g. mean) drawn above the trace so they remain
    // legible even when a calm series hugs the reference value.
    drawGuides(ctx, plotLeft, plotRight)

    if (showLiveDot) {
      let lastIdx = -1
      for (let d = n - 1; d >= Math.max(0, n - 5); d--) {
        if (list[d] && list[d].avg !== null && list[d].avg !== undefined) {
          lastIdx = d
          break
        }
      }
      if (lastIdx >= 0) {
        const dotX = plotLeft + lastIdx * step
        const dotY = yFor(list[lastIdx].avg)
        ctx.fillStyle = rgbaCss(lineColor, 0.24)
        ctx.beginPath()
        ctx.arc(dotX, dotY, 4.0, 0, 2 * Math.PI)
        ctx.fill()
        ctx.fillStyle = lineColor
        ctx.beginPath()
        ctx.arc(dotX, dotY, 2.2, 0, 2 * Math.PI)
        ctx.fill()
      }
    }
  }

  function paintLine(ctx, plotLeft, plotRight, topY, baseY) {
    var vals = values || []
    var n = vals.length
    if (n < 2) {
      drawGuides(ctx, plotLeft, plotRight)
      if (n === 1 && vals[0] !== null && vals[0] !== undefined) {
        ctx.fillStyle = lineColor
        ctx.beginPath()
        ctx.arc(plotRight, yFor(vals[0]), Math.max(1.5, lineW), 0, 2 * Math.PI)
        ctx.fill()
      }
      return
    }
    var plotW = plotRight - plotLeft
    var step = plotW / (n - 1)

    if (area) {
      ctx.beginPath()
      let runStart = -1
      let prevX = plotLeft
      for (let a = 0; a < n; a++) {
        const av = vals[a]
        if (av === null || av === undefined) {
          if (runStart >= 0) {
            ctx.lineTo(prevX, baseY)
            ctx.lineTo(runStart, baseY)
            runStart = -1
          }
          continue
        }
        const ax = plotLeft + a * step
        const ay = yFor(av)
        if (runStart < 0) {
          ctx.moveTo(ax, baseY)
          ctx.lineTo(ax, ay)
          runStart = ax
        } else {
          ctx.lineTo(ax, ay)
        }
        prevX = ax
      }
      if (runStart >= 0) {
        ctx.lineTo(prevX, baseY)
        ctx.lineTo(runStart, baseY)
      }
      ctx.closePath()
      const areaGrad = ctx.createLinearGradient(0, topY, 0, baseY)
      areaGrad.addColorStop(0, rgbaCss(fillColor, fillColor.a))
      areaGrad.addColorStop(1, rgbaCss(fillColor, 0.02))
      ctx.fillStyle = areaGrad
      ctx.fill()
    }

    // Reference guides sit over the soft fill and under the live trace.
    drawGuides(ctx, plotLeft, plotRight)

    ctx.lineWidth = lineW
    ctx.lineJoin = "round"
    ctx.lineCap = "round"
    ctx.strokeStyle = lineColor
    ctx.fillStyle = lineColor

    // Stroke continuous runs and paint a dot for isolated single samples so
    // brief bursts surrounded by gaps never vanish.
    var runLen = 0
    var singleX = 0
    var singleY = 0
    ctx.beginPath()
    for (let i = 0; i < n; i++) {
      const v = vals[i]
      if (v === null || v === undefined) {
        if (runLen === 1) {
          ctx.stroke()
          ctx.beginPath()
          ctx.arc(singleX, singleY, Math.max(1.2, lineW * 0.85), 0, 2 * Math.PI)
          ctx.fill()
          ctx.beginPath()
        }
        runLen = 0
        continue
      }
      const x = plotLeft + i * step
      const y = yFor(v)
      if (runLen === 0) {
        ctx.moveTo(x, y)
        singleX = x
        singleY = y
      } else {
        ctx.lineTo(x, y)
      }
      runLen++
    }
    ctx.stroke()
    if (runLen === 1) {
      ctx.beginPath()
      ctx.arc(singleX, singleY, Math.max(1.2, lineW * 0.85), 0, 2 * Math.PI)
      ctx.fill()
    }

    if (showLiveDot) {
      const lastIdx = lastIndexBefore(n, 0)
      if (lastIdx >= 0 && lastIdx >= n - 5) {
        const lx = plotLeft + lastIdx * step
        const ly = yFor(vals[lastIdx])
        ctx.fillStyle = rgbaCss(lineColor, 0.24)
        ctx.beginPath()
        ctx.arc(lx, ly, 4.0, 0, 2 * Math.PI)
        ctx.fill()
        ctx.fillStyle = lineColor
        ctx.beginPath()
        ctx.arc(lx, ly, 2.2, 0, 2 * Math.PI)
        ctx.fill()
      }
    }
  }

  onPaint: {
    var ctx = getContext("2d")
    ctx.reset()
    if (width <= 0 || height <= 0) return

    var plotLeft = padX
    var plotRight = Math.max(plotLeft + 1, width - padX)
    var topY = plotTop()
    var baseY = plotBottom()

    drawGrid(ctx, plotLeft, plotRight, baseY)

    if (mode === "bars") {
      paintBars(ctx, plotLeft, plotRight, topY, baseY)
    } else if (mode === "envelope") {
      paintEnvelope(ctx, plotLeft, plotRight, topY, baseY)
    } else {
      paintLine(ctx, plotLeft, plotRight, topY, baseY)
    }
  }

  function lastIndexBefore(n, from) {
    var vals = values || []
    for (let i = n - 1; i >= from; i--) {
      const v = vals[i]
      if (v !== null && v !== undefined) return i
    }
    return -1
  }
}
