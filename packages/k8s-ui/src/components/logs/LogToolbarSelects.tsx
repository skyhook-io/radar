import { ChevronDown } from 'lucide-react'
import { Tooltip } from '../ui/Tooltip'
import { getLogPalette, type LogPalette } from './log-palette'

// See log-palette.ts for why the viewer uses explicit palette classes
// instead of theme-* tokens.
function selectClass(palette: LogPalette): string {
  return `appearance-none ${palette.elevatedBg} ${palette.textPrimary} text-xs rounded px-2 py-1.5 border ${palette.borderLight} focus:outline-none focus:ring-1 focus:ring-blue-500`
}

// ── ContainerSelect ───────────────────────────────────────────────────────────

interface ContainerSelectProps {
  containers: string[]
  value: string
  onChange: (value: string) => void
  /** If true, prepend an "All containers" option with value="" */
  includeAll?: boolean
  /** Dark/light palette selector. Defaults to `true` (dark viewer). */
  isDark?: boolean
  /** Containers to mark as init containers in the list. */
  initContainers?: ReadonlySet<string>
}

export function ContainerSelect({ containers, value, onChange, includeAll = false, isDark = true, initContainers }: ContainerSelectProps) {
  if (containers.length <= 1 && !includeAll) return null
  const palette = getLogPalette(isDark)
  return (
    <div className="relative">
      <select
        value={value}
        onChange={(e) => onChange(e.target.value)}
        className={`${selectClass(palette)} pr-6`}
      >
        {includeAll && <option value="">All containers</option>}
        {containers.map(c => <option key={c} value={c}>{initContainers?.has(c) ? `${c} (init)` : c}</option>)}
      </select>
      <ChevronDown className={`absolute right-1.5 top-1/2 -translate-y-1/2 w-3 h-3 ${palette.textSecondary} pointer-events-none`} />
    </div>
  )
}

// ── LogRangeSelect ────────────────────────────────────────────────────────────

interface LogRangeSelectProps {
  value: string
  onChange: (value: string) => void
  /** Line count options to show. Defaults to [100, 500, 1000, 5000]. */
  lineOptions?: number[]
  tooltip?: string
  /** Dark/light palette selector. Defaults to `true` (dark viewer). */
  isDark?: boolean
  /** When true, the control is greyed out and non-interactive. */
  disabled?: boolean
  disabledReason?: string
}

export const DEFAULT_LOG_LINE_OPTIONS = [100, 500, 1000, 5000]

export function LogRangeSelect({
  value,
  onChange,
  lineOptions = DEFAULT_LOG_LINE_OPTIONS,
  tooltip = 'How many logs to load — by line count or time range',
  isDark = true,
  disabled = false,
  disabledReason,
}: LogRangeSelectProps) {
  const palette = getLogPalette(isDark)
  return (
    <Tooltip content={disabled && disabledReason ? disabledReason : tooltip} position="bottom">
      <div className="relative">
        <select
          value={value}
          onChange={(e) => onChange(e.target.value)}
          disabled={disabled}
          className={`${selectClass(palette)} pr-6 ${disabled ? 'opacity-50 cursor-not-allowed' : ''}`}
        >
          <optgroup label="Lines">
            {lineOptions.map(n => (
              <option key={n} value={String(n)}>
                {n.toLocaleString()} lines
              </option>
            ))}
          </optgroup>
          <optgroup label="Time">
            <option value="since:60">Last 1 min</option>
            <option value="since:300">Last 5 min</option>
            <option value="since:900">Last 15 min</option>
            <option value="since:1800">Last 30 min</option>
            <option value="since:3600">Last 1 hour</option>
          </optgroup>
        </select>
        <ChevronDown className={`absolute right-1.5 top-1/2 -translate-y-1/2 w-3 h-3 ${palette.textSecondary} pointer-events-none ${disabled ? 'opacity-50' : ''}`} />
      </div>
    </Tooltip>
  )
}

// ── HistoryWindowSelect ───────────────────────────────────────────────────────

export const HISTORY_WINDOWS = [
  { value: '1h', label: 'Last 1 hour' },
  { value: '6h', label: 'Last 6 hours' },
  { value: '24h', label: 'Last 24 hours' },
  { value: '7d', label: 'Last 7 days' },
] as const

export function HistoryWindowSelect({ value, onChange, isDark = true }: { value: string; onChange: (value: string) => void; isDark?: boolean }) {
  const palette = getLogPalette(isDark)
  return (
    <Tooltip content="How far back to read from the log store" position="bottom">
      <select value={value} onChange={(e) => onChange(e.target.value)} className={`${selectClass(palette)} pr-5`}>
        {HISTORY_WINDOWS.map(w => <option key={w.value} value={w.value}>{w.label}</option>)}
      </select>
    </Tooltip>
  )
}
