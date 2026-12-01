import { memo } from 'react'
import { clsx } from 'clsx'
import { ArrowRight, EyeOff, Plus, Minus, RefreshCw } from 'lucide-react'
import type { DiffInfo, FieldChange } from '../../types'
import { stripTrailingSlashes } from '../../utils/url-path'

interface DiffViewerProps {
  diff: DiffInfo
  compact?: boolean
}

export const DiffViewer = memo(function DiffViewer({ diff, compact = false }: DiffViewerProps) {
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

type DiffRow = KeyListDiffRow | { kind: 'field'; field: FieldChange }

function keyNames(value: unknown): string[] | null {
  if (value === null || value === undefined) return []
  return Array.isArray(value) && value.every((item) => typeof item === 'string') ? value : null
}

function diffRows(fields: FieldChange[]): DiffRow[] {
  const rows: DiffRow[] = []
  const byField = new Map<string, KeyListDiffRow>()
  for (const field of fields) {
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
  // Two sides that would read the same (a rebuild, or a tag re-pushed to a new
  // image) show their digests so the change stays visible.
  const includeForge = isModified && runningCodeForgeCollision(field)
  const includeDigest = isModified && (
    runningCodeSameRepoAndCommit(field)
    || (field.path.startsWith('running.')
      && formatValue(field.oldValue, field.path, false, includeForge) === formatValue(field.newValue, field.path, false, includeForge))
  )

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
              {formatValue(field.newValue, field.path)}
            </span>
          </>
        ) : isRemoved ? (
          <>
            <Minus className="w-3.5 h-3.5 text-red-400 shrink-0" aria-hidden />
            <span className="sr-only">Removed value: </span>
            <span className="min-w-0 break-words text-red-400 line-through [overflow-wrap:anywhere]">
              {formatValue(field.oldValue, field.path)}
            </span>
          </>
        ) : isModified ? (
          <>
            <span className="sr-only">Old value: </span>
            <span className="min-w-0 break-words text-red-400 line-through [overflow-wrap:anywhere]">
              {formatValue(field.oldValue, field.path, includeDigest, includeForge)}
            </span>
            <ArrowRight className="w-3.5 h-3.5 text-theme-text-tertiary shrink-0" aria-hidden />
            <span className="sr-only">New value: </span>
            <span className="min-w-0 break-words text-green-400 [overflow-wrap:anywhere]">
              {formatValue(field.newValue, field.path, includeDigest, includeForge)}
            </span>
          </>
        ) : null}
      </div>
    </div>
  )
}

function formatValue(value: unknown, path?: string, includeDigest = false, includeForge = false): string {
  if (value === null || value === undefined) {
    return 'null'
  }
  if (path?.startsWith('running.') && typeof value === 'object') {
    return formatRunningCodeValue(value, includeDigest, includeForge)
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

interface RunningCodeFact {
  value?: string
  suspect?: string
}

interface RunningCodeSide {
  digest?: string
  image?: string
  repository?: RunningCodeFact
  revision?: RunningCodeFact
  revisionCandidate?: RunningCodeFact
  unknown?: string
  // The field manager that last wrote the container's image, as recorded.
  setBy?: { manager: string; operation?: string; time?: string }
  // Rebuilt from a Deployment's ReplicaSets after a restart; a side may then
  // name only its image, with no digest.
  reconstructed?: boolean
}

function normalizedRunningCodeRepo(side: RunningCodeSide): string {
  const withoutScheme = (side.repository?.value ?? '').trim().replace(/^[a-zA-Z][a-zA-Z0-9+.-]*:\/\//, '')
  return stripTrailingSlashes(stripTrailingSlashes(withoutScheme).toLowerCase().replace(/\.git$/, ''))
}

// A suspect commit (one a base image may have set, or one missing its
// repository) reads as unverified, and a suspect repository is not named.
function verifiedCommit(side: RunningCodeSide): string | undefined {
  return side.revision?.suspect ? undefined : side.revision?.value || undefined
}

function runningCodeRepo(side: RunningCodeSide, includeForge = false): string {
  if (side.repository?.suspect) return ''
  const withoutScheme = (side.repository?.value ?? '').trim().replace(/^[a-zA-Z][a-zA-Z0-9+.-]*:\/\//, '')
  const stripped = stripTrailingSlashes(stripTrailingSlashes(withoutScheme).replace(/\.git$/i, ''))
  if (includeForge) return stripped
  return stripped.replace(/^(github\.com|gitlab\.com|bitbucket\.org)\//i, '')
}

function runningCodeShortDigest(side: RunningCodeSide): string | undefined {
  return side.digest?.split('@').pop()?.slice(0, 19) || undefined
}

function runningCodeSides(value: unknown): RunningCodeSide[] {
  if (!value || typeof value !== 'object') return []
  return (Array.isArray(value) ? value : [value]) as RunningCodeSide[]
}

function runningCodeSameRepoAndCommit(field: FieldChange): boolean {
  if (!field.path.startsWith('running.')) return false
  const oldSides = runningCodeSides(field.oldValue)
  const newSides = runningCodeSides(field.newValue)
  if (oldSides.length === 0 || newSides.length !== 1) return false
  const newSide = newSides[0]
  const newRev = verifiedCommit(newSide)?.toLowerCase()
  if (!newRev) return false
  const newRepo = normalizedRunningCodeRepo(newSide)
  return oldSides.some((oldSide) => {
    const oldRev = verifiedCommit(oldSide)?.toLowerCase()
    if (!oldRev) return false
    const sameRev = oldRev === newRev || oldRev.startsWith(newRev) || newRev.startsWith(oldRev)
    return sameRev && normalizedRunningCodeRepo(oldSide) === newRepo
  })
}

function runningCodeForgeCollision(field: FieldChange): boolean {
  if (!field.path.startsWith('running.')) return false
  const oldSides = runningCodeSides(field.oldValue)
  const newSides = runningCodeSides(field.newValue)
  if (oldSides.length === 0 || newSides.length === 0) return false
  return oldSides.some((oldSide) => {
    const oldShort = runningCodeRepo(oldSide).toLowerCase()
    const oldNorm = normalizedRunningCodeRepo(oldSide)
    if (!oldShort || !oldNorm) return false
    return newSides.some((newSide) => {
      const newShort = runningCodeRepo(newSide).toLowerCase()
      const newNorm = normalizedRunningCodeRepo(newSide)
      return newShort === oldShort && newNorm !== '' && newNorm !== oldNorm
    })
  })
}

// A running-code side reads as "owner/repo abc1234", falling back to the
// digest when the image named no commit. When old and new sides share the same
// repo and commit (a rebuild), include the short digest so both sides differ.
function formatRunningCodeSide(side: RunningCodeSide, includeDigest = false, includeForge = false): string {
  const repo = runningCodeRepo(side, includeForge)
  const commit = verifiedCommit(side)?.slice(0, 7)
  const digest = runningCodeShortDigest(side)
  if (commit) {
    const base = repo ? `${repo} ${commit}` : commit
    return includeDigest && digest ? `${base} (${digest})` : base
  }
  const suspectCommit = side.revision?.value?.slice(0, 7)
  const candidate = side.revisionCandidate?.value?.slice(0, 7)
  if (suspectCommit || candidate) {
    const unverified = suspectCommit ? `${suspectCommit} (unverified)` : `tag ${candidate} (unverified)`
    const base = `${repo ? `${repo} ` : ''}${unverified}`
    return includeDigest && digest ? `${base} (${digest})` : base
  }
  const label = repo ? `${repo} ${digest ?? side.image ?? ''}`.trim() : digest ?? side.image ?? 'unknown image'
  return side.unknown ? `${label} (commit unknown)` : label
}

function formatRunningCodeValue(value: object, includeDigest = false, includeForge = false): string {
  const sides = (Array.isArray(value) ? value : [value]) as RunningCodeSide[]
  return sides.map((side) => formatRunningCodeSide(side, includeDigest, includeForge)).join(', ')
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
