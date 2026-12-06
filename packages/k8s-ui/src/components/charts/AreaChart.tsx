import { useCallback, useEffect, useId, useLayoutEffect, useMemo, useRef, useState } from 'react'
import type * as React from 'react'
import { seriesColor, seriesFill, computeShortLabels, seriesDisplayLabels } from './colors'
import { alignedTimeAxisTicks, datesNeedYear, formatFullTimestamp, formatMetricValue, formatTimeAxisLabels, labelWidthEm, type TimeAxisTick } from './format'
import { layoutAnnotations } from './annotations'
import { chartLayout, integerAxisTop, isCountUnit, xLabelMaxWidthEm, yAxisValues } from './axis'
import type { TimeSeries, ReferenceLine, ChartAnnotation } from './types'
import { nearestSample } from './nearestSample'

const useIsomorphicLayoutEffect = typeof window !== 'undefined' ? useLayoutEffect : useEffect

// Below this rendered width the annotation label pills would cover most of the
// plot once the 1000-unit viewBox is scaled down; the lines stay and the label
// text moves into the hover tooltip.
export const ANNOTATION_LABEL_MIN_WIDTH_PX = 420
const ANNOTATION_HOVER_TOLERANCE = 8

/** A time range on the chart's X axis, in unix seconds. */
export interface ChartTimeRange {
  start: number
  end: number
}

export function AreaChart({ series, color, fillColor, unit, referenceLines, annotations, domain, seriesLabels, stepSeconds, layout = 'full', height: dashboardHeight = 240, shadedRanges, selection, onSelectRange }: {
  series: TimeSeries[]
  color: string
  fillColor: string
  unit: string
  referenceLines?: ReferenceLine[]
  /** Vertical markers; only those inside the X domain render. */
  annotations?: ChartAnnotation[]
  /** X axis window in unix seconds. Defaults to the sample extent. */
  domain?: { start: number; end: number }
  /** Expected positive sample interval; omitted evaluations break paths and cannot supply hover values. */
  stepSeconds?: number
  /**
   * Display name per series, parallel to `series`. Pass it when the chart
   * shows a subset of a larger result so names stay distinguishable across
   * the whole result; defaults to names derived from the labels given.
   */
  seriesLabels?: string[]
  /**
   * 'full' is the fixed wide layout every existing caller gets. 'auto' switches
   * to the compact layout (two ticks per axis, larger text, taller plot) when
   * the rendered chart is narrower than ANNOTATION_LABEL_MIN_WIDTH_PX;
   * 'compact' forces it. 'dashboard' uses readable, medium-width axes and
   * keeps text and plot height stable as its container resizes.
   */
  layout?: 'full' | 'auto' | 'compact' | 'dashboard'
  /** Rendered height in px of the 'dashboard' layout; ignored by the others. */
  height?: number
  /** Ranges drawn hatched, e.g. where no sample exists; `label` says why and shows on hover. */
  shadedRanges?: (ChartTimeRange & { label?: string })[]
  /** A selected range, drawn as a band. */
  selection?: ChartTimeRange | null
  /**
   * Enables range selection: drag across the plot, or click to pick the one
   * step-wide window around the pointer (needs `stepSeconds`; clipped at the domain edges).
   */
  onSelectRange?: (range: ChartTimeRange) => void
}) {
  const hatchId = `hatch-${useId().replace(/[^a-zA-Z0-9_-]/g, '')}`
  const [drag, setDrag] = useState<{ from: number; to: number } | null>(null)
  const dragRef = useRef<{ from: number; to: number } | null>(null)
  const svgRef = useRef<SVGSVGElement>(null)
  const [wrapperEl, setWrapperEl] = useState<HTMLDivElement | null>(null)
  const tooltipRef = useRef<HTMLDivElement>(null)
  const [hoverX, setHoverX] = useState<number | null>(null)
  const [keyboardFocus, setKeyboardFocus] = useState(false)
  const [labelsFit, setLabelsFit] = useState(true)
  const [renderedWidth, setRenderedWidth] = useState(0)
  const [tooltipSize, setTooltipSize] = useState<{ width: number; containerWidth: number } | null>(null)
  const multiSeries = series.length > 1
  const compact = layout === 'compact' || (layout === 'auto' && !labelsFit) || (layout === 'dashboard' && renderedWidth > 0 && renderedWidth < 300)
  const countAxis = isCountUnit(unit)

  const chartData = useMemo(() => {
    if (!series.length) return null

    let minTs = Infinity
    let maxTs = -Infinity
    let maxVal = 0
    let minVal = 0

    for (const s of series) {
      for (const dp of s.dataPoints) {
        if (dp.timestamp < minTs) minTs = dp.timestamp
        if (dp.timestamp > maxTs) maxTs = dp.timestamp
        if (dp.value != null && dp.value > maxVal) maxVal = dp.value
        if (dp.value != null && dp.value < minVal) minVal = dp.value
      }
    }

    if (domain && Number.isFinite(domain.start) && Number.isFinite(domain.end) && domain.end > domain.start) {
      minTs = domain.start
      maxTs = domain.end
    }
    if (!Number.isFinite(minTs) || !Number.isFinite(maxTs)) return null
    if (minTs === maxTs) maxTs = minTs + 60
    if (maxVal === 0 && minVal === 0) {
      // Unit-appropriate floor so the Y-axis isn't misleadingly large.
      maxVal = unit === 'cores' ? 0.01 : unit === 'bytes' ? 1024 * 1024 : unit === 'bytes/s' ? 1024 : 1
    }

    // Extend axis to include reference lines so request/limit aren't clipped
    // at the top, which would make usage-vs-limit unreadable.
    if (referenceLines) {
      for (const rl of referenceLines) {
        if (rl.value > maxVal) maxVal = rl.value
      }
    }

    const padding = Math.max(maxVal, -minVal) * 0.1
    // A count axis ends on a whole step so its ticks are integers; other
    // units keep headroom above the maximum.
    const yMax = countAxis && minVal >= 0 ? integerAxisTop(maxVal, compact ? 1 : 4) : maxVal + padding
    const yMin = minVal < 0 ? minVal - padding : 0

    return { minTs, maxTs, yMax, yMin, series }
  }, [series, unit, referenceLines, domain, countAxis, compact])

  // Layout constants. marginLeft sized for the widest expected Y-tick label
  // ("422.4 MiB" etc.) — narrow grid panels squeeze the X axis so labels
  // need extra viewBox-space to survive the down-scale.
  const measured = chartLayout(compact, layout === 'dashboard', renderedWidth)
  const base = layout === 'dashboard' ? { ...measured, height: dashboardHeight } : measured
  const { width, height, marginRight, marginTop, marginBottom, fontSize, yIntervals, xIntervals } = base
  const yValues = chartData ? yAxisValues(chartData.yMin, chartData.yMax, yIntervals, countAxis) : []
  const yLabels = yValues.map(val => formatMetricValue(val, unit))
  // The compact layout's larger text makes a label like "161.5 MiB" wider
  // than the fixed margin, and SVG clips it; grow the margin to the widest
  // label there. The full layout keeps its fixed margin for existing callers.
  const marginLeft = compact || layout === 'dashboard'
    ? Math.max(base.marginLeft, Math.ceil(Math.max(0, ...yLabels.map(label => label.length)) * fontSize * 0.62 + 12))
    : base.marginLeft
  const plotWidth = width - marginLeft - marginRight
  const plotHeight = height - marginTop - marginBottom

  // Coord transforms. When chartData is null (empty series) these return 0;
  // the hooks downstream check chartData and bail to empty results so no
  // bad coords ever reach the DOM.
  const toX = (ts: number) => {
    if (!chartData) return marginLeft
    return marginLeft + ((ts - chartData.minTs) / (chartData.maxTs - chartData.minTs)) * plotWidth
  }
  const toY = (val: number) => {
    if (!chartData) return marginTop + plotHeight
    return marginTop + plotHeight - ((val - chartData.yMin) / (chartData.yMax - chartData.yMin)) * plotHeight
  }

  const yTicks = useMemo(() => {
    if (!chartData) return []
    return yValues.map((val, i) => ({ val, y: toY(val), label: yLabels[i] }))
  }, [chartData, yValues, yLabels])

  const xTicks = useMemo(() => {
    if (!chartData) return []
    const { minTs, maxTs } = chartData
    // A window longer than a day gets ticks on local midnights (and clock
    // hours between) when at least two fit, positioned where they fall; the
    // centred labels are nudged inside the viewBox so an end one isn't clipped.
    const place = (ticks: TimeAxisTick[]) => ticks.map(({ ts, label }) => {
      const halfWidth = (labelWidthEm(label) * fontSize) / 2
      return { ts, x: Math.min(Math.max(toX(ts), halfWidth), width - halfWidth), halfWidth, label, anchor: 'middle' as const }
    })
    const separated = (ticks: TimeAxisTick[]) => place(ticks).every((tick, i, all) =>
      i === 0 || tick.x - tick.halfWidth - (all[i - 1].x + all[i - 1].halfWidth) >= fontSize)
    const aligned = xIntervals >= 2 ? alignedTimeAxisTicks(minTs, maxTs, xIntervals + 1, separated) : null
    if (aligned) return place(aligned)
    // In the compact layout the two labels sit at the plot edges and would
    // otherwise spill past the viewBox.
    const edgeAnchored = compact || layout === 'dashboard'
    const timestamps = Array.from({ length: xIntervals + 1 }, (_, i) => minTs + ((maxTs - minTs) / xIntervals) * i)
    const labels = formatTimeAxisLabels(timestamps, xLabelMaxWidthEm(plotWidth, xIntervals, fontSize, edgeAnchored))
    const multiDay = maxTs - minTs > 24 * 60 * 60
    return timestamps.map((ts, i) => {
      const anchor: 'start' | 'middle' | 'end' = !edgeAnchored ? 'middle' : i === 0 ? 'start' : i === xIntervals ? 'end' : 'middle'
      const halfWidth = (labelWidthEm(labels[i]) * fontSize) / 2
      const x = multiDay && !edgeAnchored ? Math.min(Math.max(toX(ts), halfWidth), width - halfWidth) : toX(ts)
      return { ts, x, label: labels[i], anchor }
    })
  }, [chartData, xIntervals, compact, layout, marginLeft, plotWidth, fontSize, width])

  const paths = useMemo(() => {
    if (!chartData) return []
    // The area fills toward zero, not the plot floor, so a series that dips
    // below zero is shaded on the correct side of the axis.
    const baseline = toY(0)
    const segments: {
      linePath: string
      areaPath: string
      strokeColor: string
      areaFillColor: string
      key: string
    }[] = []

    chartData.series.forEach((s, seriesIdx) => {
      const strokeColor = multiSeries ? seriesColor(seriesIdx, color) : color
      const areaFillColor = multiSeries ? seriesFill(seriesIdx, fillColor) : fillColor

      // Split the series into contiguous runs of finite points. A gap
      // (value === undefined) breaks the path so the line/area visibly stops
      // rather than bridging across missing data or dropping to y=0. Each run
      // becomes its own path segment; a run needs >=2 points to render a line.
      let run: { x: number; y: number }[] = []
      let previousTimestamp: number | undefined
      let runIdx = 0
      const flush = () => {
        if (run.length >= 2) {
          const linePath = run.map((p, i) => `${i === 0 ? 'M' : 'L'}${p.x},${p.y}`).join(' ')
          const areaPath = linePath +
            ` L${run[run.length - 1].x},${baseline}` +
            ` L${run[0].x},${baseline} Z`
          segments.push({
            linePath,
            areaPath,
            strokeColor,
            areaFillColor,
            key: `${seriesIdx}-${runIdx}`,
          })
        }
        run = []
        runIdx++
      }

      for (const dp of s.dataPoints) {
        if (dp.value == null) {
          flush()
          previousTimestamp = undefined
          continue
        }
        if (stepSeconds !== undefined && previousTimestamp !== undefined && dp.timestamp - previousTimestamp > stepSeconds * 1.5) flush()
        run.push({ x: toX(dp.timestamp), y: toY(dp.value) })
        previousTimestamp = dp.timestamp
      }
      flush()
    })

    return segments
  }, [chartData, marginLeft, plotWidth, marginTop, plotHeight, multiSeries, color, fillColor, stepSeconds])

  const placedAnnotations = useMemo(() => {
    if (!chartData || !annotations?.length) return []
    return layoutAnnotations(
      annotations,
      toX,
      { minTs: chartData.minTs, maxTs: chartData.maxTs },
      { left: marginLeft, right: width - marginRight },
    )
  }, [chartData, annotations, width, marginLeft, marginRight])

  useEffect(() => {
    if (!wrapperEl || typeof ResizeObserver === 'undefined') return
    const update = () => {
      const measuredWidth = wrapperEl.getBoundingClientRect().width
      setLabelsFit(measuredWidth >= ANNOTATION_LABEL_MIN_WIDTH_PX)
      setRenderedWidth(measuredWidth)
    }
    update()
    const observer = new ResizeObserver(update)
    observer.observe(wrapperEl)
    return () => observer.disconnect()
  }, [wrapperEl])

  // Hover: only emit a tooltip row when the hovered timestamp lies within
  // the series' actual sample range (with 2× median-step tolerance). Without
  // this filter a series that ended mid-window leaves stale ghost entries.
  const hoverData = useMemo(() => {
    if (!chartData || hoverX === null) return null
    const { minTs, maxTs } = chartData
    const clampedX = Math.max(marginLeft, Math.min(marginLeft + plotWidth, hoverX))
    const frac = (clampedX - marginLeft) / plotWidth
    const ts = minTs + frac * (maxTs - minTs)

    const validSeries = chartData.series
      .map((s, i) => ({ s, i }))
      .filter(({ s }) => s.dataPoints.filter(dp => dp.value != null).length >= 2)

    const allLabels = seriesLabels ?? seriesDisplayLabels(chartData.series)
    const fullLabels = validSeries.map(({ i }) => allLabels[i] ?? `series-${i}`)
    const shortLabels = computeShortLabels(fullLabels)

    const points = validSeries.map(({ s, i }, vi) => {
      const dps = s.dataPoints
      const seriesMin = dps[0].timestamp
      const seriesMax = dps[dps.length - 1].timestamp
      const medianStep = dps.length >= 2
        ? (seriesMax - seriesMin) / (dps.length - 1)
        : 30
      const tolerance = Math.max(medianStep * 2, 60)
      if (ts < seriesMin - tolerance || ts > seriesMax + tolerance) {
        return null
      }
      const closest = nearestSample(dps, ts, stepSeconds)
      if (!closest) return null
      return {
        label: shortLabels[vi],
        fullLabel: fullLabels[vi],
        value: closest.value,
        y: toY(closest.value),
        color: multiSeries ? seriesColor(i, color) : color,
      }
    }).filter((p): p is NonNullable<typeof p> => p !== null)

    const nearbyAnnotations = placedAnnotations.filter(
      p => p.annotation.kind === 'change' && Math.abs(p.x - clampedX) <= ANNOTATION_HOVER_TOLERANCE,
    )

    // Use a screen-pixel hit tolerance for restart overlays so narrow drawers
    // and wide panes feel consistent, and surface only the single nearest marker.
    const restartTolerance = renderedWidth > 0
      ? Math.max(ANNOTATION_HOVER_TOLERANCE, (10 / renderedWidth) * width)
      : ANNOTATION_HOVER_TOLERANCE
    let nearestRestart: (typeof placedAnnotations)[number] | null = null
    let nearestRestartDist = Infinity
    for (const p of placedAnnotations) {
      if (p.annotation.kind !== 'restart') continue
      const dist = Math.abs(p.x - clampedX)
      if (
        dist <= restartTolerance &&
        (dist < nearestRestartDist ||
          (dist === nearestRestartDist &&
            nearestRestart !== null &&
            p.annotation.timestamp > nearestRestart.annotation.timestamp))
      ) {
        nearestRestartDist = dist
        nearestRestart = p
      }
    }

    const shaded = shadedRanges?.find(r => ts >= r.start && ts <= r.end && r.label)

    return { ts, x: clampedX, points, nearbyAnnotations, nearestRestart, shaded }
  }, [hoverX, chartData, placedAnnotations, seriesLabels, marginLeft, plotWidth, marginTop, plotHeight, multiSeries, color, stepSeconds, shadedRanges, renderedWidth, width])

  const pointerX = useCallback((e: { clientX: number }) => {
    const ctm = svgRef.current?.getScreenCTM()
    return ctm ? (e.clientX - ctm.e) / ctm.a : null
  }, [])

  // Measure rendered tooltip & wrapper width before paint so hover tooltips
  // never clip or jump on first frame in narrow drawers or after resizing.
  useIsomorphicLayoutEffect(() => {
    if (!hoverData) return
    const tipEl = tooltipRef.current
    if (!tipEl || !wrapperEl) return
    const nextWidth = tipEl.getBoundingClientRect().width
    const nextContainerWidth = wrapperEl.getBoundingClientRect().width
    if (nextWidth > 0 && nextContainerWidth > 0) {
      setTooltipSize((prev) =>
        prev && Math.abs(prev.width - nextWidth) < 1 && Math.abs(prev.containerWidth - nextContainerWidth) < 1
          ? prev
          : { width: nextWidth, containerWidth: nextContainerWidth },
      )
    }
  }, [hoverData, renderedWidth, wrapperEl])

  const tooltipStyle = useMemo<React.CSSProperties | undefined>(() => {
    if (!hoverData) return undefined
    const containerWidth = renderedWidth > 0 ? renderedWidth : tooltipSize?.containerWidth ?? 0
    if (tooltipSize && containerWidth > 0 && tooltipSize.width > 0) {
      const tipW = Math.min(tooltipSize.width, Math.max(0, containerWidth - 8))
      const cursorPx = (hoverData.x / width) * containerWidth
      const gap = 12
      const pad = 4
      const fitsRight = cursorPx + gap + tipW <= containerWidth - pad
      const fitsLeft = cursorPx - gap - tipW >= pad
      let leftPx: number
      if (fitsRight && (hoverData.x <= width * 0.55 || !fitsLeft)) {
        leftPx = cursorPx + gap
      } else if (fitsLeft) {
        leftPx = cursorPx - gap - tipW
      } else {
        leftPx = Math.max(pad, Math.min(containerWidth - tipW - pad, cursorPx - tipW / 2))
      }
      return { left: `${Math.round(leftPx)}px` }
    }
    return {
      left: `${(hoverData.x / width) * 100}%`,
      transform: hoverData.x > width * 0.55 ? 'translateX(calc(-100% - 12px))' : 'translateX(12px)',
    }
  }, [hoverData, tooltipSize, renderedWidth, width])

  const clampX = (x: number) => Math.max(marginLeft, Math.min(marginLeft + plotWidth, x))
  const tsAt = (x: number) => {
    if (!chartData) return 0
    return chartData.minTs + ((clampX(x) - marginLeft) / plotWidth) * (chartData.maxTs - chartData.minTs)
  }
  const selectAt = (from: number, to: number) => {
    if (!onSelectRange || !chartData) return
    const a = tsAt(Math.min(from, to))
    const b = tsAt(Math.max(from, to))
    if (Math.abs(to - from) >= 6) {
      onSelectRange({ start: Math.round(a), end: Math.round(b) })
    } else if (stepSeconds && stepSeconds > 0) {
      const half = stepSeconds / 2
      onSelectRange({ start: Math.round(Math.max(chartData.minTs, a - half)), end: Math.round(Math.min(chartData.maxTs, a + half)) })
    }
  }
  const cancelDrag = () => {
    dragRef.current = null
    setDrag(null)
  }
  const handlePointerMove = (e: React.PointerEvent<SVGRectElement>) => {
    const x = pointerX(e)
    if (x === null) return
    setHoverX(x)
    if (dragRef.current) {
      dragRef.current = { ...dragRef.current, to: clampX(x) }
      setDrag(dragRef.current)
    }
  }
  const handlePointerDown = (e: React.PointerEvent<SVGRectElement>) => {
    if (e.button !== 0) return
    const x = pointerX(e)
    if (x === null) return
    setHoverX(x)
    if (!onSelectRange) return
    e.currentTarget.setPointerCapture(e.pointerId)
    dragRef.current = { from: clampX(x), to: clampX(x) }
    setDrag(dragRef.current)
  }
  const handlePointerUp = (e: React.PointerEvent<SVGRectElement>) => {
    const current = dragRef.current
    const x = pointerX(e)
    cancelDrag()
    if (e.currentTarget.hasPointerCapture(e.pointerId)) e.currentTarget.releasePointerCapture(e.pointerId)
    if (current && x !== null) selectAt(current.from, clampX(x))
  }
  const handleKeyDown = (e: React.KeyboardEvent<SVGRectElement>) => {
    if (!chartData || !onSelectRange) return
    if (e.key === 'Escape') { cancelDrag(); setHoverX(null); return }
    if (!stepSeconds || stepSeconds <= 0) return
    const x = hoverX ?? marginLeft
    if (e.key === 'ArrowLeft' || e.key === 'ArrowRight') {
      e.preventDefault()
      const step = (stepSeconds / (chartData.maxTs - chartData.minTs)) * plotWidth
      setHoverX(clampX(x + (e.key === 'ArrowRight' ? step : -step)))
    } else if (e.key === 'Enter' || e.key === ' ') {
      e.preventDefault()
      selectAt(x, x)
    }
  }

  // Hook calls above run unconditionally; bail out of rendering only after
  // every hook has been invoked (Rules of Hooks).
  if (!chartData) return null

  const annotationLabelHeight = 14
  const zeroLineY = chartData.yMin < 0 ? toY(0) : null

  return (
    <div className="relative" ref={setWrapperEl}>
      <svg
        ref={svgRef}
        viewBox={`0 0 ${width} ${height}`}
        className="w-full h-full"
        style={layout === 'dashboard' ? { height: dashboardHeight } : undefined}
        preserveAspectRatio="xMidYMid meet"
        data-chart-layout={compact ? 'compact' : 'full'}
      >
        <defs>
          <pattern id={hatchId} width="6" height="6" patternUnits="userSpaceOnUse" patternTransform="rotate(45)">
            <line x1="0" y1="0" x2="0" y2="6" stroke="currentColor" strokeWidth="2" className="text-theme-border" />
          </pattern>
        </defs>

        {/* Grid lines */}
        {yTicks.map((tick, i) => (
          <line
            key={`grid-${i}`}
            x1={marginLeft}
            y1={tick.y}
            x2={width - marginRight}
            y2={tick.y}
            stroke="currentColor"
            className="text-theme-border/30"
            strokeWidth="1"
            strokeDasharray={i === 0 ? undefined : '4 4'}
          />
        ))}

        {zeroLineY !== null && (
          <line
            data-chart-zero-line
            x1={marginLeft}
            y1={zeroLineY}
            x2={width - marginRight}
            y2={zeroLineY}
            stroke="currentColor"
            className="text-theme-border/60"
            strokeWidth="1"
          />
        )}

        {/* Y axis labels */}
        {yTicks.map((tick, i) => (
          <text
            key={`ylabel-${i}`}
            x={marginLeft - 8}
            y={tick.y + 4}
            textAnchor="end"
            className="fill-theme-text-secondary"
            fontSize={fontSize}
            fontFamily="ui-monospace, monospace"
          >
            {tick.label}
          </text>
        ))}

        {/* X axis labels */}
        {xTicks.map((tick, i) => (
          <text
            key={`xlabel-${i}`}
            x={tick.x}
            y={height - 4}
            textAnchor={tick.anchor}
            className="fill-theme-text-secondary"
            fontSize={fontSize}
            fontFamily="ui-monospace, monospace"
          >
            {tick.label}
          </text>
        ))}

        {/* Area fills */}
        {paths.map(p => p && (
          <path
            key={`area-${p.key}`}
            d={p.areaPath}
            fill={p.areaFillColor}
          />
        ))}

        {shadedRanges?.map((r, i) => {
          const x1 = Math.max(marginLeft, toX(r.start))
          const x2 = Math.min(marginLeft + plotWidth, toX(r.end))
          if (x2 <= x1) return null
          return <rect key={`shade-${i}`} data-chart-gap x={x1} y={marginTop} width={x2 - x1} height={plotHeight} fill={`url(#${hatchId})`} opacity="0.7" />
        })}

        {selection && (() => {
          const x1 = Math.max(marginLeft, toX(selection.start))
          const x2 = Math.min(marginLeft + plotWidth, toX(selection.end))
          if (x2 < x1) return null
          return <rect data-chart-selection x={x1} y={marginTop} width={Math.max(2, x2 - x1)} height={plotHeight} fill="currentColor" className="text-accent" opacity="0.15" />
        })()}

        {drag && Math.abs(drag.to - drag.from) >= 2 && (
          <rect
            x={Math.max(marginLeft, Math.min(drag.from, drag.to))}
            y={marginTop}
            width={Math.abs(drag.to - drag.from)}
            height={plotHeight}
            fill="currentColor"
            className="text-accent"
            opacity="0.2"
          />
        )}

        {/* Lines */}
        {paths.map(p => p && (
          <path
            key={`line-${p.key}`}
            d={p.linePath}
            fill="none"
            stroke={p.strokeColor}
            strokeWidth="2"
            strokeLinejoin="round"
          />
        ))}

        {/* Reference lines (request / limit overlays). Label sits on a subtle
            background pill so it stays legible against the chart fill. */}
        {referenceLines?.map((rl, i) => {
          const y = Math.max(marginTop, Math.min(marginTop + plotHeight, toY(rl.value)))
          const stroke = rl.kind === 'limit' ? '#f59e0b' : '#94a3b8'
          const labelText = rl.label
          // Sized to fit common label widths ("limit 384MiB", "request 100m"
          // ≈ 90px at fontSize 11). Conservative to prevent right-edge overlap.
          const labelWidth = labelText.length * 6.5 + 10
          const labelHeight = 14
          const labelX = width - marginRight - labelWidth
          const labelY = Math.max(marginTop + labelHeight + 2, y - 6)
          return (
            <g key={`ref-${i}`}>
              <line
                x1={marginLeft}
                y1={y}
                x2={width - marginRight}
                y2={y}
                stroke={stroke}
                strokeWidth="1"
                strokeDasharray="6 4"
                opacity="0.75"
              />
              <rect
                x={labelX}
                y={labelY - labelHeight + 2}
                width={labelWidth}
                height={labelHeight}
                rx="3"
                fill="currentColor"
                className="text-theme-surface"
                opacity="0.85"
              />
              <text
                x={width - marginRight - 5}
                y={labelY - 2}
                textAnchor="end"
                fontSize="11"
                fontFamily="ui-monospace, monospace"
                fontWeight="500"
                fill={stroke}
              >
                {labelText}
              </text>
            </g>
          )
        })}

        {/* Annotation markers: a vertical line per recorded instant, labelled
            in stacked rows at the top of the plot (restart markers stay subtle
            without label pills and surface in the hover tooltip). */}
        {placedAnnotations.map((placed, i) => {
          const isRestart = placed.annotation.kind === 'restart'
          const labelY = marginTop + placed.row * (annotationLabelHeight + 2)
          const showLabel = !isRestart && labelsFit && !compact && !placed.labelHidden
          return (
            <g
              key={`annotation-${i}`}
              data-chart-annotation={placed.annotation.kind}
              data-chart-annotation-label={showLabel ? 'visible' : 'hidden'}
            >
              <line
                x1={placed.x}
                y1={marginTop}
                x2={placed.x}
                y2={marginTop + plotHeight}
                stroke={isRestart ? '#f59e0b' : 'currentColor'}
                className={isRestart ? undefined : 'text-accent'}
                strokeWidth={isRestart ? '1.25' : '1.5'}
                strokeDasharray="3 3"
                opacity={isRestart ? '0.7' : '0.9'}
              />
              {isRestart && (
                <circle
                  cx={placed.x}
                  cy={marginTop}
                  r="2.5"
                  fill="#f59e0b"
                />
              )}
              {showLabel && (
                <>
                  <rect
                    x={placed.labelX}
                    y={labelY}
                    width={placed.labelWidth}
                    height={annotationLabelHeight}
                    rx="3"
                    fill="currentColor"
                    className="text-theme-surface"
                    opacity="0.9"
                  />
                  <rect
                    x={placed.labelX}
                    y={labelY}
                    width={placed.labelWidth}
                    height={annotationLabelHeight}
                    rx="3"
                    fill="none"
                    stroke="currentColor"
                    className="text-accent/50"
                    strokeWidth="1"
                  />
                  <text
                    x={placed.labelX + 5}
                    y={labelY + annotationLabelHeight - 3.5}
                    fontSize="11"
                    fontFamily="ui-monospace, monospace"
                    fontWeight="500"
                    className="fill-accent-text"
                  >
                    {placed.labelText}
                  </text>
                </>
              )}
            </g>
          )
        })}

        {/* Hover crosshair + dots */}
        {hoverData && (
          <>
            <line
              x1={hoverData.x} y1={marginTop}
              x2={hoverData.x} y2={marginTop + plotHeight}
              stroke="currentColor"
              className="text-theme-text-tertiary"
              strokeWidth="1"
              strokeDasharray="4 4"
            />
            {hoverData.points.map((p, i) => (
              <circle
                key={i}
                cx={hoverData.x} cy={p.y}
                r="4"
                fill={p.color}
                stroke="var(--color-theme-surface, #1a1a2e)"
                strokeWidth="2"
              />
            ))}
          </>
        )}

        {/* Invisible overlay for mouse events — must be last for event capture */}
        <rect
          x={marginLeft} y={marginTop}
          width={plotWidth} height={plotHeight}
          fill="transparent"
          onPointerMove={handlePointerMove}
          onPointerDown={handlePointerDown}
          onPointerUp={handlePointerUp}
          onPointerCancel={cancelDrag}
          onLostPointerCapture={cancelDrag}
          onPointerLeave={(e) => { if (e.pointerType !== 'touch') setHoverX(null) }}
          onMouseLeave={() => setHoverX(null)}
          tabIndex={onSelectRange && stepSeconds && stepSeconds > 0 ? 0 : undefined}
          role={onSelectRange && stepSeconds && stepSeconds > 0 ? 'button' : undefined}
          aria-label={onSelectRange && stepSeconds && stepSeconds > 0 ? 'Select chart interval: use arrow keys to move, then Enter to select' : undefined}
          onKeyDown={handleKeyDown}
          onFocus={() => setKeyboardFocus(true)}
          onBlur={() => { setKeyboardFocus(false); setHoverX(null); cancelDrag() }}
          stroke={keyboardFocus ? 'currentColor' : undefined}
          strokeWidth={keyboardFocus ? 2 : undefined}
          className={keyboardFocus ? 'text-accent' : undefined}
          style={{ cursor: onSelectRange ? 'col-resize' : 'crosshair', touchAction: onSelectRange ? 'none' : undefined }}
        />
      </svg>

      {/* Tooltip outside SVG for HTML rendering */}
      {hoverData && (
        <div
          ref={tooltipRef}
          className="absolute top-0 pointer-events-none z-10 max-w-[calc(100%-8px)]"
          style={tooltipStyle}
        >
          <div className="bg-theme-surface border border-theme-border rounded-lg shadow-lg px-3 py-2 text-xs whitespace-nowrap overflow-hidden">
            <div className="text-theme-text-tertiary mb-1.5 font-mono truncate">
              {formatFullTimestamp(hoverData.ts, datesNeedYear(chartData.maxTs - chartData.minTs))}
            </div>
            {hoverData.nearbyAnnotations.map((placed, i) => (
              <div key={`annotation-${i}`} className="flex items-center gap-2 py-0.5 min-w-0">
                <span className="w-2 h-2 rounded-full shrink-0 bg-accent" />
                <span className="text-accent-text shrink-0">Change recorded</span>
                <span className="text-theme-text-primary font-mono ml-auto pl-3 min-w-0 truncate">
                  {placed.annotation.label}
                </span>
              </div>
            ))}
            {hoverData.shaded && (
              <div className="py-0.5 text-theme-text-secondary truncate">{hoverData.shaded.label}</div>
            )}
            {hoverData.points.map((p, i) => (
              <div key={i} className="flex items-center gap-2 py-0.5 min-w-0">
                <div
                  className="w-2 h-2 rounded-full shrink-0"
                  style={{ backgroundColor: p.color }}
                />
                <span className="text-theme-text-secondary font-mono min-w-0 truncate" title={p.fullLabel}>
                  {p.label}
                </span>
                <span className="text-theme-text-primary font-semibold ml-auto pl-3 shrink-0 tabular-nums">
                  {formatMetricValue(p.value, unit)}
                </span>
              </div>
            ))}
            {hoverData.nearestRestart && (
              <div className="flex flex-wrap items-center gap-x-2 gap-y-0.5 py-0.5 mt-1 pt-1 border-t border-theme-border/60 min-w-0">
                {/* Semantic amber restart status accent matching RestartEventLane */}
                <span className="w-2 h-2 rounded-full shrink-0 bg-amber-500" />
                <span className="text-amber-600 dark:text-amber-400 shrink-0">Restart</span>
                {hoverData.nearestRestart.annotation.detail && (
                  <span className="text-theme-text-secondary font-mono min-w-0 max-w-[140px] truncate">
                    {hoverData.nearestRestart.annotation.detail}
                  </span>
                )}
                <span className="text-theme-text-primary font-mono ml-auto pl-2 whitespace-nowrap shrink-0 tabular-nums">
                  {hoverData.nearestRestart.annotation.label}
                </span>
              </div>
            )}
          </div>
        </div>
      )}
    </div>
  )
}
