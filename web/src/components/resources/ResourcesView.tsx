import { useState, useMemo, useCallback } from 'react'
import { useLocation, useNavigate } from 'react-router-dom'
import { useQuery } from '@tanstack/react-query'
import { fetchJSON, useNamespaceScope, isForbiddenError, isKindSyncFailed, isStillLoadingError, useCapabilities, useNamespaceCapabilities, useResources, useSecretCertExpiry, useTopPodMetrics, useTopNodeMetrics, useBulkDeleteResources, useBulkRestartWorkloads, useBulkRestartPods, useBulkRerunJobs, useBulkScaleWorkloads, useAuditBadges, useIssues, fetchResourceList, isListTooLargeError, isUnretryableReadError, useRadarFeature } from '../../api/client'
import { useResourceActionAdapter } from '../../api/resourceActions'
import { isBadgeWorthy } from '../../utils/auditBadges'
import { ISSUE_SEVERITY_RANK } from '@skyhook-io/k8s-ui'
import type { Issue, AuditBadgeMessage } from '@skyhook-io/k8s-ui'
import { stripBasename } from '../../api/config'
import { createListRefetchInterval, listSyncPending, type ResourceListResult } from '../../api/resourceLists'
import { useAPIResources } from '../../api/apiResources'
import { useConnection } from '../../context/ConnectionContext'
import { useIsFeatureDisabled } from '../../context/NavCustomization'
import { getSecretStoreProviderType } from '@skyhook-io/k8s-ui'
import { formatBoundaryTime } from '@skyhook-io/k8s-ui/utils/workload-history-notes'
import { usePinnedKinds } from '../../hooks/useFavorites'
import { useResourceCounts } from '../../hooks/useResourceCounts'
import { useIntegrationSidebars } from '../../integrations/sidebarWorkspaces'
import { isVeleroBackupKind } from '../velero/routes'
import { useKargoFreightAliases } from '../../api/kargo'
import { KARGO_GROUP } from '../kargo/routes'
import { renderResourceKindList, resourceKindListMode, useResourceHostFeatures } from '../../integrations/resourceHostMeta'
import { useOpenLogs, useOpenWorkloadLogs } from '../dock'
import {
  canBulkRestartKind,
  canRerunJobs,
  canBulkScaleKind,
  ResourcesView as BaseResourcesView,
  CORE_RESOURCES,
  intersectWorkloadWrites,
  hasCuratedColumns,
} from '@skyhook-io/k8s-ui'
import type { APIResource, Capabilities, ResourceQueryResult, WorkloadWritePermissions } from '@skyhook-io/k8s-ui'
import type { SelectedResource } from '../../types'
import { apiVersionToGroup, kindToPluralWithGroup, type NavigateToResource } from '../../utils/navigation'
import { CreateResourceDialog } from '../shared/CreateResourceDialog'
import { starterFor } from '../../utils/skeleton-yaml'
import { EmptyNamespaceHint } from './EmptyNamespaceHint'
import { emptyNamespaceHint } from './namespaceHint'

interface ResourcesViewProps {
  namespaces: string[]
  selectedResource?: SelectedResource | null
  onResourceClick?: (resource: SelectedResource | null) => void
  onResourceClickYaml?: NavigateToResource
  onKindChange?: () => void
  onClearNamespaces?: () => void
  rememberedKindSearch?: (kind: { name: string; group: string }) => string | undefined
  onKindFiltersChange?: (kind: { name: string; group: string }, search: string) => void
  onApplyNamespacesToAllSections?: (namespaces: string[]) => Promise<unknown> | void
}

type SelectedKindInfo = { name: string; kind: string; group: string } | null

const EMPTY_RESOURCE_COUNTS: Record<string, number> = {}
const LARGE_RESOURCE_LIST_LIMIT = 25000
const LARGE_RESOURCE_LIST_GUARD_KEYS = new Set([
  'Pod',
  'Event',
  'apps/ReplicaSet',
  'discovery.k8s.io/EndpointSlice',
])
// Kinds the server slims with ?include=summary: rows carry only the fields the
// table reads (5–8x smaller for pods — a production pod is ~9–13KB raw,
// ~1–2.5KB slimmed), so the browser holds far more rows before the guard must
// block. The detail drawer is unaffected — row clicks always refetch the full
// object.
const SUMMARY_LIST_KINDS = new Set(['Pod', 'apps/ReplicaSet'])
const SUMMARY_LIST_LIMIT = 50000

const deniedWorkloadWrites: WorkloadWritePermissions = {
  deployments: false,
  daemonSets: false,
  statefulSets: false,
  rollouts: false,
  createJobs: false,
}

function resourceCountKey(kind: NonNullable<SelectedKindInfo>): string {
  return kind.group ? `${kind.group}/${kind.kind}` : kind.kind
}

function namespacedKind(apiResources: APIResource[] | undefined, kind: SelectedKindInfo): boolean {
  if (!kind) return false
  const match = apiResources?.find(r => r.name === kind.name && r.group === kind.group)
    ?? CORE_RESOURCES.find(r => r.name === kind.name && r.group === kind.group)
  return match?.namespaced ?? false
}

function hasResourceCount(counts: Record<string, number> | undefined, key: string): boolean {
  return Object.prototype.hasOwnProperty.call(counts ?? {}, key)
}

export function ResourcesView({ namespaces, selectedResource, onResourceClick, onResourceClickYaml, onKindChange, onClearNamespaces, rememberedKindSearch, onKindFiltersChange, onApplyNamespacesToAllSections }: ResourcesViewProps) {
  const location = useLocation()
  const navigate = useNavigate()
  const { connection } = useConnection()
  const { data: namespaceScope } = useNamespaceScope()

  const { data: capabilities, isPending: capabilitiesPending } = useCapabilities()
  const hostFeatures = useResourceHostFeatures()
  const namespaceForCapabilities = namespaces.length === 1 ? namespaces[0] : undefined
  const { data: namespaceCapabilities } = useNamespaceCapabilities(namespaceForCapabilities, capabilities)
  const namespaceCapabilityNames = useMemo(() => namespaces.length > 1 ? [...namespaces].sort() : [], [namespaces])
  const { data: namespaceCapabilitiesList } = useQuery<Array<Pick<Capabilities, 'workloadWrites'>>>({
    queryKey: ['capabilities', 'namespaces', namespaceCapabilityNames],
    queryFn: async () => {
      const results = await Promise.allSettled(
        namespaceCapabilityNames.map(async ns => ({
          namespace: ns,
          capabilities: await fetchJSON<Capabilities>(`/capabilities?namespace=${encodeURIComponent(ns)}`),
        }))
      )
      return results.map((result, index) => {
        if (result.status === 'fulfilled') {
          return { workloadWrites: result.value.capabilities.workloadWrites }
        }
        console.warn(`Failed to fetch namespace capabilities for ${namespaceCapabilityNames[index]}, withholding workload writes:`, result.reason)
        return { workloadWrites: deniedWorkloadWrites }
      })
    },
    enabled: namespaceCapabilityNames.length > 1 && capabilities != null,
    staleTime: 60000,
  })
  const multiNamespaceWorkloadWrites = useMemo(() => intersectWorkloadWrites(namespaceCapabilitiesList), [namespaceCapabilitiesList])

  // API resources discovery
  const { data: apiResources } = useAPIResources()

  // Track the selected kind from the k8s-ui component
  const [selectedKind, setSelectedKind] = useState<SelectedKindInfo>(null)
  const { data: issuesData } = useIssues(namespaces, selectedKind?.group === 'batch' && selectedKind?.name === 'cronjobs', 'CronJob')
  const operationalIssues = useMemo(() => {
    const result: Record<string, Issue> = {}
    for (const issue of issuesData?.issues ?? []) {
      if (issue.kind !== 'CronJob' || issue.group !== 'batch') continue
      const key = `${issue.namespace ?? ''}/${issue.name}`
      const previous = result[key]
      if (!previous || ISSUE_SEVERITY_RANK[issue.severity] > ISSUE_SEVERITY_RANK[previous.severity] ||
        (issue.severity === previous.severity && issue.id < previous.id)) result[key] = issue
    }
    return result
  }, [issuesData])
  const sidebarCategoryWorkspaces = useIntegrationSidebars({ apiResources, namespaces, cnpg: { withMetrics: selectedKind?.group === 'postgresql.cnpg.io' } })
  // The Stage and Promotion lists show each Freight's alias beside its
  // versions. Aliases come from Freight the caller may read; without them the
  // cells show versions only.
  const viewingKargoFreightLists = selectedKind?.group === KARGO_GROUP && (selectedKind.name === 'stages' || selectedKind.name === 'promotions')
  const kargoAliasesSupported = useRadarFeature('kargoWorkspace').support === 'supported'
  const { data: kargoAliases } = useKargoFreightAliases(namespaces, { enabled: viewingKargoFreightLists && kargoAliasesSupported })
  const workloadWrites = namespaces.length === 0
    ? capabilities?.workloadWrites
    : namespaces.length === 1
      ? namespaceCapabilities?.workloadWrites
      : multiNamespaceWorkloadWrites
  const canBulkRestartSelectedKind = useMemo(() => canBulkRestartKind(selectedKind, workloadWrites), [selectedKind, workloadWrites])
  const canBulkScaleSelectedKind = useMemo(() => canBulkScaleKind(selectedKind, workloadWrites), [selectedKind, workloadWrites])

  // Lightweight resource counts for sidebar badges (~2KB instead of ~608MB)
  const { data: countsData, isError: countsIsError } = useResourceCounts(namespaces)

  // Determine if selected kind is a CRD (only CRDs should send ?group= to backend)
  const isSelectedCrd = useMemo(() => {
    if (!selectedKind) return false
    // Check API resources first, fall back to CORE_RESOURCES
    const match = apiResources?.find(r => r.name === selectedKind.name && r.group === selectedKind.group)
      ?? CORE_RESOURCES.find(r => r.name === selectedKind.name && r.group === selectedKind.group)
    return match?.isCrd ?? (!!selectedKind.group) // default: has group = likely CRD
  }, [selectedKind, apiResources])

  // The canonical Kind for the selected resource. selectedKind.kind is the plural
  // URL segment for CRDs/grouped kinds (e.g. "ingressroutes", "ingresses") — only
  // core no-group kinds resolve to the real Kind there — so resolve it via
  // discovery to match audit findings, which key by the real Kind ("IngressRoute").
  const selectedKindCanonical = useMemo(() => {
    if (!selectedKind) return undefined
    const match = apiResources?.find(r => r.name === selectedKind.name && r.group === selectedKind.group)
      ?? CORE_RESOURCES.find(r => r.name === selectedKind.name && r.group === selectedKind.group)
    return match?.kind ?? selectedKind.kind
  }, [selectedKind, apiResources])

  // Cluster Audit findings for the selected kind, keyed by "namespace/name" for
  // the resource list. The list shows ONE kind at a time, so ns/name is enough;
  // we still match the finding's group for every resource so a
  // kind shared across groups doesn't bleed findings across the two lists. Only
  // "badge-worthy" findings count (reference-integrity / lifecycle) — posture
  // and best-practice nags fire near-universally and would just be noise.
  const checksDisabled = useIsFeatureDisabled('checks')
  const audit = useAuditBadges(namespaces, { enabled: !checksDisabled })
  const auditBadges = useMemo(() => {
    if (checksDisabled || !selectedKind || !audit.data?.findings) return undefined
    const wantGroup = selectedKind.group
    const map: Record<string, { danger: number; warning: number; messages: AuditBadgeMessage[] }> = {}
    for (const f of audit.data.findings) {
      if (f.kind !== selectedKindCanonical || (f.group ?? '') !== wantGroup) continue
      if (!isBadgeWorthy(f, audit.data.checks)) continue
      const k = `${f.namespace || ''}/${f.name}`
      const cur = map[k] ?? { danger: 0, warning: 0, messages: [] }
      if (f.severity === 'danger') cur.danger++
      else if (f.severity === 'warning') cur.warning++
      cur.messages.push({ severity: f.severity, message: f.message })
      map[k] = cur
    }
    for (const cur of Object.values(map)) {
      cur.messages.sort((a, b) => (a.severity === 'danger' ? 0 : 1) - (b.severity === 'danger' ? 0 : 1))
    }
    return map
  }, [checksDisabled, audit.data?.findings, audit.data?.checks, selectedKind, selectedKindCanonical])

  const selectedCountKey = selectedKind && selectedKindCanonical
    ? resourceCountKey({ ...selectedKind, kind: selectedKindCanonical })
    : ''
  const selectedCount = selectedCountKey ? countsData?.counts[selectedCountKey] : undefined
  const selectedCountKnown = selectedCountKey ? hasResourceCount(countsData?.counts, selectedCountKey) : false
  const selectedCountUnavailable = selectedCountKey ? countsData?.unavailable?.includes(selectedCountKey) ?? false : false
  const isSelectedKindGuarded = selectedCountKey !== '' && LARGE_RESOURCE_LIST_GUARD_KEYS.has(selectedCountKey)
  const selectedKindSummaryServed = SUMMARY_LIST_KINDS.has(selectedCountKey)
  const selectedKindRowLimit = selectedKindSummaryServed ? SUMMARY_LIST_LIMIT : LARGE_RESOURCE_LIST_LIMIT
  // While still 'connecting', /resource-counts is unavailable — its error
  // must NOT unlatch the large-list guard, or a huge Pods list could fetch
  // unguarded on exactly the clusters the guard protects. Counts arrive
  // right after 'connected' and settle the guard then.
  const syncShellActive = connection.state === 'connecting'
  // A reasoned unavailable count must reach the list endpoint, which supplies
  // the collector error without materializing an unchecked large payload.
  const selectedCountReadFailure = selectedCountUnavailable &&
    Boolean(countsData?.reasons?.[selectedCountKey]) &&
    countsData?.reasons?.[selectedCountKey] !== 'kind_sync_pending'
  const selectedCountPendingSync =
    (selectedCountUnavailable && countsData?.reasons?.[selectedCountKey] === 'kind_sync_pending') ||
    (syncShellActive && selectedCountUnavailable && !selectedCountReadFailure)
  const waitingForGuardCount = isSelectedKindGuarded &&
    ((!countsData && (!countsIsError || syncShellActive)) || selectedCountPendingSync)
  const largeListBlocked = isSelectedKindGuarded && countsData != null && !selectedCountPendingSync && !selectedCountReadFailure &&
    (selectedCountUnavailable || (selectedCountKnown && (selectedCount ?? 0) > selectedKindRowLimit))
  const selectedKindQueryBlocked = waitingForGuardCount || largeListBlocked
  const podCount = countsData?.counts.Pod
  const podCountKnown = hasResourceCount(countsData?.counts, 'Pod')
  const podCountUnavailable = countsData?.unavailable?.includes('Pod') ?? false
  // Metrics rows are ~100B each (ns/name + cpu/mem), so they track the pods
  // guard rather than the raw-list limit.
  const podCountAllowsBulkMetrics = countsData != null && podCountKnown && !podCountUnavailable && (podCount ?? 0) <= SUMMARY_LIST_LIMIT
  const selectedKindName = selectedKind?.name.toLowerCase() ?? ''
  const topPodMetricsEnabled = selectedKindName === 'pods' && podCountAllowsBulkMetrics
  // Node metrics back the Nodes table and, for the Pods table, the pod-vs-node
  // context line in the CPU/Memory tooltip (a pod can be fine against its own
  // limit yet at risk from a saturated node). A Radar that says what its Pod
  // sums cover also limits how many Pods it adds up. An older one does neither,
  // so its Nodes table needs a Pod count under the limit and no namespace filter.
  const viewingNodes = selectedKindName === 'nodes' && !selectedKind?.group
  const topNodesCoverage = useRadarFeature('topNodesCoverage').support === 'supported'
  const nodeLimits = useRadarFeature('nodeLimits').support === 'supported'
  const topNodeMetricsEnabled = viewingNodes
    ? topNodesCoverage || (namespaces.length === 0 && podCountAllowsBulkMetrics)
    : selectedKindName === 'pods' && podCountAllowsBulkMetrics
  const largeListGuard = selectedKind && largeListBlocked
    ? {
        kind: selectedKind.name,
        count: selectedCountUnavailable ? undefined : selectedCount,
        reason: selectedCountUnavailable ? 'count-unavailable' as const : 'too-many' as const,
        limit: selectedKindRowLimit,
        namespaces,
      }
    : null

  const loadingInterval = useMemo(() => createListRefetchInterval(120000), [])
  const { support: secretLiveReadSupport } = useRadarFeature('secretLiveRead')
  const secretLiveRead = secretLiveReadSupport === 'supported'
  // Read live as the person on each request, with no watch behind it: the
  // list refreshes when they ask, not on a timer.
  const secretsReadLive = secretLiveRead && capabilities?.secretCollection === 'disabled-by-policy'
  const viewingSecrets = selectedKind?.kind === 'Secret' && !selectedKind.group
  const selectedKindReadLive = secretsReadLive && viewingSecrets

  // Certificate expiry for the Secrets list. Read live, it is only fetched
  // while that list is open, so elsewhere it waits to learn how it is read.
  const certExpiryQuery = useSecretCertExpiry(namespaces, viewingSecrets || (!capabilitiesPending && !secretsReadLive), secretsReadLive)
  const certExpiry = certExpiryQuery.data
  const certExpiryError = certExpiryQuery.isError
  const refetchCertExpiry = certExpiryQuery.refetch

  const selectedKindListsAsTable = resourceKindListMode(selectedKind, hostFeatures, capabilitiesPending) === 'table'

  // Fetch full data only for the selected kind
  const selectedKindQuery = useQuery({
    queryKey: ['resources', selectedKind?.name, isSelectedCrd ? selectedKind?.group : '', namespaces],
    queryFn: async ({ signal }): Promise<ResourceListResult<any>> => {
      if (!selectedKind) return { items: [], coverage: { status: 'unknown' }, printerTable: null }
      // Only CRDs can declare printer columns, and a curated kind discards the
      // result — so table mode is requested from exactly the kinds that can use
      // it. Resolving a table costs the server a CRD read per request; doing
      // that for a kind whose columns are hand-curated is pure waste.
      const wantsTable = isSelectedCrd && !!selectedKind.group && !hasCuratedColumns(selectedKind.name, selectedKind.group)
      return fetchResourceList(selectedKind.name, {
        namespaces, group: isSelectedCrd ? selectedKind.group : undefined,
        summary: selectedKindSummaryServed, table: wantsTable, signal,
      })
    },
    enabled: !!selectedKind && !selectedKindQueryBlocked && selectedKindListsAsTable,
    staleTime: 30000,
    // Safety net — SSE k8s_event drives near-real-time invalidation. A list
    // whose namespaces are still loading is re-read until they finish.
    refetchInterval: selectedKindReadLive ? false : loadingInterval,
    retry: (failureCount: number, error: Error) => {
      if (isForbiddenError(error) || isKindSyncFailed(error) || isUnretryableReadError(error)) return false
      // Cluster still connecting, or this kind's informer still completing
      // its initial sync: keep the query in its loading state and retry —
      // the header's sync-progress label explains the wait.
      if (isStillLoadingError(error)) return true
      return failureCount < 3
    },
    retryDelay: (failureCount: number, error: Error) =>
      isStillLoadingError(error) ? 2000 : Math.min(1000 * 2 ** failureCount, 30000),
  })

  // Map to ResourceQueryResult shape
  const refetchSelectedKind = selectedKindQuery.refetch
  const selectedKindQueryResult: ResourceQueryResult | undefined = useMemo(() => {
    if (!selectedKind) return undefined
    return {
      resourceName: selectedKind.name,
      group: selectedKind.group,
      coverage: selectedKindQuery.data?.coverage,
      sveltosClassifications: selectedKindQueryBlocked ? undefined : selectedKindQuery.data?.sveltosClassifications,
      data: selectedKindQueryBlocked ? [] : selectedKindQuery.data?.items,
      isLoading: waitingForGuardCount || selectedKindQuery.isLoading,
      error: selectedKindQueryBlocked ? undefined : selectedKindQuery.error,
      refetch: selectedKindReadLive
        ? () => { void refetchSelectedKind(); void refetchCertExpiry() }
        : refetchSelectedKind,
      dataUpdatedAt: selectedKindQuery.dataUpdatedAt,
    }
  }, [selectedKind, selectedKindQueryBlocked, waitingForGuardCount, selectedKindQuery.data?.items, selectedKindQuery.data?.sveltosClassifications, selectedKindQuery.data?.coverage, selectedKindQuery.isLoading, selectedKindQuery.error, refetchSelectedKind, selectedKindQuery.dataUpdatedAt, selectedKindReadLive, refetchCertExpiry])

  // An empty filtered list reads as "there are none" unless it says what the
  // filter hides. Under --namespace-scope the cache holds no other namespace,
  // so there is nothing to count. The All-namespaces counts are the query the
  // sidebar runs at All, and it runs only while a filtered list is empty.
  const selectedKindRows = selectedKindQueryResult && !selectedKindQueryResult.isLoading && !largeListGuard ? selectedKindQueryResult.data?.length : undefined
  const selectedKindNamespaced = namespacedKind(apiResources, selectedKind)
  const wantsEmptyHint = namespaces.length > 0 && selectedKindRows === 0 && selectedKindNamespaced &&
    namespaceScope?.cacheScoped === false && !listSyncPending(selectedKindQueryResult?.coverage) && selectedKindListsAsTable
  const { data: allNamespaceCounts } = useResourceCounts([], { enabled: wantsEmptyHint })
  const emptyHint = useMemo(() => {
    if (!wantsEmptyHint || !selectedCountKey) return null
    const total = hasResourceCount(allNamespaceCounts?.counts, selectedCountKey) ? allNamespaceCounts?.counts[selectedCountKey] : undefined
    return emptyNamespaceHint(total, allNamespaceCounts?.coverage?.[selectedCountKey])
  }, [wantsEmptyHint, selectedCountKey, allNamespaceCounts])

  // Metrics
  const { data: topPodMetrics } = useTopPodMetrics({ enabled: topPodMetricsEnabled, namespaces })
  const topNodesRead = useTopNodeMetrics({ enabled: topNodeMetricsEnabled, podSums: viewingNodes })
  // Nothing refreshes the figures of a read that stopped: an older Radar once a
  // namespace is picked, or a Radar that lost the feature.
  const topNodes = topNodeMetricsEnabled ? topNodesRead : undefined
  const topNodesFailure = topNodes?.data
    ? topNodes.data.refused
    : topNodes?.isError && !isStillLoadingError(topNodes.error) ? topNodes.error.message : undefined
  const nodeMetricsFailure = topNodesFailure
    ? `Radar could not load node metrics: ${topNodesFailure}`
    : topNodes?.isRefetchError
      ? `Last refresh failed. Figures last loaded at ${formatBoundaryTime(topNodes.dataUpdatedAt)}.`
      : undefined

  // An ExternalSecret names a store; only the store says which backend it reads
  // from. Two list calls per page beat one lookup per row, and the column shows
  // nothing rather than guessing when a store is unreadable or absent.
  const viewingExternalSecrets = selectedKind?.name === 'externalsecrets'
  const { data: secretStores, isPending: secretStoresPending } = useResources<any>('secretstores', undefined, undefined, { enabled: viewingExternalSecrets })
  const { data: clusterSecretStores, isPending: clusterSecretStoresPending } = useResources<any>('clustersecretstores', undefined, undefined, { enabled: viewingExternalSecrets })
  const storeProviders = useMemo(() => {
    // Undefined until both lists have settled. An empty map would be
    // indistinguishable from "every store is unreadable", and the column says
    // that out loud.
    if (!viewingExternalSecrets || secretStoresPending || clusterSecretStoresPending) return undefined
    const map: Record<string, string> = {}
    for (const store of secretStores ?? []) {
      const ns = store?.metadata?.namespace
      const name = store?.metadata?.name
      if (ns && name) map[`${ns}/${name}`] = getSecretStoreProviderType(store)
    }
    for (const store of clusterSecretStores ?? []) {
      const name = store?.metadata?.name
      if (name) map[name] = getSecretStoreProviderType(store)
    }
    return map
  }, [viewingExternalSecrets, secretStoresPending, clusterSecretStoresPending, secretStores, clusterSecretStores])

  // Pinned kinds
  const { pinned, togglePin, isPinned } = usePinnedKinds()

  // Dock actions
  const openLogs = useOpenLogs()
  const openWorkloadLogs = useOpenWorkloadLogs()
  const { support: replicaSetLogSupport } = useRadarFeature('replicaSetLogs')

  // Bulk delete
  const bulkDeleteMutation = useBulkDeleteResources()
  const bulkRestartMutation = useBulkRestartWorkloads()
  const restartPodsMutation = useBulkRestartPods()
  const rerunJobsMutation = useBulkRerunJobs()
  const { support: jobRerunSupport } = useRadarFeature('jobRerun')
  const { support: exactDeleteSupport } = useRadarFeature('resourceDeletePreconditions')
  // Restarting a Pod is a delete, so the API server refuses it the same way. An older
  // Radar ignores the uid and could delete a replacement with the same name.
  const bulkRestart = selectedKind?.name === 'pods' && !selectedKind.group
    ? exactDeleteSupport === 'supported' ? restartPodsMutation : null
    : canRerunJobs(selectedKind, workloadWrites, jobRerunSupport === 'supported')
      ? rerunJobsMutation
      : canBulkRestartSelectedKind ? bulkRestartMutation : null
  const bulkScaleMutation = useBulkScaleWorkloads()
  const resourceActionAdapter = useResourceActionAdapter()

  // Navigation adapter. k8s-ui constructs paths from `basePath` (which
  // includes the router basename so they line up with window.location.pathname
  // for path-equality checks) and from `window.location.pathname` directly.
  // React Router's navigate() applies the basename itself, so handing it a
  // path that already contains the basename double-prefixes it
  // (e.g. /c/abc/c/abc/resources/pods). Under that URL, getViewFromPath()
  // sees 'c' as the first segment and falls through to 'home' — which
  // manifests as "click a resource → bounced to the home dashboard" in
  // any host that mounts RadarApp under a non-empty basename (Radar Cloud).
  // Strip the basename here so react-router can re-apply it cleanly.
  const handleNavigate = useMemo(() => {
    return (path: string, options?: { replace?: boolean }) => {
      navigate(stripBasename(path), { replace: options?.replace })
    }
  }, [navigate])

  // Create resource dialog
  const [createDialogOpen, setCreateDialogOpen] = useState(false)
  const [createDialogYaml, setCreateDialogYaml] = useState('')
  const [createDialogTitle, setCreateDialogTitle] = useState<string | undefined>()

  const handleCreateResource = useCallback((kind: SelectedKindInfo, namespace?: string) => {
    if (kind?.kind) {
      const starter = starterFor(kind, apiResources, { viewed: namespaces, namespace })
      setCreateDialogYaml(starter.yaml)
      setCreateDialogTitle(`Create ${starter.kind}`)
    } else {
      setCreateDialogYaml('')
      setCreateDialogTitle(undefined)
    }
    setCreateDialogOpen(true)
  }, [apiResources, namespaces])

  const renderKindView = useCallback(
    (kind: SelectedKindInfo) => renderResourceKindList(kind, hostFeatures, capabilitiesPending, {
      namespaces,
      inspected: selectedResource ?? null,
      onInspect: (resource) => onResourceClick?.(resource),
      onClearNamespaces: onClearNamespaces ?? (() => {}),
      onCreate: handleCreateResource,
    }),
    [hostFeatures, capabilitiesPending, namespaces, selectedResource, onResourceClick, onClearNamespaces, handleCreateResource],
  )

  return (
    <>
    <BaseResourcesView
      key={connection.context || 'default'}
      namespaces={namespaces}
      selectedResource={selectedResource}
      onResourceClick={onResourceClick}
      onResourceClickYaml={onResourceClickYaml}
      onKindChange={onKindChange}
      onClearNamespaces={onClearNamespaces}
      rememberedKindSearch={rememberedKindSearch}
      onKindFiltersChange={onKindFiltersChange}
      onApplyNamespacesToAllSections={onApplyNamespacesToAllSections}
      emptyScopeHint={emptyHint && selectedKindCanonical
        ? <EmptyNamespaceHint hint={emptyHint} namespaces={namespaces} kind={selectedKindCanonical} onShowAll={namespaceScope?.canClearNamespace ? onClearNamespaces : undefined} />
        : undefined}
      secretCollection={capabilities?.secretCollection}
      secretLiveRead={secretLiveRead}
      // Injected data
      apiResources={apiResources}
      // Lightweight counts for sidebar (replaces 233 parallel queries)
      resourceCounts={countsData?.counts ?? EMPTY_RESOURCE_COUNTS}
      resourceCoverage={countsData?.coverage}
      resourceForbidden={countsData?.forbidden}
      resourceReasons={countsData?.reasons}
      resourceUnavailable={countsData?.unavailable}
      selectedKindQuery={selectedKindQueryResult}
      printerTable={selectedKindQueryBlocked ? null : selectedKindQuery.data?.printerTable ?? null}
      connectionState={connection.state === 'connecting' && connection.syncStatus ? 'syncing' : connection.state}
      largeListGuard={selectedKind && isListTooLargeError(selectedKindQuery.error)
        ? { kind: selectedKind.name, reason: 'too-many', count: typeof selectedKindQuery.error.data?.count === 'number' ? selectedKindQuery.error.data.count : undefined, limit: selectedKindRowLimit, namespaces }
        : largeListGuard}
      onSelectedKindChange={setSelectedKind}
      sidebarCategoryWorkspaces={sidebarCategoryWorkspaces}
      topPodMetrics={topPodMetrics}
      topNodeMetrics={topNodes?.data?.nodes}
      nodePodSumCoverage={topNodes?.data?.sumCoverage}
      nodeMetricsFailure={nodeMetricsFailure}
      nodeLimits={nodeLimits}
      certExpiry={certExpiry}
      storeProviders={storeProviders}
      kargoFreightAliases={viewingKargoFreightLists ? kargoAliases?.aliases : undefined}
      certExpiryError={certExpiryError}
      operationalIssues={operationalIssues}
      operationalIssuesIncomplete={Boolean(issuesData && (issuesData.total_matched ?? issuesData.total ?? issuesData.issues.length) > issuesData.issues.length)}
      auditBadges={auditBadges}
      // Pinned kinds
      pinned={pinned}
      togglePin={togglePin}
      isPinned={(kind: string, group?: string) => isPinned(kind, group ?? '')}
      // Navigation. basePath is basename-relative. React Router's useLocation
      // strips the basename from `location.pathname`, so reading the current
      // kind compares basename-relative paths on both sides. URL writes go
      // through `handleNavigate`, which strips any leading basename before
      // handing off to react-router (which re-applies it). Embedding hosts
      // (e.g. Radar Cloud at /c/{cluster}/resources) work without ResourcesView
      // needing to know the basename.
      basePath="/resources"
      locationSearch={location.search}
      locationPathname={location.pathname}
      onNavigate={handleNavigate}
      // Dock actions
      onOpenLogs={openLogs}
      onOpenWorkloadLogs={openWorkloadLogs}
      replicaSetLogs={replicaSetLogSupport === 'supported'}
      // Create resource
      onCreateResource={handleCreateResource}
      renderKindView={renderKindView}
      // Bulk operations
      // A Velero backup is deleted one at a time, through Velero (Delete backup in its drawer).
      onBulkDelete={isVeleroBackupKind(selectedKind?.name, selectedKind?.group) ? undefined : (items, options) => bulkDeleteMutation.mutate({ items, force: options?.force }, { onSuccess: results => { if (!results.some(({ result }) => result.outcomeUnknown)) options?.onSuccess?.() } })}
      isBulkDeleting={bulkDeleteMutation.isPending}
      onBulkRestart={bulkRestart ? (items, options) => bulkRestart.mutate({ items }, { onSuccess: result => options?.onSuccess?.('failedItems' in result ? result.failedItems : []) }) : undefined}
      isBulkRestarting={bulkRestart?.isPending ?? false}
      onBulkScale={canBulkScaleSelectedKind ? (items, replicas, options) => bulkScaleMutation.mutate({ items, replicas }, { onSuccess: options?.onSuccess }) : undefined}
      isBulkScaling={canBulkScaleSelectedKind && bulkScaleMutation.isPending}
      resourceActionAdapter={resourceActionAdapter}
    />
    <CreateResourceDialog
      open={createDialogOpen}
      onClose={() => setCreateDialogOpen(false)}
      initialYaml={createDialogYaml}
      title={createDialogTitle}
      initialMode={createDialogTitle ? 'create' : 'apply'}
      rejectPlaceholders
      onCreated={(result) => {
        const group = apiVersionToGroup(result.apiVersion)
        onResourceClick?.({ kind: kindToPluralWithGroup(result.kind, group), namespace: result.namespace, name: result.name, group })
      }}
    />
    </>
  )
}
