import { clsx } from 'clsx'
import { AlertTriangle, History, ListFilter, Tag, X } from 'lucide-react'
import { parseCustomColumnKey } from '../../utils/custom-columns'
import { Tooltip } from '../ui/Tooltip'
import { PRINTER_COLUMN_PREFIX } from './printer-columns'

export interface ActiveFilterBarProps {
  columnFilters: Record<string, string[]>
  columnFilterExcludes: Record<string, boolean>
  /** Active column filters no row has a value for. */
  valuelessFilters?: ReadonlySet<string>
  /** Parts of a link's filters that couldn't be read at all. */
  unreadableFilters?: readonly string[]
  onClearUnreadable?: () => void
  problemFilters: string[]
  labelSelector: string
  onClearColumn: (key: string) => void
  onClearProblems: () => void
  onClearLabels: () => void
  restored?: boolean
  onClearAll?: () => void
  className?: string
}

const FILTER_CHIP = 'flex items-center gap-1 px-2 py-1 text-xs selection selection-text rounded-md hover:selection-strong transition-colors'
const WARNING_CHIP = 'flex items-center gap-1 px-2 py-1 text-xs rounded-md border border-dashed border-theme-border bg-theme-elevated text-warning-text hover:bg-theme-hover transition-colors'

function columnName(key: string): string {
  const custom = parseCustomColumnKey(key)
  if (!custom) return key.startsWith(PRINTER_COLUMN_PREFIX) ? key.slice(PRINTER_COLUMN_PREFIX.length) : key
  return `${custom.source === 'label' ? 'Label' : 'Annotation'} ${custom.path}`
}

function decoded(part: string): string {
  try { return decodeURIComponent(part) } catch { return part }
}

export function ActiveFilterBar({
  columnFilters,
  columnFilterExcludes,
  valuelessFilters,
  unreadableFilters = [],
  onClearUnreadable,
  problemFilters,
  labelSelector,
  onClearColumn,
  onClearProblems,
  onClearLabels,
  restored = false,
  onClearAll,
  className,
}: ActiveFilterBarProps) {
  const activeColEntries = Object.entries(columnFilters).filter(([, vals]) => vals.length > 0)
  const hasChips = activeColEntries.length > 0 || problemFilters.length > 0 || !!labelSelector || unreadableFilters.length > 0
  if (!hasChips && !restored) return null

  return (
    <div className={clsx('flex flex-wrap items-center gap-1.5', className)}>
      {restored && (
        <span className="flex items-center gap-1 text-xs text-theme-text-tertiary">
          <History className="w-3 h-3" />
          <span>Filters restored from your last visit.</span>
          {onClearAll && (
            <button
              type="button"
              onClick={onClearAll}
              className="text-theme-text-secondary hover:text-theme-text-primary underline underline-offset-2"
            >
              Clear
            </button>
          )}
        </span>
      )}
      {activeColEntries.map(([key, vals]) => {
        const valueless = valuelessFilters?.has(key)
        const Icon = valueless ? AlertTriangle : ListFilter
        const exclude = columnFilterExcludes[key]
        const chip = (
          <button
            type="button"
            key={key}
            onClick={() => onClearColumn(key)}
            className={valueless ? WARNING_CHIP : FILTER_CHIP}
          >
            <Icon className="w-3 h-3" />
            <span>
              {columnName(key)}: {exclude ? 'not ' : ''}{vals.join(', ')}
              {valueless && (exclude ? ' (hides nothing here)' : ' (no row can match)')}
            </span>
            <X className="w-3 h-3" />
          </button>
        )
        return valueless
          ? <Tooltip key={key} content={`This list has nothing to filter on for “${columnName(key)}”, so ${exclude ? 'this hides nothing' : 'no row matches'}.`}>{chip}</Tooltip>
          : chip
      })}
      {unreadableFilters.length > 0 && (
        <button type="button" onClick={onClearUnreadable} className={WARNING_CHIP}>
          <AlertTriangle className="w-3 h-3" />
          <span>{unreadableFilters.map(decoded).join(', ')} (not applied: this part of the link is incomplete)</span>
          <X className="w-3 h-3" />
        </button>
      )}
      {problemFilters.length > 0 && (
        <button
          type="button"
          onClick={onClearProblems}
          className="flex items-center gap-1 px-2 py-1 text-xs bg-red-500/15 text-red-700 dark:text-red-300 rounded-md hover:bg-red-500/25 transition-colors"
        >
          <AlertTriangle className="w-3 h-3" />
          <span>Problems: {problemFilters.join(', ')}</span>
          <X className="w-3 h-3" />
        </button>
      )}
      {labelSelector && (
        <button
          type="button"
          onClick={onClearLabels}
          className="flex items-center gap-1 px-2 py-1 text-xs bg-green-500/15 text-green-700 dark:text-green-300 rounded-md hover:bg-green-500/25 transition-colors"
        >
          <Tag className="w-3 h-3" />
          <span>{labelSelector}</span>
          <X className="w-3 h-3" />
        </button>
      )}
    </div>
  )
}
