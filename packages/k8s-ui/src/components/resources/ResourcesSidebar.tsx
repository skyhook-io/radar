import type { ResourceCoverage } from '../../types/resource-coverage'
import { boundedCountLabel, isEmptyCount, isLowerBound, resourceCountHint, resourceCountLabel } from '../../utils/resource-coverage'
import { useState, useMemo, useEffect, useRef, useCallback, useId, forwardRef, type ComponentType } from 'react'
import {
  Search,
  Eye,
  EyeOff,
  Pin,
  Shield,
  X,
} from 'lucide-react'
import { clsx } from 'clsx'
import { Collapse, CollapseChevron, useDisclosure, disclosurePanelId } from '../ui/Collapse'
import type { APIResource } from '../../types'
import { categorizeResources, CORE_RESOURCES, resourceSearchAliases } from '../../utils/api-resources'
import { getResourceIcon } from '../../utils/resource-icons'
import { Tooltip } from '../ui/Tooltip'
import { certaintyGlyph } from '../facts'
import { Input } from '../ui/Input'

// Selected resource type info (need both name for API and kind for display)
export interface SelectedKindInfo {
  name: string      // Plural name for API calls (e.g., 'pods')
  kind: string      // Kind for display (e.g., 'Pod')
  group: string     // API group for disambiguation (e.g., '', 'metrics.k8s.io')
}

// Pinned item shape
export interface PinnedItem {
  name: string
  kind: string
  group: string
}

/** A task destination shown inside a category, above its exact kinds. */
export interface SidebarCategoryDestination {
  id: string
  label: string
  /** Problem count. `undefined` renders no badge; `null` renders the unknown dash. */
  count?: number | null
  /** The count was taken over data read only in part: rendered "≥N", and a zero is unknown rather than none. */
  countLowerBound?: boolean
  countTitle?: string
  active?: boolean
  /** The object currently open under this destination, nested beneath it. */
  child?: { label: string; title?: string }
  /** The kind whose list this destination is. While that kind is selected the
   *  destination is highlighted, and the kind is not listed again under Other kinds. */
  kind?: SelectedKindInfo
  /** The tool this destination belongs to, when several share one row (e.g.
   *  "Substrate"). Headings show only when the destinations span two or more. */
  section?: string
  onSelect: () => void
}

/**
 * An integration with screens of its own. It is listed under Integrations, one
 * row until opened, named by the job it does with the tool beneath (the
 * category name, or `tools`), and opens to its destinations with its
 * remaining kinds folded under "Other kinds".
 */
export interface SidebarCategoryWorkspace {
  destinations: SidebarCategoryDestination[]
  /** The job the integration does, e.g. "Backups". Defaults to the category name. */
  label?: string
  /** The tools present, shown beneath the label, for a row that names its job
   *  by the category, e.g. "Agent Substrate · Agent Sandbox" under "Agents".
   *  Defaults to the category name when `label` is set, and to nothing otherwise. */
  tools?: string
  icon?: ComponentType<{ className?: string }>
  /** What needs attention across the integration, on its row. Same rendering as a destination's count. */
  count?: number | null
  countLowerBound?: boolean
  countTitle?: string
  /** Scope of the row's count (e.g. "cluster-wide", "namespace payments"), used in combined hover breakdowns. */
  countScope?: string
  /** Explains what the destination counts are scoped to. */
  scopeNote?: string
  /** Opt in to rendering under Integrations even when no API-group category
   *  matches this workspace's key (e.g. a standalone "GPUs" workspace). */
  standalone?: boolean
}

export interface ResourcesSidebarProps {
  selectedKind: SelectedKindInfo | null
  onSelectedKindChange: (kind: SelectedKindInfo) => void
  onKindChange?: () => void
  apiResources?: APIResource[]
  resourceCounts?: Record<string, number | null>
  resourceCoverage?: Record<string, ResourceCoverage>
  resourceUnavailable?: string[]
  resourceForbidden?: string[]
  pinned?: PinnedItem[]
  togglePin?: (item: PinnedItem) => void
  isPinned?: (kind: string, group?: string) => boolean
  className?: string
  /** When provided, kind clicks navigate via this callback instead of only updating state */
  onNavigate?: (path: string) => void
  /** Base path for generating navigation URLs (e.g., '/org/clusters/id/k8s-resources') */
  basePath?: string
  /** Called when a kind is selected via keyboard (Enter in the filter). Parent uses this
   *  to move focus to the next UI level (e.g., the table search input). */
  onKindNavigated?: () => void
  /** Task destinations keyed by category name (e.g. "CloudNativePG"). A category
   *  with a workspace stays visible even when it has no resources. */
  categoryWorkspaces?: Record<string, SidebarCategoryWorkspace>
  /** Called after a destination is chosen, as onSelectedKindChange is after a
   *  kind: a host showing the sidebar in a drawer closes it. */
  onDestinationSelected?: () => void
  /** Display settings held by the parent, for a sidebar that unmounts between
   *  uses (the phone drawer) and should not reset them each time it opens. */
  displayState?: SidebarDisplayState
  onDisplayStateChange?: (state: SidebarDisplayState) => void
  /** Escape in a non-empty kind filter clears it without letting the key
   *  reach an enclosing dialog, which would close. */
  containEscape?: boolean
}

export interface SidebarDisplayState {
  showEmptyKinds: boolean
  favoritesExpanded: boolean
}

// Persisted across remounts so collapsed categories survive tab switches
let persistedExpandedCategories: Set<string> | null = null
// One integration is open at a time. Opening another folds it; leaving for
// other kinds does not, so the way back is one click. Undefined until the
// sidebar first mounts in this page load.
let persistedOpenIntegration: string | null | undefined

// Per-integration "Other kinds" disclosure, once the user has toggled it.
const persistedKindsOpen = new Map<string, boolean>()
const COUNT_UNAVAILABLE_MESSAGE = 'Count unavailable. Open to view resources.'

// Fallback resource types when API resources aren't loaded yet
const CORE_RESOURCE_TYPES = [
  { kind: 'pods', label: 'Pods' },
  { kind: 'deployments', label: 'Deployments' },
  { kind: 'daemonsets', label: 'DaemonSets' },
  { kind: 'statefulsets', label: 'StatefulSets' },
  { kind: 'replicasets', label: 'ReplicaSets' },
  { kind: 'services', label: 'Services' },
  { kind: 'ingresses', label: 'Ingresses' },
  { kind: 'configmaps', label: 'ConfigMaps' },
  { kind: 'secrets', label: 'Secrets' },
  { kind: 'jobs', label: 'Jobs' },
  { kind: 'cronjobs', label: 'CronJobs' },
  { kind: 'hpas', label: 'HPAs' },
] as const

/**
 * The workspace views a filter keeps: all of them when the term names the
 * category or one of its API groups ("cloud", "cnpg"), otherwise the views
 * whose label matches. The views are the way into a workspace, so a filter
 * that finds the category's kinds must not hide them.
 */
export function sidebarDestinationsMatching(
  categoryName: string,
  resources: (Pick<APIResource, 'group'> & Partial<Pick<APIResource, 'kind' | 'name' | 'shortNames'>>)[],
  destinations: SidebarCategoryDestination[],
  term: string,
  label?: string,
  tools?: string,
): SidebarCategoryDestination[] {
  const normalized = term.trim().toLowerCase()
  if (!normalized) return destinations
  if (categoryName.toLowerCase().includes(normalized) || label?.toLowerCase().includes(normalized) || tools?.toLowerCase().includes(normalized) || resources.some((r) => r.group.toLowerCase().includes(normalized))) return destinations
  // A destination is also found by the kind it lists ("BackupStorageLocation" or "bsl" finds Storage locations).
  return destinations.filter((d) => {
    if ([d.label, d.section, d.kind?.kind, d.kind?.name].some((s) => s?.toLowerCase().includes(normalized))) return true
    if (!d.kind) return false
    const resource = resources.find((r) => r.name === d.kind!.name && r.group === d.kind!.group)
    return resourceSearchAliases({ group: d.kind.group, kind: d.kind.kind, shortNames: resource?.shortNames }).some((alias) => alias.includes(normalized))
  })
}

export function resourceMatchesSidebarFilter(resource: Pick<APIResource, 'kind' | 'name' | 'group'> & Partial<Pick<APIResource, 'shortNames'>>, term: string): boolean {
  const normalized = term.trim().toLowerCase()
  if (!normalized) return true
  return resource.kind.toLowerCase().includes(normalized) ||
    resource.name.toLowerCase().includes(normalized) ||
    resource.group.toLowerCase().includes(normalized) ||
    resourceSearchAliases(resource).some(alias => alias.includes(normalized))
}

export function rawCRDGroupTitle(resources: Pick<APIResource, 'group' | 'isCrd'>[]): string | undefined {
  const groups = Array.from(new Set(
    resources
      .filter(resource => resource.isCrd && resource.group)
      .map(resource => resource.group)
  )).sort()

  if (groups.length === 0) return undefined
  return groups.length === 1 ? `API group: ${groups[0]}` : `API groups: ${groups.join(', ')}`
}

// Resource type button in sidebar
interface ResourceTypeButtonProps {
  resource: APIResource
  /** `null` means "count not loaded yet" — rendered as a placeholder so
   *  the badge doesn't flicker to "0" while the API call is in flight. */
  count: number | null
  coverage?: ResourceCoverage
  isSelected: boolean
  /** Keyboard-highlight state (arrow nav in the filter input). */
  isHighlighted?: boolean
  isForbidden?: boolean
  isPinned?: boolean
  onTogglePin?: () => void
  onClick: () => void
  indent?: boolean
  /** Optional muted runtime/owner suffix shown after the kind name (e.g. "Sandbox" or "Substrate"). */
  suffix?: string
}

const ResourceTypeButton = forwardRef<HTMLButtonElement, ResourceTypeButtonProps>(
  function ResourceTypeButton({ resource, count, coverage, isSelected, isHighlighted, isForbidden: forbidden, isPinned, onTogglePin, onClick, indent, suffix }, ref) {
    const Icon = getResourceIcon(resource.kind, resource.group)
    const tooltipLabel = suffix ? `${resource.kind} · ${suffix}` : resource.kind
    return (
      <button
        ref={ref}
        onClick={onClick}
        className={clsx(
          'w-full flex items-center gap-2 px-2 xl:px-3 py-1.5 rounded-lg text-sm transition-colors group/kind min-w-0',
          indent && 'pl-5 xl:pl-6',
          isSelected
            ? 'selection-strong selection-text'
            : isHighlighted
              ? 'bg-theme-hover text-theme-text-primary'
              : forbidden
                ? 'text-theme-text-disabled hover:bg-theme-elevated hover:text-theme-text-secondary'
                : 'text-theme-text-secondary hover:bg-theme-elevated hover:text-theme-text-primary'
        )}
      >
        <Icon className="w-4 h-4 shrink-0" />
        <Tooltip content={forbidden ? `${tooltipLabel} (no access)` : tooltipLabel} position="right" wrapperClassName="min-w-0 flex-1 overflow-hidden">
          <span className="text-left truncate block">
            {resource.kind}
            {suffix && <span className="text-theme-text-tertiary font-normal"> · {suffix}</span>}
          </span>
        </Tooltip>
        <div className="ml-auto flex items-center gap-1 shrink-0">
          {onTogglePin && (
            <span
              role="button"
              onClick={(e) => {
                e.stopPropagation()
                onTogglePin()
              }}
              className={clsx(
                'p-0.5 rounded transition-all hover:bg-theme-hover',
                isPinned
                  ? 'text-theme-text-secondary'
                  : 'opacity-0 group-hover/kind:opacity-100 text-theme-text-disabled'
              )}
              title={isPinned ? 'Unpin from favorites' : 'Pin to favorites'}
            >
              <Pin className={clsx('w-3 h-3', isPinned && 'fill-current')} />
            </span>
          )}
          {forbidden ? (
            <Tooltip content="Insufficient permissions" position="left">
              <Shield className="w-3.5 h-3.5 text-amber-400/60" />
            </Tooltip>
          ) : count === null ? (
            <Tooltip content={COUNT_UNAVAILABLE_MESSAGE} position="left">
              <span
                className={clsx(
                  'text-xs py-0.5 rounded text-center font-mono w-8 text-theme-text-disabled',
                  isSelected ? 'bg-skyhook-500/30 selection-text' : 'bg-theme-elevated',
                )}
                aria-label={COUNT_UNAVAILABLE_MESSAGE}
              >
                –
              </span>
            </Tooltip>
          ) : (
            <Tooltip disabled={!resourceCountHint(coverage)} content={resourceCountHint(coverage)} position="left">
              <span className={clsx(
                'text-xs py-0.5 px-1 min-w-8 rounded text-center font-mono',
                isSelected ? 'bg-skyhook-500/30 selection-text' : 'bg-theme-elevated',
              )}>
                {resourceCountLabel(count, coverage)}
              </span>
            </Tooltip>
          )}
        </div>
      </button>
    )
  }
)

export function ResourcesSidebar({
  selectedKind,
  onSelectedKindChange,
  onKindChange,
  apiResources,
  resourceCounts,
  resourceCoverage,
  resourceUnavailable,
  resourceForbidden,
  pinned = [],
  togglePin = () => {},
  isPinned = () => false,
  className,
  onNavigate,
  basePath,
  onKindNavigated,
  onDestinationSelected,
  categoryWorkspaces,
  displayState,
  onDisplayStateChange,
  containEscape,
}: ResourcesSidebarProps) {
  // Wraps kind selection to also navigate when basePath/onNavigate are provided
  const selectKind = (kind: SelectedKindInfo) => {
    onSelectedKindChange(kind)
    onKindChange?.()
    if (onNavigate && basePath) {
      const path = `${basePath}/${kind.name}${kind.group ? `?apiGroup=${kind.group}` : ''}`
      onNavigate(path)
    }
  }
  const selectDestination = (d: SidebarCategoryDestination) => {
    d.onSelect()
    onDestinationSelected?.()
  }

  // --- Sidebar-local state ---
  const [kindFilter, setKindFilter] = useState('')
  const [expandedCategories, setExpandedCategories] = useState<Set<string>>(
    () => persistedExpandedCategories ?? new Set(['Workloads', 'Networking', 'Configuration'])
  )
  useEffect(() => { persistedExpandedCategories = expandedCategories }, [expandedCategories])
  const [ownDisplayState, setOwnDisplayState] = useState<SidebarDisplayState>(() => ({ showEmptyKinds: false, favoritesExpanded: pinned.length > 0 }))
  const { showEmptyKinds, favoritesExpanded } = displayState ?? ownDisplayState
  const setDisplayState = (patch: Partial<SidebarDisplayState>) => {
    const next = { showEmptyKinds, favoritesExpanded, ...patch }
    if (onDisplayStateChange) onDisplayStateChange(next)
    else setOwnDisplayState(next)
  }
  const favoritesDisclosure = useDisclosure(favoritesExpanded)
  // Category sections are mapped inline, so they can't each call useDisclosure;
  // one generated prefix plus the category name keeps aria-controls unique.
  const categoryPanelBase = useId()

  // Ref to selected sidebar item for scrolling into view on deeplink
  const selectedSidebarRef = useRef<HTMLButtonElement>(null)

  // Ref to kind search input — auto-focused on mount so users can type a kind name immediately
  const kindSearchRef = useRef<HTMLInputElement>(null)
  useEffect(() => {
    // Only focus on fine-pointer devices to avoid popping up the virtual keyboard on touch
    if (typeof window !== 'undefined' && window.matchMedia('(pointer: fine)').matches) {
      kindSearchRef.current?.focus()
    }
  }, [])

  const activeDestinationCategory = useMemo(() => {
    for (const [name, ws] of Object.entries(categoryWorkspaces ?? {})) {
      if (ws.destinations.some(d => d.active)) return name
    }
    return null
  }, [categoryWorkspaces])

  // Effective selected kind — fall back to a safe default. While a workspace
  // destination is active no kind is selected.
  const effectiveSelectedKind = activeDestinationCategory
    ? { name: '', kind: '', group: '\u0000' }
    : selectedKind ?? { name: 'pods', kind: 'Pod', group: '' }

  const isSelectedKind = (k: Pick<SelectedKindInfo, 'name' | 'group'>) =>
    !activeDestinationCategory && k.name === effectiveSelectedKind.name && k.group === effectiveSelectedKind.group
  const destinationActive = (d: SidebarCategoryDestination) => !!d.active || (!!d.kind && isSelectedKind(d.kind))
  const claimedByDestination = (categoryName: string, r: Pick<APIResource, 'name' | 'group'>) =>
    !!categoryWorkspaces?.[categoryName]?.destinations.some(d => d.kind?.name === r.name && d.kind?.group === r.group)

  const [kindsOpenOverrides, setKindsOpenOverrides] = useState<Map<string, boolean>>(() => new Map(persistedKindsOpen))
  // Other kinds start folded, and open on their own when one of them is selected.
  const kindsOpen = (categoryName: string) => {
    if (!categoryWorkspaces?.[categoryName]) return true
    const override = kindsOpenOverrides.get(categoryName)
    if (override !== undefined) return override
    return !!categories?.find(c => c.name === categoryName)?.resources.some(r => isSelectedKind(r) && !claimedByDestination(categoryName, r))
  }
  const toggleKinds = (categoryName: string) => {
    const next = !kindsOpen(categoryName)
    persistedKindsOpen.set(categoryName, next)
    setKindsOpenOverrides(prev => new Map(prev).set(categoryName, next))
  }

  // Categorize resources for sidebar
  const categories = useMemo(() => {
    if (!apiResources) return null
    return categorizeResources(apiResources)
  }, [apiResources])

  // The integration on screen: one of its destinations is, or one of its kinds is selected.
  const activeIntegration = useMemo(() => {
    for (const [name, ws] of Object.entries(categoryWorkspaces ?? {})) {
      if (ws.destinations.some(destinationActive)) return name
      if (categories?.find(c => c.name === name)?.resources.some(isSelectedKind)) return name
    }
    return null
  }, [categoryWorkspaces, categories, activeDestinationCategory, effectiveSelectedKind.name, effectiveSelectedKind.group]) // eslint-disable-line react-hooks/exhaustive-deps
  // Moving between a workspace's pages and Resources remounts the sidebar. It
  // starts as the previous one was left and opens the integration now on screen
  // two frames later: a panel mounted open has no closed style to animate from.
  const [openIntegration, setOpenIntegration] = useState<string | null>(() =>
    persistedOpenIntegration === undefined ? activeIntegration : persistedOpenIntegration)
  useEffect(() => { persistedOpenIntegration = openIntegration }, [openIntegration])
  useEffect(() => {
    if (!activeIntegration) return
    let frame = requestAnimationFrame(() => { frame = requestAnimationFrame(() => setOpenIntegration(activeIntegration)) })
    return () => cancelAnimationFrame(frame)
  }, [activeIntegration])

  // Auto-expand the sidebar category containing the selected kind
  const lastAutoExpandedKind = useRef<string | null>(null)
  useEffect(() => {
    if (!categories) return
    const kindKey = `${effectiveSelectedKind.group}/${effectiveSelectedKind.kind}`
    if (lastAutoExpandedKind.current === kindKey) return
    lastAutoExpandedKind.current = kindKey
    for (const cat of categories) {
      const match = cat.resources.some(r => r.kind === effectiveSelectedKind.kind || r.name === effectiveSelectedKind.name)
      if (match && !expandedCategories.has(cat.name)) {
        setExpandedCategories(prev => new Set([...prev, cat.name]))
        break
      }
    }
  }, [categories, effectiveSelectedKind.kind, effectiveSelectedKind.name]) // eslint-disable-line react-hooks/exhaustive-deps

  useEffect(() => {
    if (activeDestinationCategory && !expandedCategories.has(activeDestinationCategory)) {
      setExpandedCategories(prev => new Set([...prev, activeDestinationCategory]))
    }
  }, [activeDestinationCategory]) // eslint-disable-line react-hooks/exhaustive-deps

  // Derive counts from resourceCounts prop
  const resourcesToCount = useMemo(() => {
    if (categories) {
      return categories.flatMap(c => c.resources).map(r => ({
        kind: r.kind,
        name: r.name,
        group: r.group,
      }))
    }
    return CORE_RESOURCES.map(r => ({
      kind: r.kind,
      name: r.name,
      group: r.group,
    }))
  }, [categories])

  const unavailableKinds = useMemo(() => new Set(resourceUnavailable ?? []), [resourceUnavailable])

  // null for a key means "count unknown/unavailable" (rendered as a
  // placeholder dash in the badge). 0 means "the API replied and
  // confirmed there are zero of this kind".
  const counts = useMemo(() => {
    const results: Record<string, number | null> = {}
    if (!resourceCounts) {
      for (const resource of resourcesToCount) {
        const key = resource.group ? `${resource.group}/${resource.kind}` : resource.kind
        results[key] = null
      }
      return results
    }
    for (const resource of resourcesToCount) {
      const key = resource.group ? `${resource.group}/${resource.kind}` : resource.kind
      if (unavailableKinds.has(key)) {
        results[key] = null
      } else if (key in resourceCounts) {
        results[key] = resourceCounts[key] ?? null
      } else {
        results[key] = null
      }
    }
    return results
  }, [resourcesToCount, resourceCounts, unavailableKinds])

  // Track which resource kinds returned 403 Forbidden
  const forbiddenKinds = useMemo(() => {
    return new Set(resourceForbidden ?? [])
  }, [resourceForbidden])

  // Calculate category totals, filter empty kinds/groups, and sort (empty categories at bottom)
  const { sortedCategories, hiddenKindsCount, hiddenGroupsCount } = useMemo(() => {
    if (!categories) return { sortedCategories: null, hiddenKindsCount: 0, hiddenGroupsCount: 0 }

    let totalHiddenKinds = 0
    let totalHiddenGroups = 0

    const withTotals = categories.map(category => {
      // Coerce nulls (loading) to 0 for the category total — we still
      // want to show *some* number on collapsed categories during
      // load, just not "0" badges on every individual kind.
      const total = category.resources.reduce(
        (sum, resource) => sum + (counts[resource.group ? `${resource.group}/${resource.kind}` : resource.kind] ?? 0),
        0
      )
      const lowerBound = category.resources.some(resource =>
        isLowerBound(resourceCoverage?.[resource.group ? `${resource.group}/${resource.kind}` : resource.kind]))
      const totalLabel = boundedCountLabel(total, lowerBound)

      // Filter resources: hide only empty kinds. An unknown count stays visible
      // as a dash, and a partial zero as one too, so count coverage gaps do not
      // masquerade as emptiness.
      const visibleResources = category.resources.filter(resource => {
        const count = counts[resource.group ? `${resource.group}/${resource.kind}` : resource.kind]
        const isSelectedResource =
          (effectiveSelectedKind.name === resource.name && effectiveSelectedKind.group === resource.group) ||
          (effectiveSelectedKind.kind.toLowerCase() === resource.kind.toLowerCase() && effectiveSelectedKind.group === resource.group)
        const key = resource.group ? `${resource.group}/${resource.kind}` : resource.kind
        const shouldShow = isSelectedResource || count === null || !isEmptyCount(count ?? 0, resourceCoverage?.[key]) || showEmptyKinds
        if (!shouldShow) totalHiddenKinds++
        return shouldShow
      })

      return { ...category, total, totalLabel, visibleResources }
    })

    // Sort: categories with resources first, empty ones at the bottom.
    const sorted = withTotals.sort((a, b) => {
      if (a.total === 0 && b.total > 0) return 1
      if (a.total > 0 && b.total === 0) return -1
      return 0
    })

    // Filter out empty groups unless they have visible resources or showEmptyKinds is true.
    const visibleCategories = sorted.filter(category => {
      const shouldShow = category.total > 0 || category.visibleResources.length > 0 || showEmptyKinds || !!categoryWorkspaces?.[category.name]
      if (!shouldShow) totalHiddenGroups++
      return shouldShow
    })

    return { sortedCategories: visibleCategories, hiddenKindsCount: totalHiddenKinds, hiddenGroupsCount: totalHiddenGroups }
  }, [categories, counts, resourceCoverage, showEmptyKinds, effectiveSelectedKind.name, effectiveSelectedKind.kind, effectiveSelectedKind.group, categoryWorkspaces, activeDestinationCategory])

  // Filter sidebar categories/kinds by the kind search term
  const filteredCategories = useMemo(() => {
    if (!sortedCategories || !kindFilter.trim()) return sortedCategories
    const term = kindFilter.toLowerCase()
    return sortedCategories
      .map(category => {
        const categoryMatches = category.name.toLowerCase().includes(term)
        const rawGroupMatches = category.resources.some((resource: APIResource) => resource.group.toLowerCase().includes(term))
        // If the group name matches, show all its resources
        if (categoryMatches || rawGroupMatches) return category
        const matchingResources = category.visibleResources.filter((resource: APIResource) => resourceMatchesSidebarFilter(resource, term))
        const ws = categoryWorkspaces?.[category.name]
        const matchingViews = ws ? sidebarDestinationsMatching(category.name, category.resources, ws.destinations, term, ws.label, ws.tools) : []
        if (matchingResources.length === 0 && matchingViews.length === 0) return null
        return {
          ...category,
          visibleResources: matchingResources,
        }
      })
      .filter(Boolean) as typeof sortedCategories
  }, [sortedCategories, kindFilter, categoryWorkspaces])

  // Auto-expand all categories when filtering
  const isKindFiltering = kindFilter.trim().length > 0
  const effectiveExpandedCategories = useMemo(() => {
    if (!isKindFiltering || !filteredCategories) return expandedCategories
    return new Set(filteredCategories.map(c => c.name))
  }, [isKindFiltering, filteredCategories, expandedCategories])

  const toggleCategory = (categoryName: string) => {
    setExpandedCategories(prev => {
      const next = new Set(prev)
      if (next.has(categoryName)) {
        next.delete(categoryName)
      } else {
        next.add(categoryName)
      }
      return next
    })
  }

  // Integrations are listed in their own block under Favorites, by job name.
  // Workspaces keyed by a standalone name with no matching API-group category
  // (such as "GPUs") are synthesized here so they appear under Integrations
  // without coupling to an operator CRD category.
  const standaloneWorkspaceCategories = useMemo(() => {
    if (!categoryWorkspaces) return []
    const existing = new Set((categories ?? []).map(c => c.name))
    const term = kindFilter.trim().toLowerCase()
    return Object.entries(categoryWorkspaces)
      .filter(([name, ws]) => ws.standalone === true && !existing.has(name))
      .filter(([name, ws]) => {
        if (!term) return true
        return (
          name.toLowerCase().includes(term) ||
          (ws.label?.toLowerCase().includes(term) ?? false) ||
          (ws.tools?.toLowerCase().includes(term) ?? false) ||
          sidebarDestinationsMatching(name, [], ws.destinations, term, ws.label, ws.tools).length > 0
        )
      })
      .map(([name]) => ({
        name,
        resources: [] as APIResource[],
        total: 0,
        totalLabel: '0',
        visibleResources: [] as APIResource[],
      }))
  }, [categoryWorkspaces, categories, kindFilter])

  const integrationLabel = (name: string) => categoryWorkspaces?.[name]?.label ?? name
  const integrationCategories = useMemo(
    () =>
      [
        ...(filteredCategories ?? []).filter(c => categoryWorkspaces?.[c.name]),
        ...standaloneWorkspaceCategories,
      ].sort((a, b) => integrationLabel(a.name).localeCompare(integrationLabel(b.name))),
    [filteredCategories, standaloneWorkspaceCategories, categoryWorkspaces], // eslint-disable-line react-hooks/exhaustive-deps
  )
  const plainCategories = filteredCategories?.filter(c => !categoryWorkspaces?.[c.name]) ?? null
  const integrationOpen = (name: string) => isKindFiltering || openIntegration === name
  const otherKinds = (category: { name: string; visibleResources: APIResource[] }) =>
    sortByGroup(category.visibleResources).filter(r => !claimedByDestination(category.name, r))

  const visibleResults = useMemo(() => {
    const results: ({ type: 'kind'; kind: SelectedKindInfo } | { type: 'view'; category: string; destination: SidebarCategoryDestination })[] = []
    if (favoritesExpanded) {
      for (const kind of pinned) results.push({ type: 'kind', kind })
    }
    for (const cat of integrationCategories) {
      if (!integrationOpen(cat.name)) continue
      const workspace = categoryWorkspaces![cat.name]
      for (const destination of sidebarDestinationsMatching(cat.name, cat.resources, workspace.destinations, kindFilter, workspace.label, workspace.tools)) {
        results.push({ type: 'view', category: cat.name, destination })
      }
      if (isKindFiltering || kindsOpen(cat.name)) {
        for (const kind of otherKinds(cat)) results.push({ type: 'kind', kind })
      }
    }
    for (const cat of plainCategories ?? []) {
      if (!effectiveExpandedCategories.has(cat.name)) continue
      for (const kind of cat.visibleResources) results.push({ type: 'kind', kind })
    }
    return results
  }, [favoritesExpanded, pinned, integrationCategories, plainCategories, openIntegration, effectiveExpandedCategories, kindsOpenOverrides, categoryWorkspaces, activeDestinationCategory, isKindFiltering, kindFilter]) // eslint-disable-line react-hooks/exhaustive-deps

  const [highlightedIndex, setHighlightedIndex] = useState(-1)
  // Reset highlight when the filter or kind list changes
  useEffect(() => {
    setHighlightedIndex(kindFilter ? 0 : -1)
  }, [kindFilter]) // eslint-disable-line react-hooks/exhaustive-deps

  const highlightedResult = highlightedIndex >= 0 && highlightedIndex < visibleResults.length
    ? visibleResults[highlightedIndex]
    : null

  const highlightedKind = highlightedResult?.type === 'kind' ? highlightedResult.kind : null

  // Scroll the highlighted kind button into view
  const highlightedRef = useRef<HTMLButtonElement>(null)
  useEffect(() => {
    if (highlightedRef.current) {
      highlightedRef.current.scrollIntoView({ block: 'nearest', behavior: 'smooth' })
    }
  }, [highlightedIndex])

  const handleSearchKeyDown = useCallback((e: React.KeyboardEvent<HTMLInputElement>) => {
    if (e.key === 'Escape') {
      if (containEscape && kindFilter) e.stopPropagation()
      setKindFilter('')
      setHighlightedIndex(-1)
      ;(e.target as HTMLInputElement).blur()
    } else if (e.key === 'ArrowDown') {
      e.preventDefault()
      setHighlightedIndex(prev => Math.min(prev + 1, visibleResults.length - 1))
    } else if (e.key === 'ArrowUp') {
      e.preventDefault()
      setHighlightedIndex(prev => Math.max(prev - 1, 0))
    } else if (e.key === 'Enter' && highlightedResult) {
      e.preventDefault()
      if (highlightedResult.type === 'view') selectDestination(highlightedResult.destination)
      else selectKind(highlightedResult.kind)
      setHighlightedIndex(-1)
      setKindFilter('')
      onKindNavigated?.()
    }
  }, [visibleResults.length, highlightedResult, selectKind, onKindNavigated, containEscape, kindFilter]) // eslint-disable-line react-hooks/exhaustive-deps

  const isKindHighlighted = useCallback((name: string, group: string) => {
    return highlightedKind?.name === name && highlightedKind?.group === group
  }, [highlightedKind])

  // Scroll sidebar to show selected kind on mount (deep linking) and on kind changes (keyboard nav)
  const lastScrolledKind = useRef<string | null>(null)
  const isInitialScroll = useRef(true)
  useEffect(() => {
    const kindKey = `${effectiveSelectedKind.group}/${effectiveSelectedKind.name}`
    if (lastScrolledKind.current === kindKey) return
    lastScrolledKind.current = kindKey

    const instant = isInitialScroll.current
    isInitialScroll.current = false

    requestAnimationFrame(() => {
      if (selectedSidebarRef.current) {
        selectedSidebarRef.current.scrollIntoView({
          behavior: instant ? 'instant' : 'smooth',
          block: 'center',
        })
      }
    })
  }, [effectiveSelectedKind.name, effectiveSelectedKind.group])

  return (
    // 224px up to an 1800px window, so the laptop screens between 1536 and
    // 1800 (MacBook Air 15", MacBook Pro 16") keep the room for the table.
    <div className={clsx('w-56 min-[1800px]:w-72 bg-theme-surface dark:bg-theme-base border-r border-theme-border overflow-y-auto overflow-x-hidden shrink-0', className)}>
      {/* py-3 matches the table toolbar's vertical padding so the sidebar
          header and the toolbar align (same band height + border line). */}
      <div className="px-2 py-3 border-b border-theme-border">
        <div className="relative">
          <Search className="absolute left-2 top-1/2 -translate-y-1/2 w-3.5 h-3.5 text-theme-text-tertiary" />
          <Input
            ref={kindSearchRef}
            placeholder="Filter resources..."
            value={kindFilter}
            onChange={(e) => setKindFilter(e.target.value)}
            onKeyDown={handleSearchKeyDown}
            className="w-full pl-7 pr-7 py-2 bg-theme-elevated border border-theme-border-light rounded-lg text-sm text-theme-text-primary placeholder-theme-text-disabled focus:outline-none focus:ring-2 focus:ring-skyhook-500"
          />
          {kindFilter && (
            <button
              onClick={() => setKindFilter('')}
              className="absolute right-1.5 top-1/2 -translate-y-1/2 p-0.5 rounded hover:bg-theme-surface text-theme-text-tertiary hover:text-theme-text-secondary"
            >
              <X className="w-3 h-3" />
            </button>
          )}
        </div>
      </div>
      <nav className="p-2">
        {/* Favorites (pinned kinds) section — always visible */}
        <div className="mb-2">
          <button
            {...favoritesDisclosure.buttonProps}
            onClick={() => setDisplayState({ favoritesExpanded: !favoritesExpanded })}
            className="w-full flex items-center gap-2 px-2 py-1.5 text-xs font-medium text-theme-text-tertiary hover:text-theme-text-secondary uppercase tracking-wide"
          >
            <CollapseChevron open={favoritesExpanded} className="w-3 h-3" />
            <span className="flex-1 text-left">Favorites</span>
            {!favoritesExpanded && pinned.length > 0 && (
              <span className={clsx('text-xs py-0.5 rounded bg-theme-elevated text-theme-text-secondary font-normal normal-case text-center font-mono', pinned.length < 1000 ? 'w-8' : 'w-9')}>
                {pinned.length}
              </span>
            )}
          </button>
          <Collapse open={favoritesExpanded} id={favoritesDisclosure.panelId}>
            <div className="space-y-0.5">
              {pinned.length === 0 ? (
                <div className="px-3 py-2 text-xs text-theme-text-disabled">
                  No pinned resources. Click <Pin className="w-3 h-3 inline" /> on any resource type to pin it here.
                </div>
              ) : (
                pinned.map((p) => {
                  const isResourceSelected =
                    (effectiveSelectedKind.name === p.name && effectiveSelectedKind.group === p.group) ||
                    (effectiveSelectedKind.kind.toLowerCase() === p.kind.toLowerCase() && effectiveSelectedKind.group === p.group)
                  const highlighted = isKindHighlighted(p.name, p.group)
                  return (
                    <ResourceTypeButton
                      key={`${p.name}-${p.group}`}
                      ref={highlighted ? highlightedRef : (isResourceSelected ? selectedSidebarRef : null)}
                      resource={{ name: p.name, kind: p.kind, group: p.group, version: '', namespaced: true, isCrd: false, verbs: [] }}
                      count={counts[p.group ? `${p.group}/${p.kind}` : p.kind] ?? null}
                      coverage={resourceCoverage?.[p.group ? `${p.group}/${p.kind}` : p.kind]}
                      isSelected={isResourceSelected}
                      isHighlighted={highlighted}
                      isForbidden={forbiddenKinds.has(p.group ? `${p.group}/${p.kind}` : p.kind)}
                      isPinned={true}
                      onTogglePin={() => togglePin(p)}
                      onClick={() => selectKind({ name: p.name, kind: p.kind, group: p.group })}
                    />
                  )
                })
              )}
            </div>
          </Collapse>
        </div>
        {integrationCategories.length > 0 && (
          <div className="mb-2">
            <div className="px-2 py-1.5 text-xs font-medium text-theme-text-tertiary uppercase tracking-wide">Integrations</div>
            <div className="space-y-0.5">
              {integrationCategories.map((category) => {
                const workspace = categoryWorkspaces![category.name]
                const open = integrationOpen(category.name)
                const label = workspace.label ?? category.name
                const beneathRaw = workspace.tools ?? (workspace.label ? category.name : undefined)
                const beneath = beneathRaw && beneathRaw !== label ? beneathRaw : undefined
                const panelId = disclosurePanelId(categoryPanelBase, category.name)
                const Icon = workspace.icon
                return (
                  <div key={category.name}>
                    <div className="flex items-center min-w-0">
                      <button
                        aria-expanded={open}
                        aria-controls={panelId}
                        aria-label={`${open ? 'Collapse' : 'Expand'} ${label}`}
                        onClick={() => setOpenIntegration(open ? null : category.name)}
                        className="p-1 rounded text-theme-text-tertiary hover:text-theme-text-secondary shrink-0"
                      >
                        <CollapseChevron open={open} className="w-3 h-3" />
                      </button>
                      <button
                        onClick={() => {
                          const first = workspace.destinations[0]
                          // Opening waits for the page: set here, it would be the
                          // state the remounted sidebar starts from, already open.
                          if (!first || destinationActive(first)) setOpenIntegration(category.name)
                          else selectDestination(first)
                        }}
                        title={rawCRDGroupTitle(category.resources)}
                        className="flex-1 flex items-center gap-1.5 min-[1800px]:gap-2 pl-1 pr-2 xl:pr-3 py-1.5 rounded-lg text-sm min-w-0 font-medium text-theme-text-primary hover:bg-theme-elevated"
                      >
                        {Icon && <Icon className="w-4 h-4 shrink-0" />}
                        <span className="flex-1 min-w-0 text-left leading-tight">
                          <span className="block [overflow-wrap:anywhere]">{label}</span>
                          {beneath && <span className="block line-clamp-2 text-xs font-normal text-theme-text-tertiary">{beneath}</span>}
                        </span>
                        <AttentionCount count={workspace.count} lowerBound={workspace.countLowerBound} title={workspace.countTitle} />
                      </button>
                    </div>
                    <Collapse open={open} id={panelId}>
                      <IntegrationContents
                        workspace={workspace}
                        destinations={sidebarDestinationsMatching(category.name, category.resources, workspace.destinations, kindFilter, workspace.label, workspace.tools)}
                        isActive={destinationActive}
                        onSelect={selectDestination}
                        isPinned={(k) => isPinned(k.name, k.group)}
                        onTogglePin={(k) => togglePin({ name: k.name, kind: k.kind, group: k.group })}
                        highlightedId={highlightedResult?.type === 'view' && highlightedResult.category === category.name ? highlightedResult.destination.id : undefined}
                        highlightedRef={highlightedRef}
                        otherKindsCount={otherKinds(category).length}
                        filtering={isKindFiltering}
                        kindsOpen={isKindFiltering || kindsOpen(category.name)}
                        onToggleKinds={() => toggleKinds(category.name)}
                        kindsPanelId={disclosurePanelId(categoryPanelBase, `${category.name}-kinds`)}
                      />
                      <Collapse open={isKindFiltering || kindsOpen(category.name)} id={disclosurePanelId(categoryPanelBase, `${category.name}-kinds`)}>
                        <div className="space-y-0.5 pl-4">
                          {otherKinds(category).map((resource, index, list) => {
                            const resourceIsPinned = isPinned(resource.name, resource.group)
                            const isResourceSelected = isSelectedKind(resource)
                            const highlighted = isKindHighlighted(resource.name, resource.group)
                            const runtimeSuffix = category.name === 'Agents' ? agentRuntimeSuffix(resource.group) : undefined
                            const groupLabel = category.name === 'Agents' && runtimeSuffix ? null : groupHeaderBefore(list, index)
                            return (
                              <div key={`${resource.group}/${resource.name}`}>
                                {groupLabel && (
                                  <div className="pl-6 pr-2 pt-1.5 pb-0.5 text-[10.5px] font-mono text-theme-text-tertiary truncate" title={groupLabel}>{groupLabel}</div>
                                )}
                                <ResourceTypeButton
                                  ref={highlighted ? highlightedRef : (isResourceSelected ? selectedSidebarRef : null)}
                                  resource={resource}
                                  count={counts[resource.group ? `${resource.group}/${resource.kind}` : resource.kind] ?? null}
                                  coverage={resourceCoverage?.[resource.group ? `${resource.group}/${resource.kind}` : resource.kind]}
                                  isSelected={isResourceSelected && !resourceIsPinned}
                                  isHighlighted={highlighted}
                                  isForbidden={forbiddenKinds.has(resource.group ? `${resource.group}/${resource.kind}` : resource.kind)}
                                  isPinned={resourceIsPinned}
                                  onTogglePin={() => togglePin({ name: resource.name, kind: resource.kind, group: resource.group })}
                                  onClick={() => selectKind({ name: resource.name, kind: resource.kind, group: resource.group })}
                                  indent
                                  suffix={runtimeSuffix}
                                />
                              </div>
                            )
                          })}
                        </div>
                      </Collapse>
                    </Collapse>
                  </div>
                )
              })}
            </div>
          </div>
        )}
        {plainCategories ? (
          // Dynamic categories from API
          plainCategories.map((category) => {
            const isExpanded = effectiveExpandedCategories.has(category.name)
            const rawGroupTitle = rawCRDGroupTitle(category.resources)
            return (
              <div key={category.name} className="mb-2">
                <button
                  aria-expanded={isExpanded}
                  aria-controls={disclosurePanelId(categoryPanelBase, category.name)}
                  onClick={() => toggleCategory(category.name)}
                  className="w-full flex items-center gap-2 px-2 py-1.5 text-xs font-semibold text-theme-text-tertiary hover:text-theme-text-secondary uppercase tracking-wide"
                >
                  <CollapseChevron open={isExpanded} className="w-3 h-3" />
                  <span className="flex-1 text-left truncate" title={rawGroupTitle}>{category.name}</span>
                  {!isExpanded && (
                    <span className="text-xs py-0.5 px-1 min-w-8 rounded bg-theme-elevated text-theme-text-secondary font-normal normal-case text-center font-mono">
                      {category.totalLabel}
                    </span>
                  )}
                </button>
                <Collapse open={isExpanded} id={disclosurePanelId(categoryPanelBase, category.name)}>
                  <div className="space-y-0.5">
                    {category.visibleResources.map((resource) => {
                      const resourceIsPinned = isPinned(resource.name, resource.group)
                      const isResourceSelected =
                        (effectiveSelectedKind.name === resource.name && effectiveSelectedKind.group === resource.group) ||
                        (effectiveSelectedKind.kind.toLowerCase() === resource.kind.toLowerCase() && effectiveSelectedKind.group === resource.group)
                      // If the resource is pinned, let the Favorites section own the highlight
                      const showSelected = isResourceSelected && !resourceIsPinned
                      const highlighted = isKindHighlighted(resource.name, resource.group)
                      return (
                      <ResourceTypeButton
                        key={`${resource.group}/${resource.name}`}
                        ref={highlighted ? highlightedRef : (isResourceSelected ? selectedSidebarRef : null)}
                        resource={resource}
                        count={counts[resource.group ? `${resource.group}/${resource.kind}` : resource.kind] ?? null}
                        coverage={resourceCoverage?.[resource.group ? `${resource.group}/${resource.kind}` : resource.kind]}
                        isSelected={showSelected}
                        isHighlighted={highlighted}
                        isForbidden={forbiddenKinds.has(resource.group ? `${resource.group}/${resource.kind}` : resource.kind)}
                        isPinned={resourceIsPinned}
                        onTogglePin={() => togglePin({ name: resource.name, kind: resource.kind, group: resource.group })}
                        onClick={() => selectKind({ name: resource.name, kind: resource.kind, group: resource.group })}
                      />
                      )
                    })}
                  </div>
                </Collapse>
              </div>
            )
          })
        ) : (
          // Fallback to core resources while loading
          CORE_RESOURCE_TYPES.map((type) => {
            // Fallback: type.label is display name like 'Pods', counts are keyed by Kind like 'Pod'
            // Remove trailing 's' for singular kind lookup (hacky but works for fallback)
            const kindKey = type.label.endsWith('s') && !type.label.endsWith('ss')
              ? type.label.slice(0, -1)
              : type.label
            const Icon = getResourceIcon(kindKey)
            const count = counts[kindKey] ?? null
            const isSelected = effectiveSelectedKind.name === type.kind && !effectiveSelectedKind.group
            return (
              <button
                key={type.kind}
                onClick={() => {
                  selectKind({ name: type.kind, kind: type.label, group: '' })
                }}
                className={clsx(
                  'w-full flex items-center gap-3 px-3 py-2 rounded-lg text-sm transition-colors',
                  isSelected
                    ? 'selection-strong selection-text'
                    : 'text-theme-text-secondary hover:bg-theme-elevated hover:text-theme-text-primary'
                )}
              >
                <Icon className="w-4 h-4 shrink-0" />
                <span className="flex-1 text-left">{type.label}</span>
                {count === null ? (
                  <Tooltip content={COUNT_UNAVAILABLE_MESSAGE} position="left">
                    <span
                      className={clsx(
                        'badge font-mono text-theme-text-disabled',
                        isSelected ? 'bg-skyhook-500/30 selection-text' : 'bg-theme-elevated',
                      )}
                      aria-label={COUNT_UNAVAILABLE_MESSAGE}
                    >
                      –
                    </span>
                  </Tooltip>
                ) : (
                  <Tooltip disabled={!resourceCountHint(resourceCoverage?.[kindKey])} content={resourceCountHint(resourceCoverage?.[kindKey])} position="left">
                    <span className={clsx(
                      'badge font-mono',
                      isSelected ? 'bg-skyhook-500/30 selection-text' : 'bg-theme-elevated',
                    )}>
                      {resourceCountLabel(count, resourceCoverage?.[kindKey])}
                    </span>
                  </Tooltip>
                )}
              </button>
            )
          })
        )}

        {/* Toggle for showing/hiding empty kinds and groups */}
        {hiddenKindsCount > 0 || hiddenGroupsCount > 0 || showEmptyKinds ? (
          <button
            onClick={() => setDisplayState({ showEmptyKinds: !showEmptyKinds })}
            className="w-full flex items-center gap-2 px-3 py-2 mt-2 text-xs text-theme-text-tertiary hover:text-theme-text-secondary border-t border-theme-border"
          >
            {showEmptyKinds ? (
              <>
                <EyeOff className="w-3.5 h-3.5" />
                <span>Hide empty</span>
              </>
            ) : (
              <>
                <Eye className="w-3.5 h-3.5" />
                <span>
                  Show {hiddenKindsCount + hiddenGroupsCount} empty
                  {hiddenGroupsCount > 0 && ` (${hiddenGroupsCount} groups)`}
                </span>
              </>
            )}
          </button>
        ) : null}
      </nav>
    </div>
  )
}

function sortByGroup(resources: APIResource[]): APIResource[] {
  const size = new Map<string, number>()
  for (const r of resources) size.set(r.group, (size.get(r.group) ?? 0) + 1)
  return [...resources].sort((a, b) =>
    a.group === b.group
      ? a.kind.localeCompare(b.kind)
      : (size.get(b.group) ?? 0) - (size.get(a.group) ?? 0) || a.group.localeCompare(b.group),
  )
}

const AGENT_RUNTIME_GROUP_SUFFIX: Record<string, string> = {
  'ate.dev': 'Substrate',
  'agents.x-k8s.io': 'Sandbox',
  'extensions.agents.x-k8s.io': 'Sandbox',
  'api.kagent.dev': 'kagent',
}

function agentRuntimeSuffix(group: string): string | undefined {
  return AGENT_RUNTIME_GROUP_SUFFIX[group]
}

function groupHeaderBefore(resources: APIResource[], index: number): string | null {
  const groups = new Set(resources.map(r => r.group))
  if (groups.size < 2) return null
  const group = resources[index]?.group
  if (index > 0 && resources[index - 1]?.group === group) return null
  return group || 'core'
}

function AttentionCount({ count, lowerBound, title }: { count?: number | null; lowerBound?: boolean; title?: string }) {
  if (count === null || (count === 0 && lowerBound)) {
    return (
      <Tooltip content={title ?? COUNT_UNAVAILABLE_MESSAGE} position="left">
        <span className="text-xs py-0.5 rounded text-center font-mono w-8 bg-theme-elevated text-theme-text-disabled shrink-0">–</span>
      </Tooltip>
    )
  }
  if (count === undefined || count <= 0) return null
  return (
    <Tooltip content={title ?? `${count}`} position="left">
      <span className={clsx('text-xs py-0.5 rounded text-center font-mono status-degraded shrink-0', lowerBound ? 'min-w-8 px-1' : 'w-8')}>
        {lowerBound && certaintyGlyph('lower_bound')}
        {count}
      </span>
    </Tooltip>
  )
}

// An open integration: its destinations, then its remaining kinds folded under
// "Other kinds". While the sidebar is filtered, `destinations` are the ones
// that match and the kinds are forced open, so they get a label, not a toggle.
function IntegrationContents({
  workspace,
  destinations,
  isActive,
  onSelect,
  isPinned,
  onTogglePin,
  otherKindsCount,
  filtering,
  kindsOpen,
  onToggleKinds,
  kindsPanelId,
  highlightedId,
  highlightedRef,
}: {
  workspace: SidebarCategoryWorkspace
  destinations: SidebarCategoryDestination[]
  isActive: (d: SidebarCategoryDestination) => boolean
  onSelect: (d: SidebarCategoryDestination) => void
  isPinned: (kind: SelectedKindInfo) => boolean
  onTogglePin: (kind: SelectedKindInfo) => void
  otherKindsCount: number
  filtering: boolean
  kindsOpen: boolean
  onToggleKinds: () => void
  kindsPanelId: string
  highlightedId?: string
  highlightedRef: React.RefObject<HTMLButtonElement | null>
}) {
  const sectioned = new Set(workspace.destinations.map((d) => d.section).filter(Boolean)).size > 1
  return (
    <div className="space-y-0.5 pt-0.5">
      {destinations.map((d, index) => {
        const active = isActive(d)
        const pinned = !!d.kind && isPinned(d.kind)
        const heading = sectioned && d.section && (index === 0 || destinations[index - 1].section !== d.section) ? d.section : undefined
        return (
          <div key={d.id}>
            {heading && (
              <div className={clsx('pl-9 xl:pl-10 pr-2 pb-0.5 text-[10.5px] font-semibold uppercase tracking-wide text-theme-text-tertiary', index === 0 ? 'pt-1' : 'pt-2')}>
                {heading}
              </div>
            )}
            <button
              ref={highlightedId === d.id ? highlightedRef : undefined}
              onClick={() => onSelect(d)}
              aria-current={active && !d.child ? 'page' : undefined}
              className={clsx(
                'w-full flex items-center gap-1 min-[1800px]:gap-2 pl-9 xl:pl-10 pr-1.5 min-[1800px]:pr-3 py-1.5 rounded-lg text-sm transition-colors min-w-0 group/kind',
                active && !d.child
                  ? 'selection-strong selection-text'
                  : highlightedId === d.id
                    ? 'bg-theme-hover text-theme-text-primary'
                    : active
                      ? 'text-theme-text-primary font-medium hover:bg-theme-elevated'
                      : 'text-theme-text-secondary hover:bg-theme-elevated hover:text-theme-text-primary',
              )}
            >
              <span className="min-w-0 flex-1 text-left [overflow-wrap:anywhere]">{d.label}</span>
              {d.kind && (
                // A destination that is a kind's list takes the kind's place, favorites included.
                <span
                  role="button"
                  onClick={(e) => {
                    e.stopPropagation()
                    onTogglePin(d.kind!)
                  }}
                  className={clsx(
                    'p-0.5 rounded transition-all hover:bg-theme-hover shrink-0',
                    pinned ? 'text-theme-text-secondary' : 'opacity-0 group-hover/kind:opacity-100 text-theme-text-disabled',
                  )}
                  title={pinned ? 'Unpin from favorites' : 'Pin to favorites'}
                >
                  <Pin className={clsx('w-3 h-3', pinned && 'fill-current')} />
                </span>
              )}
              <AttentionCount count={d.count} lowerBound={d.countLowerBound} title={d.countTitle} />
            </button>
            {d.child && (
              <div
                className="ml-12 xl:ml-14 mr-1 my-0.5 pl-2 pr-2 py-1 rounded-md text-xs font-medium truncate selection-strong selection-text border-l-2 border-skyhook-500"
                title={d.child.title ?? d.child.label}
                aria-current="page"
              >
                {d.child.label}
              </div>
            )}
          </div>
        )
      })}
      {workspace.scopeNote && (
        <div className="pl-10 pr-2 pt-0.5 text-[11px] text-theme-text-tertiary">{workspace.scopeNote}</div>
      )}
      {otherKindsCount === 0 ? null : filtering ? (
        <div className="pl-9 xl:pl-10 pr-2 pt-2 pb-0.5 text-[10.5px] font-semibold uppercase tracking-wide text-theme-text-tertiary">Other kinds</div>
      ) : (
        <button
          aria-expanded={kindsOpen}
          aria-controls={kindsPanelId}
          onClick={onToggleKinds}
          className="w-full flex items-center gap-1.5 pl-9 xl:pl-10 pr-2 pt-1.5 pb-1 text-[10.5px] font-semibold uppercase tracking-wide text-theme-text-tertiary hover:text-theme-text-secondary"
        >
          <CollapseChevron open={kindsOpen} className="w-3 h-3" />
          <span>Other kinds ({otherKindsCount})</span>
        </button>
      )}
    </div>
  )
}
