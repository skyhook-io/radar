import { useEffect, useId, useMemo, useRef, useState, type ReactNode } from 'react'
import { clsx } from 'clsx'
import { Badge, type BadgeSeverity } from '../ui/Badge'
import { Collapse, CollapseChevron, disclosurePanelId } from '../ui/Collapse'
import { StatusDot, type StatusTone } from '../ui/status-tone'
import { AlertBanner } from '../ui/drawer-components'
import { SveltosSummaryFacts } from '../resources/renderers/SveltosRenderers'
import {
  readSveltosDelivery, sveltosFeatureFailed, sveltosTargetKey,
  type SveltosClusterRef, type SveltosClusterSummary, type SveltosTargetDelivery, type SveltosTargetState,
} from './sveltos'

// Past this many targets the list gets a search box and state filters.
const FILTER_THRESHOLD = 10
const PAGE = 50
// Problems open on arrival only while there are few enough to read at once.
const MAX_OPEN_PROBLEMS = 3

const STATE_LABEL: Record<SveltosTargetState, string> = {
  failed: 'Failed',
  conflict: 'In conflict',
  wouldConflict: 'Would conflict',
  blocked: 'Blocked',
  provisioning: 'In progress',
  'not-started': 'Not started',
  unknown: 'Unknown',
  paused: 'Paused',
  'dry-run': 'Dry run',
  delivered: 'Delivered',
}
const STATE_ORDER = Object.keys(STATE_LABEL) as SveltosTargetState[]

// A pause or a dry run is the operator's choice, not a problem, so both read
// as neutral context.
const STATE_TONE: Record<SveltosTargetState, { badge: BadgeSeverity; dot: StatusTone }> = {
  failed: { badge: 'error', dot: 'unhealthy' },
  conflict: { badge: 'error', dot: 'unhealthy' },
  wouldConflict: { badge: 'warning', dot: 'degraded' },
  blocked: { badge: 'warning', dot: 'degraded' },
  provisioning: { badge: 'info', dot: 'neutral' },
  'not-started': { badge: 'neutral', dot: 'unknown' },
  unknown: { badge: 'neutral', dot: 'unknown' },
  paused: { badge: 'neutral', dot: 'unknown' },
  'dry-run': { badge: 'neutral', dot: 'unknown' },
  delivered: { badge: 'success', dot: 'healthy' },
}

const PROBLEM_STATES = new Set<SveltosTargetState>(['failed', 'conflict', 'wouldConflict', 'blocked'])

// A Cluster API Cluster and a SveltosCluster can share a namespace and name,
// so a CAPI target carries a prefix; a SveltosCluster keeps the plain form.
export function sveltosTargetParam(ref: Pick<SveltosClusterRef, 'kind' | 'namespace' | 'name'>): string {
  return `${ref.kind === 'Cluster' ? 'capi:' : ''}${ref.namespace}/${ref.name}`
}

// Why the row has its state, taken from the evidence that decided it. Full
// controller output stays in the expanded facts.
function targetReason(row: SveltosTargetDelivery, loading: boolean): string | undefined {
  const status = row.summary?.status
  const releases = status?.helmReleaseSummaries ?? []
  if (row.state === 'failed') {
    if (row.profileFailure) return row.profileFailure
    if (status?.failureMessage) return status.failureMessage
    const release = releases.find(release => release.failureMessage)
    if (release) return `${release.releaseNamespace}/${release.releaseName}: ${release.failureMessage}`
    const feature = row.features.find(sveltosFeatureFailed)
    if (feature) return `${feature.featureID}: ${feature.failureMessage || feature.failureReason || feature.status}`
  }
  if (row.state === 'conflict' || row.state === 'wouldConflict') {
    const conflict = releases.find(release => release.status === 'Conflict')
    if (conflict) return `${conflict.releaseNamespace}/${conflict.releaseName}: ${conflict.conflictMessage || 'claimed by another profile'}`
  }
  if (row.state === 'blocked') return status?.dependencies
  if (!row.summary) {
    if (loading) return 'Checking for a ClusterSummary…'
    if (row.absence === 'not-started') return 'No ClusterSummary yet'
    if (row.absence === 'paused') return 'Paused before Sveltos evaluated this cluster'
    return 'Radar could not verify whether this namespace has a ClusterSummary'
  }
  if (row.state === 'unknown') return 'Delivery status not reported'
}

function firstLine(text: string | undefined): string | undefined {
  return text?.split('\n').find(line => line.trim())?.trim()
}

export function SveltosTargetList({
  delivery, paused, loading = false, renderTarget, renderTargetDetails, targetSearchText, selected, dependsOn, onOpenDependency,
}: {
  delivery: ReturnType<typeof readSveltosDelivery>
  paused: boolean
  loading?: boolean
  /** The target's name, linked to the cluster wherever the host can take the user. */
  renderTarget: (ref: SveltosClusterRef, summary?: SveltosClusterSummary) => ReactNode
  /** Extra per-target context shown when the row is expanded, e.g. how the host matched it. */
  renderTargetDetails?: (ref: SveltosClusterRef, summary?: SveltosClusterSummary) => ReactNode
  /** Additional text the search matches, such as the name the host shows. */
  targetSearchText?: (ref: SveltosClusterRef) => string | undefined
  /** "namespace/name" of a target to open and reveal, e.g. from a deep link. */
  selected?: string
  dependsOn?: string[]
  onOpenDependency?: (profile: string, target: SveltosClusterRef) => void
}) {
  const { rows, cleanup } = delivery
  const panelBase = useId()
  const [query, setQuery] = useState('')
  const [stateFilter, setStateFilter] = useState<SveltosTargetState | undefined>()
  const [shown, setShown] = useState(PAGE)
  const [cleanupOpen, setCleanupOpen] = useState(cleanup.length <= MAX_OPEN_PROBLEMS)
  const [toggled, setToggled] = useState<ReadonlyMap<string, boolean>>(new Map())
  // Which rows start open is decided once, after the first summary read, so a
  // refresh never closes a panel someone is reading.
  const [defaults, setDefaults] = useState<ReadonlySet<string> | null>(null)
  // A new deep link on the same page starts the list over around that target.
  const [prevSelected, setPrevSelected] = useState(selected)
  if (selected !== prevSelected) {
    setPrevSelected(selected)
    setToggled(new Map())
    setDefaults(null)
    setQuery('')
    setStateFilter(undefined)
    setShown(PAGE)
  }

  const selectedRow = selected ? rows.find(row => row.state !== 'cleanup' && sveltosTargetParam(row.ref) === selected) : undefined
  const selectedKey = selectedRow && sveltosTargetKey(selectedRow.ref)
  if (defaults === null && !loading) {
    const problems = rows.filter(row => row.state !== 'cleanup' && PROBLEM_STATES.has(row.state))
    setDefaults(new Set(selectedKey ? [selectedKey]
      : problems.length <= MAX_OPEN_PROBLEMS ? problems.map(row => sveltosTargetKey(row.ref)) : []))
  }
  const openByDefault = defaults ?? new Set(selectedKey ? [selectedKey] : [])
  const isOpenRow = (key: string) => toggled.get(key) ?? openByDefault.has(key)
  const toggle = (key: string) => setToggled(current => new Map(current).set(key, !(current.get(key) ?? openByDefault.has(key))))

  const toggles = useRef(new Map<string, HTMLButtonElement>())
  const revealed = useRef<string | undefined>(undefined)
  useEffect(() => {
    if (loading || !selectedKey || revealed.current === selectedKey) return
    revealed.current = selectedKey
    const button = toggles.current.get(selectedKey)
    button?.closest('li')?.scrollIntoView({ block: 'center' })
    button?.focus({ preventScroll: true })
  }, [loading, selectedKey])

  const counts = useMemo(() => {
    const byState = new Map<SveltosTargetState, number>()
    for (const row of rows) if (row.state !== 'cleanup') byState.set(row.state, (byState.get(row.state) ?? 0) + 1)
    return byState
  }, [rows])
  const filtering = query !== '' || stateFilter !== undefined
  const filterable = rows.length > FILTER_THRESHOLD || filtering
  const needle = query.trim().toLowerCase()
  const matches = rows.filter(row => {
    if (row.state === 'cleanup') return false
    if (stateFilter && row.state !== stateFilter) return false
    return !needle || [sveltosTargetParam(row.ref), targetSearchText?.(row.ref)].some(text => text?.toLowerCase().includes(needle))
  })
  // A deep-linked target is pinned first whatever its rank or page.
  const visible = selectedRow && matches.includes(selectedRow) ? [selectedRow, ...matches.filter(row => row !== selectedRow)] : matches
  const page = visible.slice(0, shown)
  const remaining = visible.length - page.length
  const resetFilters = () => { setQuery(''); setStateFilter(undefined); setShown(PAGE) }
  const chipStates = STATE_ORDER.filter(state => counts.has(state) || state === stateFilter)

  return (
    <div className="space-y-3">
      {selected && !selectedRow && !loading && (
        <p className="text-xs text-theme-text-secondary">
          {delivery.targetsNotEvaluated ? `Sveltos hasn't evaluated this profile's targets, so Radar can't show ${selected}.`
            : `This profile doesn't target ${selected}.`}
        </p>
      )}
      {filterable && (
        <div className="flex flex-wrap items-center gap-2">
          <input
            type="search"
            value={query}
            onChange={event => { setQuery(event.target.value); setShown(PAGE) }}
            placeholder={`Filter ${rows.length} clusters…`}
            aria-label="Filter target clusters"
            className="w-56 rounded border border-theme-border bg-theme-base px-2 py-1 text-xs text-theme-text-primary placeholder:text-theme-text-tertiary"
          />
          <div className="flex flex-wrap gap-1.5" role="group" aria-label="Filter by delivery state">
            {chipStates.map(state => (
              <button
                key={state}
                type="button"
                aria-pressed={stateFilter === state}
                onClick={() => { setStateFilter(current => current === state ? undefined : state); setShown(PAGE) }}
                className={clsx(
                  'inline-flex items-center gap-1.5 rounded-full border px-2 py-0.5 text-xs',
                  stateFilter === state ? 'border-accent text-theme-text-primary' : 'border-theme-border text-theme-text-secondary hover:text-theme-text-primary',
                )}
              >
                <StatusDot tone={STATE_TONE[state].dot} />
                {counts.get(state) ?? 0} {STATE_LABEL[state].toLowerCase()}
              </button>
            ))}
          </div>
          {filtering && <button type="button" onClick={resetFilters} className="text-xs text-accent-text hover:underline">Clear filters</button>}
        </div>
      )}
      {page.length > 0 ? (
        <ul className="divide-y divide-theme-border rounded-lg border border-theme-border">
          {page.map(row => {
            const key = sveltosTargetKey(row.ref)
            const state = row.state as SveltosTargetState
            const isOpen = isOpenRow(key)
            const panelId = disclosurePanelId(panelBase, key)
            const reason = targetReason(row, loading)
            const details = renderTargetDetails?.(row.ref, row.summary)
            return (
              <li key={key} className={clsx(key === selectedKey && 'bg-theme-hover/40')}>
                <div className="flex min-w-0 items-center gap-2 px-2 py-1.5 text-sm">
                  <button
                    ref={element => { if (element) toggles.current.set(key, element); else toggles.current.delete(key) }}
                    type="button" aria-expanded={isOpen} aria-controls={panelId}
                    aria-label={`${isOpen ? 'Hide' : 'Show'} details for ${sveltosTargetParam(row.ref)}`}
                    onClick={() => toggle(key)} className="rounded p-1.5 hover:bg-theme-hover"
                  >
                    <CollapseChevron open={isOpen} className="h-4 w-4" />
                  </button>
                  <span className="min-w-0 max-w-[45%] truncate font-medium text-theme-text-primary">{renderTarget(row.ref, row.summary)}</span>
                  <Badge severity={STATE_TONE[state].badge}>{STATE_LABEL[state]}</Badge>
                  {reason && <span className="min-w-0 flex-1 truncate text-xs text-theme-text-secondary" title={reason}>{firstLine(reason)}</span>}
                </div>
                <Collapse open={isOpen} id={panelId} mountLazily>
                  <div className="space-y-2.5 px-3 pb-3 pl-11">
                    {details && <div className="flex flex-wrap items-center gap-x-3 gap-y-1 text-xs text-theme-text-secondary">{details}</div>}
                    {row.profileFailure && <AlertBanner variant="error" title="Profile reconciliation failed for this cluster" message={row.profileFailure} />}
                    {row.summary ? (
                      <SveltosSummaryFacts summary={row.summary} features={row.features} paused={paused}
                        dependsOn={dependsOn} onOpenDependency={onOpenDependency && (name => onOpenDependency(name, row.ref))} />
                    ) : <p className="text-xs text-theme-text-secondary">{reason}</p>}
                  </div>
                </Collapse>
              </li>
            )
          })}
        </ul>
      ) : rows.some(row => row.state !== 'cleanup') && (
        <p className="text-xs text-theme-text-tertiary">
          No clusters match.{' '}
          {filtering && <button type="button" onClick={resetFilters} className="text-accent-text hover:underline">Clear filters</button>}
        </p>
      )}
      {remaining > 0 && (
        <button type="button" onClick={() => setShown(count => count + PAGE)} className="text-xs text-accent-text hover:underline">
          Show {Math.min(PAGE, remaining)} more{remaining > PAGE ? ` of ${remaining}` : ''}
        </button>
      )}
      {cleanup.length > 0 && (
        <section className="space-y-2">
          <button type="button" aria-expanded={cleanupOpen} aria-controls={`${panelBase}-cleanup`} onClick={() => setCleanupOpen(open => !open)}
            className="inline-flex items-center gap-1.5 text-sm font-medium text-theme-text-primary">
            <CollapseChevron open={cleanupOpen} className="h-4 w-4" />
            Cleanup · {cleanup.length} {cleanup.length === 1 ? 'record' : 'records'}
          </button>
          <Collapse open={cleanupOpen} id={`${panelBase}-cleanup`} mountLazily>
            <ul className="divide-y divide-theme-border rounded-lg border border-theme-border">
              {cleanup.slice(0, PAGE).map(({ ref, summary, unmatched }) => (
                <li key={summary.metadata.uid ?? summary.metadata.name} className="space-y-2.5 p-3">
                  <div className="flex flex-wrap items-center gap-2 text-sm font-medium text-theme-text-primary">
                    {renderTarget(ref, summary)}
                    {unmatched && <Badge severity="neutral">No longer matched</Badge>}
                    {summary.metadata.deletionTimestamp && <Badge severity="warning">Terminating</Badge>}
                  </div>
                  <SveltosSummaryFacts summary={summary} paused={paused} />
                </li>
              ))}
            </ul>
            {cleanup.length > PAGE && <p className="pt-2 text-xs text-theme-text-tertiary">Showing {PAGE} of {cleanup.length} cleanup records.</p>}
          </Collapse>
        </section>
      )}
    </div>
  )
}
