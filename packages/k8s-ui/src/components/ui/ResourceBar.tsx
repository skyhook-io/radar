import { clsx } from 'clsx'
import { type ReactNode } from 'react'
import { openTooltipOnKeyboardFocusOnly, Tooltip } from './Tooltip'

type ColorScheme = 'utilization' | 'count' | 'quiet'

interface ResourceBarProps {
  /** Formatted usage string (e.g., "847m", "2.1Gi", "17") */
  used: string
  /** Formatted total/allocatable string (e.g., "1930m", "7.6Gi", "110"). Omit
   *  when there is no total; `note` can say why. */
  total?: string
  /** Shown in place of the percentage when `percent` is omitted. */
  note?: string
  /** Usage percentage (0–100). Omit when usage is unknown: the track stays
   *  empty and no percentage is shown. */
  percent?: number
  /** Color scheme:
   *  - "utilization": green/yellow/red — node/workload detail surfaces
   *  - "count": blue/yellow
   *  - "quiet": dashboard-calibrated — brand fill, amber only at genuine
   *    scheduling-pressure levels (≥90%), never red. High utilization is a
   *    bin-packing goal, not an incident; alarming it trains amber-blindness. */
  colorScheme?: ColorScheme
  /** Optional marker line position (0–100), e.g., requests as % of allocatable.
   *  Under "quiet" the marker itself turns amber at ≥95% — a cluster whose
   *  requests are at capacity is full to the scheduler even when usage is low. */
  markerPercent?: number
  /** Splits the track into equal bars, one per part, each filled against its own
   *  ceiling (percent) or dashed when it has none (undefined). Stacked layout only. */
  segments?: Array<number | undefined>
  /** Optional tooltip content shown on hover */
  tooltip?: ReactNode
  /** The tooltip as plain text. Lets the keyboard reach a stacked bar's tooltip. */
  tooltipLabel?: string
  /** Layout: "stacked" (default — numbers row above the track) or "inline"
   *  (one row: label · track · percent) for dense cards. Inline requires
   *  `label` and omits the used/total numbers row — put them in `tooltip`. */
  layout?: 'stacked' | 'inline'
  /** Short leading label for the inline layout (e.g. "CPU", "MEM"). */
  label?: string
}

export const UTILIZATION_DANGER_PERCENT = 85

function getBarColor(percent: number, scheme: ColorScheme): string {
  if (scheme === 'count') {
    return percent > 90 ? 'bg-yellow-500' : 'bg-blue-500'
  }
  if (scheme === 'quiet') {
    return percent >= 90 ? 'bg-amber-500' : 'bg-emerald-400'
  }
  if (percent > UTILIZATION_DANGER_PERCENT) return 'bg-red-500'
  if (percent > 60) return 'bg-yellow-500'
  return 'bg-green-500'
}

function getMarkerColor(markerPercent: number, scheme: ColorScheme): string {
  if (scheme === 'quiet' && markerPercent >= 95) return 'bg-amber-500'
  return 'bg-theme-text-primary/85'
}

/** The bar alone. `percent` undefined draws an empty track; `dashed` marks a part without a ceiling. */
export function ResourceTrack({
  percent,
  colorScheme = 'utilization',
  markerPercent,
  thin,
  dashed,
  className,
}: Pick<ResourceBarProps, 'percent' | 'colorScheme' | 'markerPercent'> & { thin?: boolean; dashed?: boolean; className?: string }) {
  const clampedPercent = percent !== undefined && Number.isFinite(percent) ? Math.max(0, Math.min(percent, 100)) : 0
  const hasMarker = markerPercent != null && Number.isFinite(markerPercent) && markerPercent > 0 && markerPercent <= 100
  return (
    <div className={clsx('relative', className)}>
      <div className={clsx('rounded-full border border-theme-border overflow-hidden', dashed ? 'border-dashed' : 'bg-theme-elevated', thin ? 'h-1' : 'h-1.5')}>
        <div
          className={clsx('h-full rounded-full transition-[width] duration-300 ease-out', getBarColor(clampedPercent, colorScheme))}
          style={{ width: `${clampedPercent}%` }}
        />
      </div>
      {hasMarker && (
        <div
          aria-hidden="true"
          data-marker-percent={markerPercent}
          className={clsx(
            'pointer-events-none absolute w-[2px] rounded-full ring-1 ring-theme-surface/80',
            thin ? '-top-[1px] h-[calc(100%+2px)]' : '-top-[2px] h-[calc(100%+4px)]',
            getMarkerColor(markerPercent, colorScheme),
          )}
          style={{ left: `clamp(0px, calc(${markerPercent}% - 1px), calc(100% - 2px))` }}
        />
      )}
    </div>
  )
}

export function ResourceBar({
  used,
  total,
  note,
  percent,
  colorScheme = 'utilization',
  markerPercent,
  segments,
  tooltip,
  tooltipLabel,
  layout = 'stacked',
  label,
}: ResourceBarProps) {
  const track = segments ? (
    <div className="flex gap-[3px]">
      {segments.map((part, i) => <ResourceTrack key={i} percent={part} colorScheme={colorScheme} dashed={part === undefined} className="min-w-[4px] flex-1" />)}
    </div>
  ) : (
    <ResourceTrack percent={percent} colorScheme={colorScheme} markerPercent={markerPercent} thin={layout === 'inline'} className={layout === 'inline' ? 'min-w-16 flex-1' : undefined} />
  )

  const bar =
    layout === 'inline' ? (
      <div className={clsx('flex items-center gap-1.5 min-w-0', tooltip && 'w-full')}>
        <span className="w-7 shrink-0 text-[10px] font-medium uppercase tracking-wide text-theme-text-tertiary">{label}</span>
        {track}
        <span className="w-8 shrink-0 text-right text-[10.5px] font-mono tabular-nums text-theme-text-secondary">
          {percent !== undefined && `${Math.round(percent)}%`}
        </span>
      </div>
    ) : (
      <div
        className={clsx('flex flex-col gap-0.5 min-w-0', tooltip && 'w-full', tooltipLabel && 'focus-visible:outline focus-visible:outline-2 focus-visible:outline-skyhook-500')}
        {...(tooltipLabel ? { tabIndex: 0, role: 'note', 'aria-label': tooltipLabel, onFocus: openTooltipOnKeyboardFocusOnly } : undefined)}
      >
        <div className="flex items-baseline justify-between gap-1">
          <span className="text-xs font-mono text-theme-text-secondary truncate">
            {total === undefined ? used : `${used} / ${total}`}
          </span>
          {percent !== undefined && (
            <span className="text-[10px] font-mono text-theme-text-tertiary shrink-0">
              {Math.round(percent)}%
            </span>
          )}
          {percent === undefined && note && <span className="text-[10px] text-theme-text-tertiary truncate">{note}</span>}
        </div>
        {track}
      </div>
    )

  // Tooltip's wrapper is inline-flex: it sizes the row to its content (hence
  // w-full on the row, or the track collapses to the labels' width) and it is
  // inline-level, so the block div keeps sibling bars stacked instead of
  // sharing one line. align-top drops the baseline gap above a stacked bar,
  // which would set it lower than one without a tooltip.
  if (tooltip) {
    return (
      <div className="min-w-0">
        <Tooltip content={tooltip} delay={200} position="top" wrapperClassName={clsx('w-full min-w-0', layout === 'stacked' && 'align-top')}>
          {bar}
        </Tooltip>
      </div>
    )
  }

  return bar
}
