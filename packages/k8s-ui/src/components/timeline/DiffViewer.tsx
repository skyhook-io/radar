import { memo } from 'react'
import { clsx } from 'clsx'
import { ArrowRight, EyeOff, Plus, Minus, RefreshCw } from 'lucide-react'
import type { DiffInfo, FieldChange } from '../../types'
import { codeSideUnknownText, parseRunningCodeField, type GitOpsManager, type RunningCodeFieldChange } from '../../utils/app-code'
import { formatRepoDisplayName } from '../../utils/git-provider-urls'
import { ApproximateTimeMarker, CodeChangeBadge, CodeSetterNote, codeSideText } from '../code/CodeChangeBadge'

interface DiffViewerProps {
  diff: DiffInfo
  compact?: boolean
  /** The workload's GitOps manager (see CodeSetterNote). */
  gitopsManager?: GitOpsManager | 'fluxcd'
}

export const DiffViewer = memo(function DiffViewer({ diff, compact = false, gitopsManager }: DiffViewerProps) {
  if (!diff || diff.fields.length === 0) {
    return null
  }

  if (compact) {
    return (
      <div className="text-xs text-theme-text-secondary flex items-center gap-1">
        <RefreshCw className="w-3 h-3" aria-hidden />
        <span>{diff.summary || `${diff.fields.length} field(s) changed`}</span>
      </div>
    )
  }

  return (
    <div className="space-y-2">
      {/* Summary */}
      {diff.summary && (
        <div className="text-sm font-medium text-theme-text-secondary flex items-center gap-2">
          <RefreshCw className="w-4 h-4 text-blue-400" aria-hidden />
          {diff.summary}
        </div>
      )}

      {/* Field changes */}
      <div className="space-y-1.5">
        {diffRows(diff.fields).map((row, idx) =>
          row.kind === 'keys' ? (
            <KeyListRow key={`${row.field}-${idx}`} row={row} />
          ) : row.kind === 'running' ? (
            <RunningCodeRow key={`${row.field.path}-${idx}`} change={row.change} gitopsManager={gitopsManager} />
          ) : (
            <FieldChangeRow key={`${row.field.path}-${idx}`} field={row.field} />
          ),
        )}
      </div>
    </div>
  )
})

// Secret and ConfigMap diffs report which keys changed as name lists, under
// paths like "data (modified keys)", never values. Rendered as an old→new
// pair, a modified key reads as removed and re-added, so key lists of one
// field are merged into a single row that names what happened to each key.
// "reordered keys" lists modified keys whose value only changed the order of
// its comma-separated entries; those show as "order changed" instead.
const KEY_LIST_PATH = /^(.+) \((added|removed|modified|reordered) keys\)$/

type KeyChange = 'added' | 'removed' | 'modified' | 'reordered'

interface KeyListDiffRow {
  kind: 'keys'
  field: string
  keys: Record<KeyChange, string[]>
}

type DiffRow =
  | KeyListDiffRow
  | { kind: 'field'; field: FieldChange }
  | { kind: 'running'; field: FieldChange; change: RunningCodeFieldChange }

function keyNames(value: unknown): string[] | null {
  if (value === null || value === undefined) return []
  return Array.isArray(value) && value.every((item) => typeof item === 'string') ? value : null
}

function diffRows(fields: FieldChange[]): DiffRow[] {
  const rows: DiffRow[] = []
  const byField = new Map<string, KeyListDiffRow>()
  for (const field of fields) {
    const running = parseRunningCodeField(field)
    if (running) {
      rows.push({ kind: 'running', field, change: running })
      continue
    }
    const match = KEY_LIST_PATH.exec(field.path)
    const oldKeys = keyNames(field.oldValue)
    const newKeys = keyNames(field.newValue)
    if (!match || !oldKeys || !newKeys) {
      rows.push({ kind: 'field', field })
      continue
    }
    const [, base, change] = match
    let row = byField.get(base)
    if (!row) {
      row = { kind: 'keys', field: base, keys: { added: [], removed: [], modified: [], reordered: [] } }
      byField.set(base, row)
      rows.push(row)
    }
    const list = row.keys[change as KeyChange]
    for (const key of [...oldKeys, ...newKeys]) {
      if (!list.includes(key)) list.push(key)
    }
  }
  for (const row of rows) {
    if (row.kind === 'keys' && row.keys.reordered.length > 0) {
      row.keys.modified = row.keys.modified.filter((key) => !row.keys.reordered.includes(key))
    }
  }
  return rows
}

const KEY_CHANGE_LABEL: Record<KeyChange, string> = {
  modified: 'keys changed',
  reordered: 'order changed',
  added: 'added',
  removed: 'removed',
}

function KeyListRow({ row }: { row: KeyListDiffRow }) {
  const parts = (['modified', 'reordered', 'added', 'removed'] as const).filter((change) => row.keys[change].length > 0)
  return (
    <div className="rounded bg-theme-surface/50 border border-theme-border px-3 py-2">
      <div className="text-xs font-mono text-theme-text-tertiary mb-1 break-words [overflow-wrap:anywhere]">{row.field}</div>
      <div className="flex min-w-0 flex-wrap items-center gap-x-2 gap-y-1 text-sm text-theme-text-secondary">
        {parts.map((change, idx) => (
          <span key={change} className="min-w-0 [overflow-wrap:anywhere]">
            {idx > 0 ? <span aria-hidden className="mr-2 text-theme-text-tertiary">·</span> : null}
            {KEY_CHANGE_LABEL[change]}: <span className="font-mono">{row.keys[change].join(', ')}</span>
          </span>
        ))}
      </div>
    </div>
  )
}

interface FieldChangeRowProps {
  field: FieldChange
}

// The backend never sends values it keeps out of the feed (secrets, config
// blobs, large structures); it sends one of these markers instead. Older
// events carry a bare "changed" on both sides.
const HIDDEN_VALUE = '(value hidden)'
const HIDDEN_SET = '(set)'

function hiddenChange(field: FieldChange): 'changed' | 'set' | 'removed' | null {
  const { oldValue, newValue } = field
  const absent = (v: unknown) => v === null || v === undefined
  if ((oldValue === HIDDEN_VALUE && newValue === HIDDEN_VALUE) || (oldValue === 'changed' && newValue === 'changed')) {
    return 'changed'
  }
  if (absent(oldValue) && newValue === HIDDEN_SET) return 'set'
  if (oldValue === HIDDEN_SET && absent(newValue)) return 'removed'
  return null
}

function FieldChangeRow({ field }: FieldChangeRowProps) {
  const hidden = hiddenChange(field)
  if (hidden) {
    const Icon = hidden === 'set' ? Plus : hidden === 'removed' ? Minus : RefreshCw
    return (
      <div className="rounded bg-theme-surface/50 border border-theme-border px-3 py-2">
        <div className="text-xs font-mono text-theme-text-tertiary mb-1 break-words [overflow-wrap:anywhere]">{field.path}</div>
        <div className="flex flex-wrap items-center gap-2 text-sm text-theme-text-secondary">
          <Icon className="w-3.5 h-3.5 shrink-0" aria-hidden />
          <span>{hidden === 'set' ? 'Set' : hidden === 'removed' ? 'Removed' : 'Changed'}</span>
          <span className="inline-flex items-center gap-1 rounded-full bg-theme-elevated px-2 py-0.5 text-xs text-theme-text-tertiary">
            <EyeOff className="w-3 h-3" aria-hidden />
            value hidden
          </span>
        </div>
      </div>
    )
  }

  const isAdded = field.oldValue === null || field.oldValue === undefined
  const isRemoved = field.newValue === null || field.newValue === undefined
  const isModified = !isAdded && !isRemoved

  return (
    <div className="rounded bg-theme-surface/50 border border-theme-border px-3 py-2">
      {/* Field path */}
      <div className="text-xs font-mono text-theme-text-tertiary mb-1 break-words [overflow-wrap:anywhere]">{field.path}</div>

      {/* Values */}
      <div className="flex min-w-0 flex-wrap items-center gap-2 text-sm">
        {isAdded ? (
          <>
            <Plus className="w-3.5 h-3.5 text-green-400 shrink-0" aria-hidden />
            <span className="sr-only">Added value: </span>
            <span className="min-w-0 break-words text-green-400 [overflow-wrap:anywhere]">
              {formatValue(field.newValue)}
            </span>
          </>
        ) : isRemoved ? (
          <>
            <Minus className="w-3.5 h-3.5 text-red-400 shrink-0" aria-hidden />
            <span className="sr-only">Removed value: </span>
            <span className="min-w-0 break-words text-red-400 line-through [overflow-wrap:anywhere]">
              {formatValue(field.oldValue)}
            </span>
          </>
        ) : isModified ? (
          <>
            <span className="sr-only">Old value: </span>
            <span className="min-w-0 break-words text-red-400 line-through [overflow-wrap:anywhere]">
              {formatValue(field.oldValue)}
            </span>
            <ArrowRight className="w-3.5 h-3.5 text-theme-text-tertiary shrink-0" aria-hidden />
            <span className="sr-only">New value: </span>
            <span className="min-w-0 break-words text-green-400 [overflow-wrap:anywhere]">
              {formatValue(field.newValue)}
            </span>
          </>
        ) : null}
      </div>
    </div>
  )
}

function formatValue(value: unknown): string {
  if (value === null || value === undefined) {
    return 'null'
  }
  if (typeof value === 'object') {
    try {
      const str = JSON.stringify(value)
      // Truncate long values
      if (str.length > 100) {
        return str.slice(0, 97) + '...'
      }
      return str
    } catch {
      return String(value)
    }
  }
  return String(value)
}

// A recorded change of a container's running code: the same badge the
// application's Deploys tab shows, who set the image, and why a side names no
// verified commit.
function RunningCodeRow({ change, gitopsManager }: { change: RunningCodeFieldChange; gitopsManager?: GitOpsManager | 'fluxcd' }) {
  // The badge shows the first old side and a count; expanded, every recorded
  // old side is named, with why its commit isn't known.
  const several = change.from.length > 1
  const reasons: Array<{ which: string; text: string | null }> = change.from.map((side) => ({
    which: several ? `Old image ${codeSideText(side).text}` : 'Old image',
    text: codeSideUnknownText(side),
  })).filter((r) => several || r.text !== null)
  const newReason = codeSideUnknownText(change.to)
  if (newReason) reasons.push({ which: 'New image', text: newReason })
  if (change.omittedFrom > 0) {
    reasons.push({ which: `${change.omittedFrom} more old ${change.omittedFrom === 1 ? 'image' : 'images'}`, text: null })
  }
  return (
    <div className="rounded bg-theme-surface/50 border border-theme-border px-3 py-2">
      <div className="mb-1 text-xs text-theme-text-tertiary break-words [overflow-wrap:anywhere]">
        Running code · <span className="font-mono">{change.container}</span>
      </div>
      {/* Inside a clickable timeline card: following a link must not toggle it. */}
      <div onClick={(e) => e.stopPropagation()} className="flex min-w-0 flex-wrap items-center gap-x-2 gap-y-1 text-sm">
        <CodeChangeBadge from={change.from} omittedFrom={change.omittedFrom} to={change.to} rolledBack={change.rolledBack} />
        {change.to.repository && (
          <span className="text-xs text-theme-text-tertiary">{formatRepoDisplayName(change.to.repository)}</span>
        )}
        {change.setBy && <CodeSetterNote setBy={change.setBy} gitopsManager={gitopsManager} />}
        {change.reconstructed && <span className="text-xs text-theme-text-tertiary">from ReplicaSet history</span>}
        {change.approximateTime && <ApproximateTimeMarker />}
      </div>
      {reasons.length > 0 && (
        <ul className="mt-1 space-y-0.5 text-xs text-theme-text-tertiary">
          {reasons.map((r, i) => (
            <li key={`${i}:${r.which}`}>{r.text ? `${r.which}: ${r.text}` : r.which}</li>
          ))}
        </ul>
      )}
    </div>
  )
}

// Inline diff badge for use in event cards
interface DiffBadgeProps {
  diff: DiffInfo
}

export const DiffBadge = memo(function DiffBadge({ diff }: DiffBadgeProps) {
  if (!diff || !diff.summary) {
    return null
  }

  return (
    <span
      className={clsx(
        'badge',
        'bg-skyhook-500/10 text-skyhook-400 border border-skyhook-500/20'
      )}
    >
      <RefreshCw className="w-3 h-3" aria-hidden />
      {diff.summary}
    </span>
  )
})
