import { useState, useMemo, useRef, useEffect, useId, type Dispatch, type SetStateAction } from 'react'
import { ShieldAlert, AlertTriangle, CheckCircle2, ExternalLink, MoreHorizontal, EyeOff, Layers } from 'lucide-react'
import { clsx } from 'clsx'
import type { AuditFinding } from './AuditAlerts'
import { BP_CATEGORY_BADGE, DEFAULT_BADGE_COLOR } from '../../utils/badge-colors'
import { EmptyState } from '../ui/EmptyState'
import { SearchBox } from '../ui/SearchBox'
import { FilterPill } from '../ui/FilterPill'
import { pluralize } from '../../utils/pluralize'
import { SEVERITY_TEXT_CLASS } from '../checks/severity'
import { Collapse, CollapseChevron, useDisclosure, disclosurePanelId } from '../ui/Collapse'
import { PopoverSurface } from '../ui/PopoverSurface'

const CATEGORIES = ['Security', 'Reliability', 'Efficiency'] as const
const RAW_SEVERITIES = ['danger', 'warning'] as const

export interface ResourceGroup {
  kind: string
  namespace: string
  name: string
  /** Raw compatibility counts; warning renders as Medium and danger as High. */
  warning: number
  danger: number
  findings: AuditFinding[]
}

export interface CheckMeta {
  id: string
  title: string
  description: string
  remediation: string
  frameworks?: string[]
  references?: CheckReference[]
  /** Finding means the specific resource is broken (reference-integrity /
   *  lifecycle), worth a per-resource topology/list badge — vs posture /
   *  best-practice checks that fire near-universally. Set by the backend registry. */
  badgeWorthy?: boolean
}

/** An authoritative link for a check (K8s docs, CIS, NSA/CISA, …). */
export interface CheckReference {
  label: string
  url: string
}

export interface AuditFindingsTableProps {
  groups?: ResourceGroup[]
  findings?: AuditFinding[]
  checks?: Record<string, CheckMeta>
  onResourceClick?: (kind: string, namespace: string, name: string) => void
  onHideCheck?: (checkID: string, title: string) => void
  onHideCategory?: (category: string) => void
  onHideNamespace?: (namespace: string) => void
  /** When true, render a Cluster column on flat findings rows. Set this
   *  when findings come from multiple clusters (cross-cluster aggregation).
   *  Each finding's clusterId/clusterName fields populate the column.
   *  (Currently flat-rows only; grouped views don't surface a Cluster
   *  column today.) */
  multiCluster?: boolean
  /** Click-through for cluster-name links in the multi-cluster view.
   *  Defaults to no-op; multi-cluster hosts pass a navigator that opens
   *  the cluster's per-cluster audit page. */
  onClusterClick?: (clusterId: string) => void
}

export function AuditFindingsTable({ groups, findings, checks, onResourceClick, onHideCheck, onHideCategory, onHideNamespace, multiCluster, onClusterClick }: AuditFindingsTableProps) {
  const [categoryFilter, setCategoryFilter] = useState<Set<string>>(new Set())
  const [severityFilter, setSeverityFilter] = useState<Set<string>>(new Set())
  const [frameworkFilter, setFrameworkFilter] = useState<Set<string>>(new Set())
  const [searchTerm, setSearchTerm] = useState('')
  const [expanded, setExpanded] = useState<Set<string>>(new Set())
  const [expandedNS, setExpandedNS] = useState<Set<string>>(new Set())
  // Namespace rows are mapped inline, so they can't each call useDisclosure;
  // one generated prefix plus the namespace keeps aria-controls unique.
  const nsPanelBase = useId()
  const [groupByNS, setGroupByNS] = useState(false)

  const toggleInSet = (setter: Dispatch<SetStateAction<Set<string>>>, value: string) => {
    setter(prev => {
      const next = new Set(prev)
      if (next.has(value)) next.delete(value)
      else next.add(value)
      return next
    })
  }

  const clearChipFilters = () => {
    setCategoryFilter(new Set())
    setSeverityFilter(new Set())
    setFrameworkFilter(new Set())
  }

  const clearAllFilters = () => {
    clearChipFilters()
    setSearchTerm('')
  }

  // Compute totals from whichever data source we have
  const allFindings = useMemo(() => {
    if (groups) return groups.flatMap(g => g.findings)
    return findings ?? []
  }, [groups, findings])

  const totalHighCount = allFindings.filter(f => f.severity === 'danger').length
  const totalMediumCount = allFindings.filter(f => f.severity === 'warning').length

  // Derive available frameworks from checks metadata
  const frameworks = useMemo(() => {
    if (!checks) return []
    const set = new Set<string>()
    Object.values(checks).forEach(c => c.frameworks?.forEach(f => set.add(f)))
    return Array.from(set).sort()
  }, [checks])

  const searchLower = searchTerm.toLowerCase()

  // Match a finding against category/severity/framework filters.
  // Within a dimension, multiple selected values are OR'd. Across dimensions, AND.
  const matchesFinding = (f: AuditFinding) => {
    if (categoryFilter.size > 0 && !categoryFilter.has(f.category)) return false
    if (severityFilter.size > 0 && !severityFilter.has(f.severity)) return false
    if (frameworkFilter.size > 0 && checks) {
      const fws = checks[f.checkID]?.frameworks
      if (!fws || !fws.some(fw => frameworkFilter.has(fw))) return false
    }
    return true
  }

  // Match a resource group against search term
  const matchesSearch = (g: ResourceGroup) => {
    if (!searchLower) return true
    if (g.name.toLowerCase().includes(searchLower)) return true
    if (g.namespace.toLowerCase().includes(searchLower)) return true
    if (g.kind.toLowerCase().includes(searchLower)) return true
    return g.findings.some(f => f.message.toLowerCase().includes(searchLower))
  }

  // Filter groups: a group is visible if it matches search AND has findings matching filters
  const filteredGroups = useMemo(() => {
    if (!groups) return undefined
    return groups
      .filter(g => matchesSearch(g))
      .map(g => {
        const filtered = g.findings.filter(matchesFinding)
        if (filtered.length === 0) return null
        return { ...g, findings: filtered, danger: filtered.filter(f => f.severity === 'danger').length, warning: filtered.filter(f => f.severity === 'warning').length }
      })
      .filter((g): g is ResourceGroup => g !== null)
  }, [groups, categoryFilter, severityFilter, frameworkFilter, searchLower]) // eslint-disable-line react-hooks/exhaustive-deps

  // Filter flat findings (fallback mode)
  const filteredFindings = useMemo(() => {
    if (groups) return undefined
    return (findings ?? []).filter(f => {
      if (!matchesFinding(f)) return false
      if (searchLower && !f.message.toLowerCase().includes(searchLower) && !f.name.toLowerCase().includes(searchLower)) return false
      return true
    })
  }, [groups, findings, categoryFilter, severityFilter, frameworkFilter, checks, searchLower]) // eslint-disable-line react-hooks/exhaustive-deps

  const toggle = (key: string) => {
    setExpanded(prev => {
      const next = new Set(prev)
      if (next.has(key)) next.delete(key)
      else next.add(key)
      return next
    })
  }

  // Compute counts from filtered results (so summary reflects active filters)
  const hasActiveChipFilters = categoryFilter.size > 0 || severityFilter.size > 0 || frameworkFilter.size > 0
  const hasActiveFilters = hasActiveChipFilters || searchTerm !== ''
  const filteredAllFindings = filteredGroups
    ? filteredGroups.flatMap(g => g.findings)
    : filteredFindings ?? []
  const highCount = hasActiveFilters ? filteredAllFindings.filter(f => f.severity === 'danger').length : totalHighCount
  const mediumCount = hasActiveFilters ? filteredAllFindings.filter(f => f.severity === 'warning').length : totalMediumCount

  // Group resources by namespace when enabled
  const namespacedGroups = useMemo(() => {
    if (!groupByNS || !filteredGroups) return undefined
    const nsMap = new Map<string, ResourceGroup[]>()
    for (const g of filteredGroups) {
      const ns = g.namespace || '(cluster-scoped)'
      const list = nsMap.get(ns) || []
      list.push(g)
      nsMap.set(ns, list)
    }
    // Sort namespaces: most severe first
    return Array.from(nsMap.entries()).sort((a, b) => {
      const aHigh = a[1].reduce((n, g) => n + g.danger, 0)
      const bHigh = b[1].reduce((n, g) => n + g.danger, 0)
      if (aHigh !== bHigh) return bHigh - aHigh
      return a[0].localeCompare(b[0])
    })
  }, [groupByNS, filteredGroups])

  const toggleNS = (ns: string) => {
    const isOpening = !expandedNS.has(ns)
    setExpandedNS(prev => {
      const next = new Set(prev)
      if (next.has(ns)) next.delete(ns)
      else next.add(ns)
      return next
    })
    // When opening a namespace, auto-expand all its resource groups
    if (isOpening && namespacedGroups) {
      const nsEntry = namespacedGroups.find(([n]) => n === ns)
      if (nsEntry) {
        setExpanded(prev => {
          const next = new Set(prev)
          for (const g of nsEntry[1]) {
            next.add(`${g.kind}/${g.namespace}/${g.name}`)
          }
          return next
        })
      }
    }
  }

  // Auto-enable grouping for large result sets; auto-expand all in flat view
  const resourceCount = filteredGroups?.length ?? 0
  useEffect(() => {
    if (resourceCount > 20) {
      setGroupByNS(true)
    } else if (filteredGroups) {
      // Small result set — start with all resource groups expanded
      setExpanded(new Set(filteredGroups.map(g => `${g.kind}/${g.namespace}/${g.name}`)))
    }
  }, []) // eslint-disable-line react-hooks/exhaustive-deps

  const isEmpty = filteredGroups ? filteredGroups.length === 0 : (filteredFindings?.length ?? 0) === 0
  const totalEmpty = allFindings.length === 0

  return (
    <div className="flex flex-col gap-4">
      {/* Toolbar */}
      <div className="flex flex-col gap-2 px-4 py-3 border-b border-theme-border bg-theme-well rounded-xl shrink-0">
        {/* Row 1: Counts + Search + View toggle */}
        <div className="flex items-center gap-4">
          <SummaryBadge label="High" count={highCount} color={SEVERITY_TEXT_CLASS.high} />
          <SummaryBadge label="Medium" count={mediumCount} color={SEVERITY_TEXT_CLASS.medium} />

          <SearchBox value={searchTerm} onChange={setSearchTerm} scope="audit" shortcutId="audit-search" className="w-64" />

          <div className="flex-1" />

          {groups && (
            <div className="flex items-center gap-1.5">
              <button
                onClick={() => setGroupByNS(!groupByNS)}
                className={clsx(
                  'flex items-center gap-1 px-2.5 py-1 text-xs rounded-md border transition-colors',
                  groupByNS ? 'bg-theme-text-primary/10 text-theme-text-primary font-medium border-theme-border' : 'text-theme-text-tertiary hover:text-theme-text-secondary border-transparent'
                )}
              >
                <Layers className="w-3.5 h-3.5" />
                Group by namespace
              </button>
            </div>
          )}
        </div>

        {/* Row 2: Filter chips — three groups separated by dividers (All | Categories | Severities | Frameworks).
            Each chip is an independent toggle. Multiple chips within a dimension OR together;
            dimensions AND together. */}
        <div className="flex flex-wrap items-center gap-1.5">
          <FilterPill label="All" active={!hasActiveChipFilters} onClick={clearChipFilters} />
          <span className="w-px h-5 bg-theme-border mx-2" />
          {CATEGORIES.map(cat => (
            <FilterPill key={cat} label={cat} active={categoryFilter.has(cat)} onClick={() => toggleInSet(setCategoryFilter, cat)} />
          ))}
          <span className="w-px h-5 bg-theme-border mx-2" />
          {RAW_SEVERITIES.map(sev => (
            <FilterPill
              key={sev}
              label={sev === 'danger' ? 'High' : 'Medium'}
              active={severityFilter.has(sev)}
              tone={sev === 'danger' ? 'high' : 'medium'}
              onClick={() => toggleInSet(setSeverityFilter, sev)}
            />
          ))}
          {frameworks.length > 0 && (
            <>
              <span className="w-px h-5 bg-theme-border mx-2" />
              {frameworks.map(fw => (
                <FilterPill key={fw} label={fw} active={frameworkFilter.has(fw)} onClick={() => toggleInSet(setFrameworkFilter, fw)} />
              ))}
            </>
          )}
        </div>
      </div>

      {/* Content */}
      {isEmpty ? (
        totalEmpty ? (
          // Healthy state — communicates "you're winning", not "no data".
          // Replaces a grey one-liner that conflated both meanings.
          <EmptyState
            tone="healthy"
            variant="card"
            icon={CheckCircle2}
            headline="All checks passing"
            body="No issues found across these resources."
          />
        ) : (
          <EmptyState
            tone="filtered"
            variant="card"
            headline="No findings match the current filters"
            body="Try clearing one or more filters to see more results."
            action={
              <button
                type="button"
                onClick={clearAllFilters}
                className="badge badge-sm border border-theme-border bg-theme-elevated text-theme-text-primary hover:bg-theme-hover transition-colors"
              >
                Clear all filters
              </button>
            }
          />
        )
      ) : namespacedGroups ? (
        /* Namespace-grouped view */
        <div className="flex flex-col gap-1">
          {namespacedGroups.map(([ns, nsGroups]) => {
            const nsExpanded = expandedNS.has(ns)
            const nsHigh = nsGroups.reduce((n, g) => n + g.danger, 0)
            const nsMedium = nsGroups.reduce((n, g) => n + g.warning, 0)
            return (
              <div key={ns}>
                <div
                  role="button"
                  tabIndex={0}
                  aria-expanded={nsExpanded}
                  aria-controls={disclosurePanelId(nsPanelBase, ns)}
                  onClick={() => toggleNS(ns)}
                  onKeyDown={(e) => {
                    if (e.target !== e.currentTarget) return
                    if (e.key === 'Enter' || e.key === ' ') { e.preventDefault(); toggleNS(ns) }
                  }}
                  className="group flex items-center gap-3 w-full px-4 py-2 rounded-lg hover:bg-theme-hover/30 transition-colors text-left cursor-pointer focus-visible:ring-2 focus-visible:ring-theme-text-primary/20 focus-visible:outline-none"
                >
                  <CollapseChevron open={nsExpanded} className="w-4 h-4" />
                  <span className="text-sm font-semibold text-theme-text-primary">{ns}</span>
                  <span className="text-xs text-theme-text-tertiary">{pluralize(nsGroups.length, 'resource')}</span>
                  <span className="flex-1" />
                  <div className="flex items-center gap-3 shrink-0">
                    {nsHigh > 0 && <span className={clsx('text-xs font-semibold tabular-nums', SEVERITY_TEXT_CLASS.high)}>{nsHigh} high</span>}
                    {nsMedium > 0 && <span className={clsx('text-xs font-semibold tabular-nums', SEVERITY_TEXT_CLASS.medium)}>{nsMedium} medium</span>}
                  </div>
                  {onHideNamespace && ns !== '(cluster-scoped)' && (
                    <ContextMenu items={[{ label: `Hide ${ns} namespace`, onClick: () => onHideNamespace(ns) }]} />
                  )}
                </div>
                <Collapse open={nsExpanded} id={disclosurePanelId(nsPanelBase, ns)}>
                  <div className="pl-4">
                    {nsGroups.map(g => (
                      <ResourceGroupRow key={`${g.kind}/${g.namespace}/${g.name}`} group={g} checks={checks} expanded={expanded} onToggle={toggle} onResourceClick={onResourceClick} onHideCheck={onHideCheck} onHideCategory={onHideCategory} />
                    ))}
                  </div>
                </Collapse>
              </div>
            )
          })}
        </div>
      ) : filteredGroups ? (
        /* Flat grouped view */
        <div className="flex flex-col gap-0.5">
          {filteredGroups.map(g => (
            <ResourceGroupRow key={`${g.kind}/${g.namespace}/${g.name}`} group={g} checks={checks} expanded={expanded} onToggle={toggle} onResourceClick={onResourceClick} onHideCheck={onHideCheck} onHideCategory={onHideCategory} onHideNamespace={onHideNamespace} showNamespace />
          ))}
        </div>
      ) : (
        /* Flat fallback (per-resource view) */
        <div className="flex flex-col gap-1">
          {filteredFindings?.map((f, i) => (
            <FlatFindingRow
              key={`${f.cluster?.id ?? ''}-${f.checkID}-${i}`}
              finding={f}
              onResourceClick={onResourceClick}
              showCluster={multiCluster}
              onClusterClick={onClusterClick}
            />
          ))}
        </div>
      )}
    </div>
  )
}

function FindingDetail({ finding, meta, onHideCheck, onHideCategory }: {
  finding: AuditFinding
  meta?: CheckMeta
  onHideCheck?: (checkID: string, title: string) => void
  onHideCategory?: (category: string) => void
}) {
  const isHigh = finding.severity === 'danger'
  const menuItems: ContextMenuItem[] = []
  if (onHideCheck) {
    menuItems.push({ label: `Hide "${meta?.title || finding.checkID}" check`, onClick: () => onHideCheck(finding.checkID, meta?.title || finding.checkID) })
  }
  if (onHideCategory) {
    menuItems.push({ label: `Hide all ${finding.category} checks`, onClick: () => onHideCategory(finding.category) })
  }

  return (
    <div className="flex flex-col gap-0.5 px-3 py-2 rounded group/finding">
      <div className="flex items-center gap-3">
        {isHigh ? (
          <ShieldAlert className={clsx('w-4 h-4 shrink-0', SEVERITY_TEXT_CLASS.high)} />
        ) : (
          <AlertTriangle className={clsx('w-4 h-4 shrink-0', SEVERITY_TEXT_CLASS.medium)} />
        )}
        <span className="text-sm text-theme-text-primary flex-1 min-w-0">{finding.message}</span>
        <span className={clsx('badge-sm text-[10px]', BP_CATEGORY_BADGE[finding.category] || DEFAULT_BADGE_COLOR)}>
          {finding.category}
        </span>
        {menuItems.length > 0 && <ContextMenu items={menuItems} />}
      </div>
      {meta && (
        <div className="pl-7 flex flex-col gap-0.5">
          <span className="text-xs text-theme-text-tertiary">{meta.description}</span>
          <span className="text-xs text-theme-text-secondary">Fix: {meta.remediation}</span>
        </div>
      )}
    </div>
  )
}

function ResourceGroupRow({ group: g, checks, expanded, onToggle, onResourceClick, onHideCheck, onHideCategory, onHideNamespace, showNamespace = false }: {
  group: ResourceGroup
  checks?: Record<string, CheckMeta>
  expanded: Set<string>
  onToggle: (key: string) => void
  onResourceClick?: (kind: string, namespace: string, name: string) => void
  onHideCheck?: (checkID: string, title: string) => void
  onHideCategory?: (category: string) => void
  onHideNamespace?: (namespace: string) => void
  showNamespace?: boolean
}) {
  const key = `${g.kind}/${g.namespace}/${g.name}`
  const isExpanded = expanded.has(key)
  const hasHigh = g.danger > 0
  const { panelId, buttonProps } = useDisclosure(isExpanded)

  return (
    <div>
      <div
        {...buttonProps}
        role="button"
        tabIndex={0}
        onClick={() => onToggle(key)}
        onKeyDown={(e) => {
          if (e.target !== e.currentTarget) return
          if (e.key === 'Enter' || e.key === ' ') { e.preventDefault(); onToggle(key) }
        }}
        className="group flex items-center gap-3 w-full px-4 py-2.5 rounded-lg hover:bg-theme-hover/50 transition-colors text-left cursor-pointer focus-visible:ring-2 focus-visible:ring-theme-text-primary/20 focus-visible:outline-none"
      >
        <CollapseChevron open={isExpanded} className="w-3.5 h-3.5" />
        {hasHigh ? (
          <ShieldAlert className={clsx('w-4 h-4 shrink-0', SEVERITY_TEXT_CLASS.high)} />
        ) : (
          <AlertTriangle className={clsx('w-4 h-4 shrink-0', SEVERITY_TEXT_CLASS.medium)} />
        )}
        <span className="text-xs text-theme-text-tertiary shrink-0">{g.kind}</span>
        {onResourceClick ? (
          <button
            type="button"
            onClick={(e) => { e.stopPropagation(); onResourceClick(g.kind, g.namespace, g.name) }}
            className="text-sm font-medium text-skyhook-500 hover:text-skyhook-400 hover:underline cursor-pointer truncate max-w-[300px] inline-flex items-center gap-1 text-left"
          >
            {showNamespace && g.namespace ? `${g.namespace} / ` : ''}{g.name}
            <ExternalLink className="w-3 h-3 shrink-0 opacity-0 group-hover:opacity-100 transition-opacity" />
          </button>
        ) : (
          <span className="text-sm font-medium text-theme-text-primary truncate max-w-[300px]">
            {showNamespace && g.namespace ? `${g.namespace} / ` : ''}{g.name}
          </span>
        )}
        <span className="flex-1" />
        <div className="flex items-center gap-3 shrink-0">
          {g.danger > 0 && <span className={clsx('text-xs font-semibold tabular-nums', SEVERITY_TEXT_CLASS.high)}>{g.danger} high</span>}
          {g.warning > 0 && <span className={clsx('text-xs font-semibold tabular-nums', SEVERITY_TEXT_CLASS.medium)}>{g.warning} medium</span>}
        </div>
        {showNamespace && onHideNamespace && g.namespace && (
          <ContextMenu items={[{ label: `Hide ${g.namespace} namespace`, onClick: () => onHideNamespace(g.namespace) }]} />
        )}
      </div>
      <Collapse open={isExpanded} id={panelId}>
        <div className="pl-11 pb-1">
          {g.findings.map((f, i) => (
            <FindingDetail key={`${f.checkID}-${i}`} finding={f} meta={checks?.[f.checkID]} onHideCheck={onHideCheck} onHideCategory={onHideCategory} />
          ))}
        </div>
      </Collapse>
    </div>
  )
}

function FlatFindingRow({ finding, onResourceClick, showCluster, onClusterClick }: { finding: AuditFinding; onResourceClick?: (kind: string, namespace: string, name: string) => void; showCluster?: boolean; onClusterClick?: (clusterId: string) => void }) {
  const isHigh = finding.severity === 'danger'
  const severityColor = isHigh ? SEVERITY_TEXT_CLASS.high : SEVERITY_TEXT_CLASS.medium

  return (
    <div className="flex items-center gap-3 px-4 py-2.5 rounded-lg hover:bg-theme-hover/50 transition-colors">
      {isHigh ? (
        <ShieldAlert className={clsx('w-4 h-4 shrink-0', severityColor)} />
      ) : (
        <AlertTriangle className={clsx('w-4 h-4 shrink-0', severityColor)} />
      )}
      {showCluster && finding.cluster && (
        // Cluster column for multi-cluster contexts. Renders before
        // the kind/namespace/name path so cluster scope is established
        // first in the read order.
        onClusterClick ? (
          <button
            onClick={() => onClusterClick(finding.cluster!.id)}
            className="text-xs text-[var(--color-radar-accent,var(--accent))] hover:underline shrink-0 max-w-[160px] truncate text-left"
          >
            {finding.cluster.name}
          </button>
        ) : (
          <span className="text-xs text-theme-text-secondary shrink-0 max-w-[160px] truncate">
            {finding.cluster.name}
          </span>
        )
      )}
      {onResourceClick ? (
        <button
          onClick={() => onResourceClick(finding.kind, finding.namespace, finding.name)}
          className="text-xs font-medium text-theme-text-secondary hover:text-theme-text-primary transition-colors shrink-0 max-w-[200px] truncate text-left focus-visible:ring-1 focus-visible:ring-theme-text-primary/30 focus-visible:outline-none rounded"
        >
          {finding.kind}/{finding.namespace ? `${finding.namespace}/` : ''}{finding.name}
        </button>
      ) : (
        <span className="text-xs font-medium text-theme-text-secondary shrink-0 max-w-[200px] truncate">
          {finding.kind}/{finding.namespace ? `${finding.namespace}/` : ''}{finding.name}
        </span>
      )}
      <span className="text-xs text-theme-text-primary flex-1 min-w-0">{finding.message}</span>
      <span className={clsx('badge-sm text-[10px]', BP_CATEGORY_BADGE[finding.category] || DEFAULT_BADGE_COLOR)}>
        {finding.category}
      </span>
    </div>
  )
}

function SummaryBadge({ label, count, color }: { label: string; count: number; color: string }) {
  return (
    <div className="flex items-center gap-2">
      <span className={clsx('text-2xl font-bold tabular-nums', count > 0 ? color : 'text-theme-text-tertiary')}>{count}</span>
      <span className="text-xs text-theme-text-secondary">{label}</span>
    </div>
  )
}

interface ContextMenuItem {
  label: string
  onClick: () => void
}

function ContextMenu({ items }: { items: ContextMenuItem[] }) {
  const [open, setOpen] = useState(false)
  const ref = useRef<HTMLDivElement>(null)

  useEffect(() => {
    if (!open) return
    const handler = (e: MouseEvent) => {
      if (ref.current && !ref.current.contains(e.target as Node)) setOpen(false)
    }
    document.addEventListener('mousedown', handler)
    return () => document.removeEventListener('mousedown', handler)
  }, [open])

  return (
    <div ref={ref} className="relative">
      <button
        aria-label="More actions"
        aria-expanded={open}
        onClick={(e) => { e.stopPropagation(); setOpen(!open) }}
        className="p-1 rounded hover:bg-theme-hover text-theme-text-tertiary hover:text-theme-text-secondary opacity-0 group-hover:opacity-100 group-hover/finding:opacity-100 focus-visible:opacity-100 aria-expanded:opacity-100 transition-opacity"
      >
        <MoreHorizontal className="w-4 h-4" />
      </button>
      <PopoverSurface open={open} origin="top-right" className="absolute right-0 top-full mt-1 min-w-48 bg-theme-raised border border-theme-border rounded-lg shadow-xl z-50 py-1">
        {items.map((item, i) => (
          <button
            key={i}
            onClick={(e) => { e.stopPropagation(); item.onClick(); setOpen(false) }}
            className="w-full text-left px-3 py-1.5 text-xs text-theme-text-secondary hover:text-theme-text-primary hover:bg-theme-hover transition-colors flex items-center gap-2"
          >
            <EyeOff className="w-3.5 h-3.5 shrink-0" />
            {item.label}
          </button>
        ))}
      </PopoverSurface>
    </div>
  )
}
