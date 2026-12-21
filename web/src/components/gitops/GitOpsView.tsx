import { hasCoverageGap } from '@skyhook-io/k8s-ui/utils/resource-coverage'
import { sveltosPauseOutcomeMessage, type ResourceCoverage } from '@skyhook-io/k8s-ui'
import { useEffect, useLayoutEffect, useMemo, useRef, useState } from 'react'
import { useLocation, useSearchParams } from 'react-router-dom'
import { useWorkspaceNavigate } from '../workspace/useWorkspaceNavigate'
import { useQuery } from '@tanstack/react-query'
import yaml from 'yaml'
import { AlertBanner } from '@skyhook-io/k8s-ui/components/ui/drawer-components'
import { previousSettingsNote, usePreviousIntegrationSettings } from '../../hooks/usePreviousIntegrationSettings'
import {
  GitOpsActivityInsightView,
  GitOpsChangesView,
  GitOpsDetailLayout,
  GitOpsGraphFilterRail,
  GitOpsTableView as SharedGitOpsTableView,
  FreshnessControl,
  GitOpsTreeGraph,
  RollbackDialog,
  SyncOptionsDialog,
  argoApplicationSyncOptions,
  argoComparedRevisionCurrent,
  isArgoMultiSource,
  buildFluxSourceUrlMap,
  buildTreeFacets,
  describeGitOpsTerminating,
  formatGitOpsDestination,
  formatGitOpsSourceUrl,
  getGitOpsResourceStatus,
  getGitOpsTool,
  gitOpsDetailGroup,
  hasHealthSettingsHint,
  isDestinationRef,
  isArgoAutoSyncEnabled,
  isArgoAutoSyncSwitchedOff,
  argoAutoSyncController,
  argoResumeSettings,
  isArgoOperationInProgress,
  isArgoSuspendedByRadar,
  gitOpsInsightChangeKey,
  kindToPluralWithGroup,
  normalizeArgoApplication,
  normalizeArgoApplicationSet,
  normalizeFluxHelmRelease,
  normalizeFluxKustomization,
  sveltosOverviewToGitOpsRow,
  isSveltosDetailRouteTarget,
  isSveltosProfileKind,
  sveltosClusterKey,
  SVELTOS_CONFIG_GROUP,
  SVELTOS_CLUSTER_GROUP,
  SVELTOS_CAPI_GROUP,
  SveltosClusterFilterFacets,
  SveltosClusterTable,
  SveltosHostLinkElement,
  buildSveltosClusterSummaryTiles,
  parseArgoRollbackID,
  radarUpgradeNoteText,
  RadarUpgradeNote,
  toggleSet,
  type APIResource,
  type ArgoActionHandlers,
  type FluxActionHandlers,
  type GitOpsDetailMetadata,
  type GitOpsDetailTab,
  type GitOpsResourceTree,
  type GitOpsInsightRef,
  type GitOpsRow,
  type GitOpsRowAction,
  type GitOpsTreeFilters,
  type GitOpsTreeNode,
  type GitOpsTreeRef,
  type GitOpsTreePreset,
  type SelectedResource,
} from '@skyhook-io/k8s-ui'
import type { SveltosProfileSummary } from '@skyhook-io/k8s-ui/types/sveltos'
import { GitOpsActionError } from '../../api/httpErrors'
import { GitOpsPermissionRowActions } from './GitOpsPermissionRowActions'
import { useToast } from '../ui/Toast'
import { useContextSwitchFlow } from '../useContextSwitchFlow'
import { FluxOperatorCard } from './FluxOperatorCard'
import { SveltosClusterDetail } from './SveltosClusterDetail'
import { SveltosProfileDetail } from './SveltosProfileDetail'
import {
  SveltosProfilePauseDialog,
  type ReviewedSveltosProfile,
} from './SveltosProfilePause'
import { gitOpsDetailPath, useGitOpsDetailNav } from './gitops-navigation'
import { useDestinationCluster } from './useDestinationCluster'
import { destinationToast } from './destination-toast'

import {
  ApiError,
  fetchJSON,
  fetchResourceList as fetchCoveredResourceList,
  buildArgoResourceSyncVars,
  useApplyResource,
  useArgoRefresh,
  useArgoResourceValidation,
  useArgoResume,
  useArgoRollback,
  useArgoSuspend,
  useArgoSync,
  useGitOpsActionCapabilities,
  useArgoTerminate,
  useFluxReconcile,
  useFluxResume,
  useFluxSuspend,
  useFluxSyncWithSource,
  useGitOpsInsights,
  useGitOpsTree,
  useRadarFeature,
  useResource,
} from '../../api/client'
import { useAPIResources, GITOPS_KINDS } from '../../api/apiResources'
import { useSveltosOverview } from '../../api/sveltos'
import { getApiBase } from '../../api/config'
import { connectionHeaderValue } from '../../api/connectionBinding'
import { combinedListStatus, narrowedByUserAccess } from '../../api/resourceLists'
import { useConnection } from '../../context/ConnectionContext'
import { useRegisterShortcut } from '../../hooks/useKeyboardShortcuts'
import { CodeViewer } from '../ui/CodeViewer'
import { ArgoResourceDiffLoader } from './ArgoResourceDiffLoader'
import { RevisionMetaChip } from './RevisionMetaChip'
import { RemoteDestinationCloudHint } from './RemoteDestinationCloudHint'

const GITOPS_HEALTH_DOCS_URL = 'https://radarhq.io/docs/features/gitops#per-resource-health'
import type { GitOpsHistoryItem } from '@skyhook-io/k8s-ui'
import { RolloutPromoteHost } from '../rollouts/RolloutPromoteHost'


type ArgoSyncDialogTarget =
  | { scope: 'application' }
  | { scope: 'resource'; resource: GitOpsInsightRef }

function useActiveSyncDialog<T>(dialog: T | null) {
  const active = useRef<T | null>(null)
  useLayoutEffect(() => {
    active.current = dialog
    return () => { active.current = null }
  }, [dialog])
  return active
}

const KIND_BY_NAME = new Map(GITOPS_KINDS.map((k) => [k.name, k]))

// Fallback poll for the rows; SSE changes to row kinds refetch them within 15s (App.tsx slow tier).
const GITOPS_ROWS_REFRESH_INTERVAL_MS = 120_000

interface ResourceCountsResponse {
  counts: Record<string, number>
  coverage?: Record<string, ResourceCoverage>
  forbidden?: string[]
  unavailable?: string[]
}

interface GitOpsViewProps {
  namespaces: string[]
  onOpenResource: (resource: SelectedResource) => void
  onClearNamespaces?: () => void
  // Opens the global Settings dialog — backs the "Connect Argo CD" hint on the
  // Changes tab of an Argo Application detail page.
  onOpenSettings?: () => void
}

export function GitOpsView({ namespaces, onOpenResource, onClearNamespaces, onOpenSettings }: GitOpsViewProps) {
  const location = useLocation()
  if (location.pathname.startsWith('/gitops/detail/')) {
    const [, , kind, ns, rawName] = location.pathname.split('/').filter(Boolean)
    const params = new URLSearchParams(location.search)
    const group = params.get('apiGroup')
    const clusterKind = kind === 'sveltosclusters' && group === SVELTOS_CLUSTER_GROUP ? 'SveltosCluster'
      : kind === 'clusters' && group === SVELTOS_CAPI_GROUP ? 'Cluster' : undefined
    if (clusterKind && ns && ns !== '_' && rawName) {
      const target = {
        group: clusterKind === 'Cluster' ? SVELTOS_CAPI_GROUP : SVELTOS_CLUSTER_GROUP,
        kind: clusterKind,
        namespace: decodePathPart(ns),
        name: decodePathPart(rawName),
      }
      return <SveltosClusterDetail key={sveltosClusterKey(target)} target={target} onOpenResource={onOpenResource} />
    }
    if (kind && isSveltosProfileKind(kind, group ?? undefined)) {
      const namespace = ns === '_' ? '' : decodePathPart(ns ?? '')
      const name = decodePathPart(rawName ?? '')
      return <SveltosProfileDetail key={location.pathname} kind={kind} namespace={namespace} name={name} namespaces={namespaces} onOpenResource={onOpenResource} />
    }
    return <GitOpsDetailView namespaces={namespaces} onOpenResource={onOpenResource} onOpenSettings={onOpenSettings} />
  }
  return <GitOpsTableView namespaces={namespaces} onClearNamespaces={onClearNamespaces} />
}

function GitOpsTableView({ namespaces, onClearNamespaces }: { namespaces: string[]; onClearNamespaces?: () => void }) {
  const navigate = useWorkspaceNavigate()
  const [searchParams, setSearchParams] = useSearchParams()
  const { detailLink, navigateToDetail } = useGitOpsDetailNav()
  const mode = searchParams.get('view') === 'clusters' ? 'clusters' : 'applications'
  const { connection } = useConnection()
  const namespacesParam = namespaces.join(',')
  const { data: apiResources, isLoading: apiResourcesLoading } = useAPIResources()
  const fluxReportsServed = !!apiResources?.some((r) => r.name === 'fluxreports' && r.group === 'fluxcd.controlplane.io')

  const argoSync = useArgoSync()
  const argoRefresh = useArgoRefresh()
  const argoTerminate = useArgoTerminate()
  const argoSuspend = useArgoSuspend()
  const argoResume = useArgoResume()
  const fluxReconcile = useFluxReconcile()
  const fluxSyncWithSource = useFluxSyncWithSource()
  const fluxSuspend = useFluxSuspend()
  const fluxResume = useFluxResume()
  const { upgrade: argoResumeUpgrade, blockedReason: argoResumeBlockedReason } = useRadarFeature('argoAutoSyncEnable')
  const { support: argoInheritanceSupport } = useRadarFeature('argoSyncInheritance')

  const clusterKey = JSON.stringify([getApiBase(), connection.context])
  const [syncSelection, setSyncSelection] = useState<{ rowId: string; clusterKey: string } | null>(null)
  if (syncSelection && syncSelection.clusterKey !== clusterKey) setSyncSelection(null)
  const syncDialogRowId = syncSelection?.clusterKey === clusterKey ? syncSelection.rowId : null
  const [sveltosPauseSelection, setSveltosPauseSelection] = useState<{ reviewed: ReviewedSveltosProfile; clusterKey: string } | null>(null)
  if (sveltosPauseSelection && sveltosPauseSelection.clusterKey !== clusterKey) setSveltosPauseSelection(null)
  const activeSveltosPause = sveltosPauseSelection?.clusterKey === clusterKey ? sveltosPauseSelection.reviewed : null
  const [pendingActions, setPendingActions] = useState<Map<string, Set<GitOpsRowAction>>>(new Map())

  // Mark an action as in-flight (or done) for a given row. Cloning the
  // outer Map + inner Set keeps the state immutable so React rerenders
  // and the per-item spinner flips at the right moment.
  function markAction(rowId: string, action: GitOpsRowAction, on: boolean) {
    setPendingActions((prev) => {
      const next = new Map(prev)
      const current = new Set(next.get(rowId) ?? [])
      if (on) current.add(action)
      else current.delete(action)
      if (current.size === 0) next.delete(rowId)
      else next.set(rowId, current)
      return next
    })
  }


  const hasArgoFluxRowResource = useMemo(() => (
    hasAPIResource(apiResources, 'applications', 'argoproj.io') ||
    hasAPIResource(apiResources, 'applicationsets', 'argoproj.io') ||
    hasAPIResource(apiResources, 'kustomizations', 'kustomize.toolkit.fluxcd.io') ||
    hasAPIResource(apiResources, 'helmreleases', 'helm.toolkit.fluxcd.io')
  ), [apiResources])
  const hasSveltosClusterProfiles = useMemo(
    () => hasAPIResource(apiResources, 'clusterprofiles', SVELTOS_CONFIG_GROUP),
    [apiResources],
  )
  const hasSveltosNamespacedProfiles = useMemo(
    () => hasAPIResource(apiResources, 'profiles', SVELTOS_CONFIG_GROUP),
    [apiResources],
  )
  const hasSveltosRegistrations = useMemo(
    () => hasAPIResource(apiResources, 'sveltosclusters', SVELTOS_CLUSTER_GROUP),
    [apiResources],
  )
  const hasSveltosProfiles = hasSveltosClusterProfiles || hasSveltosNamespacedProfiles
  const hasSveltosInventory = hasSveltosProfiles || hasSveltosRegistrations

  // Counts come from radar's /api/resource-counts. The extracted
  // GitOpsTableView reads only the GitOps keys for mode tabs + empty-state
  // checks.
  const countsQuery = useQuery({
    queryKey: ['gitops-resource-counts', namespacesParam],
    queryFn: async () => {
      const params = new URLSearchParams()
      if (namespaces.length > 0) params.set('namespaces', namespacesParam)
      return fetchJSON<ResourceCountsResponse>(`/resource-counts?${params}`)
    },
    staleTime: 10_000,
    refetchInterval: 60_000,
  })

  // Row-producing fetch for Argo CD and Flux: Applications + Kustomizations +
  // HelmReleases, plus the Flux source CRs (GitRepository / HelmRepository /
  // OCIRepository / Bucket) for sourceRef→URL resolution. Sveltos profiles come
  // from a single server-derived /api/sveltos/overview request below.
  const rowsQuery = useQuery({
    queryKey: ['gitops-rows-main', namespaces, apiResources?.length ?? 0],
    queryFn: async () => {
      const coverageByKind: Record<string, ResourceCoverage> = {}
      const failures: unknown[] = []
      const fetchResourceList = async <T = any,>(kind: string, group: string, namespacesParam: string): Promise<T[]> => {
        try {
          // Summary drops status.resources / status.inventory, which the rows
          // never read and which dominate the payload on large fleets.
          const result = await fetchCoveredResourceList<T>(kind, { group, namespaces: namespacesParam ? namespacesParam.split(',') : [], summary: true })
          coverageByKind[`${group}/${kind}`] = result.coverage
          return result.items
        } catch (error) {
          if (error instanceof ApiError && error.status === 401) throw error
          failures.push(error)
          return []
        }
      }
      const hasApplications = hasAPIResource(apiResources, 'applications', 'argoproj.io')
      const hasApplicationSets = hasAPIResource(apiResources, 'applicationsets', 'argoproj.io')
      const hasKustomizations = hasAPIResource(apiResources, 'kustomizations', 'kustomize.toolkit.fluxcd.io')
      const hasHelmReleases = hasAPIResource(apiResources, 'helmreleases', 'helm.toolkit.fluxcd.io')
      const hasFluxSources = hasKustomizations || hasHelmReleases
      const hasGitRepos = hasFluxSources && hasAPIResource(apiResources, 'gitrepositories', 'source.toolkit.fluxcd.io')
      const hasHelmRepos = hasFluxSources && hasAPIResource(apiResources, 'helmrepositories', 'source.toolkit.fluxcd.io')
      const hasOCIRepos = hasFluxSources && hasAPIResource(apiResources, 'ocirepositories', 'source.toolkit.fluxcd.io')
      const hasBuckets = hasFluxSources && hasAPIResource(apiResources, 'buckets', 'source.toolkit.fluxcd.io')
      const [applications, applicationSets, kustomizations, helmReleases, gitRepos, helmRepos, ociRepos, buckets] = await Promise.all([
        hasApplications ? fetchResourceList('applications', 'argoproj.io', namespacesParam) : Promise.resolve([]),
        hasApplicationSets ? fetchResourceList('applicationsets', 'argoproj.io', namespacesParam) : Promise.resolve([]),
        hasKustomizations ? fetchResourceList('kustomizations', 'kustomize.toolkit.fluxcd.io', namespacesParam) : Promise.resolve([]),
        hasHelmReleases ? fetchResourceList('helmreleases', 'helm.toolkit.fluxcd.io', namespacesParam) : Promise.resolve([]),
        hasGitRepos ? fetchResourceList('gitrepositories', 'source.toolkit.fluxcd.io', '') : Promise.resolve([]),
        hasHelmRepos ? fetchResourceList('helmrepositories', 'source.toolkit.fluxcd.io', '') : Promise.resolve([]),
        hasOCIRepos ? fetchResourceList('ocirepositories', 'source.toolkit.fluxcd.io', '') : Promise.resolve([]),
        hasBuckets ? fetchResourceList('buckets', 'source.toolkit.fluxcd.io', '') : Promise.resolve([]),
      ])
      const coverage = Object.values(coverageByKind)
      if (coverage.length === 0 && failures.length > 0) throw failures[0]
      const fluxSourceUrls = buildFluxSourceUrlMap([...gitRepos, ...helmRepos, ...ociRepos, ...buckets])
      // Discovery that finds no row kind is itself a complete answer: nothing
      // was fetched because there is nothing to fetch.
      const coverageStatus = combinedListStatus(coverage, failures.length > 0, apiResources != null && !hasArgoFluxRowResource)
      return {
        coverageStatus,
        // With namespaces picked, the user's pick narrowed the rows, not their access.
        userAccess: coverageStatus === 'complete' && namespaces.length === 0 && narrowedByUserAccess(coverage),
        rows: [
          ...applications.map((r) => normalizeArgoApplication(r)),
          ...applicationSets.map((r) => normalizeArgoApplicationSet(r)),
          ...kustomizations.map((r) => normalizeFluxKustomization(r, fluxSourceUrls)),
          ...helmReleases.map((r) => normalizeFluxHelmRelease(r, fluxSourceUrls)),
        ],
      }
    },
    enabled: !apiResourcesLoading,
    staleTime: 30_000,
    refetchInterval: GITOPS_ROWS_REFRESH_INTERVAL_MS,
  })

  const sveltosProfiles = useSveltosOverview(namespaces, {
    include: 'profiles',
    enabled: !apiResourcesLoading && hasSveltosProfiles && mode === 'applications',
    refetchInterval: GITOPS_ROWS_REFRESH_INTERVAL_MS,
  })
  const sveltosRegistrations = useSveltosOverview(namespaces, {
    include: 'registrations',
    enabled: !apiResourcesLoading && hasSveltosInventory && mode === 'clusters',
    refetchInterval: GITOPS_ROWS_REFRESH_INTERVAL_MS,
  })
  const sveltosSupport = sveltosProfiles.support
  const sveltosUpgrade = sveltosProfiles.upgrade
  const sveltosOverviewUpgrade = sveltosUpgrade ?? sveltosRegistrations.upgrade
  const sveltosUnsupported = hasSveltosInventory && (
    sveltosProfiles.support === 'unsupported' ||
    sveltosRegistrations.support === 'unsupported'
  )
  const sveltosActive = hasSveltosInventory && !sveltosUnsupported
  const hasActiveGitOpsRowResource = hasArgoFluxRowResource || (hasSveltosProfiles && !sveltosUnsupported)
  const argoFluxRowsUpdatedAt = hasArgoFluxRowResource ? rowsQuery.dataUpdatedAt : 0
  const profileRowsUpdatedAt = sveltosActive && hasSveltosProfiles ? sveltosProfiles.dataUpdatedAt : 0
  const sveltosRows = useMemo(
    () => (sveltosActive && hasSveltosProfiles ? (sveltosProfiles.data?.profiles?.items ?? []).map(sveltosOverviewToGitOpsRow) : []),
    [sveltosActive, hasSveltosProfiles, sveltosProfiles.data?.profiles],
  )
  const currentPauseProfile = activeSveltosPause
    ? sveltosProfiles.data?.profiles?.items.find(profile =>
        profile.kind === activeSveltosPause.profile.kind &&
        profile.namespace === activeSveltosPause.profile.namespace &&
        profile.name === activeSveltosPause.profile.name,
      )
    : undefined
  const sveltosClusterRows = useMemo(
    () => (sveltosActive ? (sveltosRegistrations.data?.registrations?.items ?? []) : []),
    [sveltosActive, sveltosRegistrations.data?.registrations],
  )
  const clusterCoverage = useMemo(() => {
    if (!sveltosActive) return undefined
    if (sveltosRegistrations.isError || !sveltosRegistrations.data) {
      return { inventory: 'unknown' as ResourceCoverage['status'], deliveryIncomplete: sveltosRegistrations.isError }
    }
    const cov = sveltosRegistrations.data.coverage ?? {}
    const inventoryList = (['clusterprofiles', 'profiles', 'sveltosclusters', 'clusters'] as const)
      .flatMap(key => (cov[key] ? [cov[key]] : []))
    const inventoryHasGap = inventoryList.some(hasCoverageGap)
    const inventory: ResourceCoverage['status'] =
      inventoryHasGap ||
      Boolean(sveltosRegistrations.data.registrationsPartial) ||
      ((sveltosRegistrations.data.registrations?.items.length ?? 0) < (sveltosRegistrations.data.registrations?.total ?? 0)) ||
      sveltosRegistrations.hasNextPage
        ? 'partial'
        : combinedListStatus(inventoryList, false, false)
    const deliveryIncomplete = hasCoverageGap(cov.clustersummaries)
    return { inventory, deliveryIncomplete }
  }, [sveltosActive, sveltosRegistrations.data, sveltosRegistrations.hasNextPage, sveltosRegistrations.isError])
  const clustersLoading = apiResourcesLoading || (sveltosActive && mode === 'clusters' && sveltosRegistrations.isLoading)
  const combinedRows = useMemo(
    () => [...(rowsQuery.data?.rows ?? []), ...sveltosRows],
    [rowsQuery.data?.rows, sveltosRows],
  )
  const baseCoveragePartial = rowsQuery.data?.coverageStatus === 'partial'
  const sveltosProfilesActive = sveltosActive && hasSveltosProfiles
  const sveltosCoveragePartial = sveltosProfilesActive && (Boolean(sveltosProfiles.data?.partial) || sveltosProfiles.isError)
  const sveltosProfilesTruncated = sveltosProfilesActive && Boolean(
    sveltosProfiles.hasNextPage || (sveltosProfiles.data?.profiles?.items.length ?? 0) < (sveltosProfiles.data?.profiles?.total ?? 0),
  )
  const combinedCoverageStatus: 'complete' | 'partial' | 'unknown' = useMemo(() => {
    const baseStatus = rowsQuery.data?.coverageStatus ?? 'unknown'
    if (sveltosUnsupported) return 'partial'
    if (!sveltosProfilesActive) return baseStatus
    if (sveltosCoveragePartial || sveltosProfilesTruncated) return 'partial'
    if (baseStatus === 'partial') return 'partial'
    if (baseStatus === 'complete' && sveltosProfiles.data) return 'complete'
    return 'unknown'
  }, [rowsQuery.data?.coverageStatus, sveltosUnsupported, sveltosProfilesActive, sveltosCoveragePartial, sveltosProfilesTruncated, sveltosProfiles.data])
  const combinedError = rowsQuery.error ?? (!hasArgoFluxRowResource && sveltosProfilesActive ? sveltosProfiles.error : null)
  const refetchSveltosProfiles = sveltosProfiles.refetch
  const partialCoverageMessage = useMemo(() => {
    if (combinedCoverageStatus !== 'partial') return undefined
    if (!combinedError && sveltosProfilesActive && sveltosProfiles.error) {
      return (
        <>
          Could not load Sveltos profiles. {sveltosProfiles.error.message}{' '}
          <button type="button" className="font-medium text-accent-text hover:underline"
            onClick={() => void refetchSveltosProfiles()}>
            Retry
          </button>
        </>
      )
    }
    const returned = sveltosProfiles.data?.profiles?.items.length ?? 0
    const total = sveltosProfiles.data?.profiles?.total ?? returned
    const hasNamespaceGap = baseCoveragePartial || sveltosCoveragePartial
    if (sveltosUnsupported) {
      return hasNamespaceGap
        ? "Partial results. Sveltos profiles are unavailable on this Radar version, and Radar couldn't read every namespace for some GitOps resources or sources."
        : 'Partial results. Sveltos profiles are unavailable on this Radar version, so counts are lower bounds.'
    }
    if (sveltosProfilesTruncated) {
      const moreHint = sveltosProfiles.hasNextPage
        ? 'load more to see and search the rest'
        : 'the response size limit was reached'
      return hasNamespaceGap
        ? `Partial results. Showing ${returned} of ${total} Sveltos profiles (${moreHint}), and Radar couldn't read every namespace for some GitOps resources or sources.`
        : `Partial results. Showing ${returned} of ${total} Sveltos profiles (${moreHint}).`
    }
    return undefined
  }, [combinedCoverageStatus, sveltosUnsupported, sveltosProfilesTruncated, sveltosProfiles.hasNextPage, baseCoveragePartial, sveltosCoveragePartial, sveltosProfilesActive, combinedError, sveltosProfiles.data, sveltosProfiles.error, refetchSveltosProfiles])
  const combinedCountsUnavailable = useMemo(() => {
    const base = countsQuery.data?.unavailable ?? []
    if (!sveltosUnsupported) return countsQuery.data?.unavailable
    const extra: string[] = []
    if (hasSveltosClusterProfiles) extra.push(`${SVELTOS_CONFIG_GROUP}/ClusterProfile`)
    if (hasSveltosNamespacedProfiles) extra.push(`${SVELTOS_CONFIG_GROUP}/Profile`)
    return [...new Set([...base, ...extra])]
  }, [countsQuery.data?.unavailable, sveltosUnsupported, hasSveltosClusterProfiles, hasSveltosNamespacedProfiles])
  // Only the Argo CD and Flux read reports whether the caller's access narrowed it.
  const emptyInUserNamespaces = rowsQuery.data?.userAccess === true && !sveltosProfilesActive

  const syncDialogRow = combinedRows.find((row) => row.id === syncDialogRowId)
  const activeSyncDialog = useActiveSyncDialog(syncDialogRow ? syncSelection : null)
  const { disabledReasons: syncDialogDisabledReasons } = useGitOpsActionCapabilities(
    syncDialogRow?.kindName ?? '', syncDialogRow?.group, syncDialogRow?.namespace ?? '', syncDialogRow?.name ?? '', !!syncDialogRow,
  )
  useEffect(() => {
    if (syncDialogRowId && !syncDialogRow) setSyncSelection(null)
  }, [syncDialogRowId, syncDialogRow])

  // Row mutations invalidate granular keys (['resource', …], ['gitops-tree', …])
  // that don't match the table's aggregate gitops-rows-main / counts queries,
  // so refetch those explicitly — otherwise a row keeps showing the pre-action
  // state (e.g. "Suspend" after a successful suspend) until the 120s poll,
  // inviting a duplicate request. Radar serves reads from an informer cache that
  // lags the write by the watch-propagation delay, so refetch once now (covers
  // an already-current cache) and once shortly after to catch the propagated
  // update; refetch() forces a fetch regardless of staleTime. The toolbar's
  // manual refresh reuses refetchTable so rows + counts stay in sync.
  // Return the combined promise so the toolbar's refresh animation waits for the
  // real fetches to settle before showing its success checkmark.
  const refetchArgoFluxTable = () => Promise.all([
    rowsQuery.refetch(),
    countsQuery.refetch(),
  ])
  const refetchTable = () => Promise.all([
    rowsQuery.refetch(),
    countsQuery.refetch(),
    ...(sveltosActive
      ? mode === 'clusters'
        ? [sveltosRegistrations.refetch()]
        : hasSveltosProfiles
          ? [sveltosProfiles.refetch()]
          : []
      : []),
  ])
  const refetchTableAfterMutation = () => {
    refetchArgoFluxTable()
    window.setTimeout(refetchArgoFluxTable, 1200)
  }

  // Cold-cache catch-up: right after a cluster/namespace switch (or first open)
  // the GitOps CRD informers can still be warming, so the first list resolves
  // EMPTY even though apps exist — stranding the user on "No applications found"
  // until the 120s poll (which is why a manual Refresh "fixes" it). When the
  // fetch settles empty, briefly retry (bounded) to catch the cache as it syncs.
  // Reset the budget whenever the cluster (apiResources identity) or namespace
  // scope changes so each switch gets a fresh set of retries.
  const coldRetriesRef = useRef(0)
  // While we're still retrying a cold cache, the view shows a spinner (not the
  // false "No applications found") — so the user sees "loading", not "empty".
  const [coldRetrying, setColdRetrying] = useState(false)
  useEffect(() => { coldRetriesRef.current = 0; setColdRetrying(false) }, [apiResources, namespacesParam])
  useEffect(() => {
    if (!hasActiveGitOpsRowResource || combinedError) { setColdRetrying(false); return }
    if (apiResourcesLoading || rowsQuery.isFetching || (sveltosProfilesActive && mode === 'applications' && sveltosProfiles.isFetching)) return
    if (combinedRows.length > 0) { setColdRetrying(false); return }
    // Radar read every namespace this person can see, so empty is the answer.
    if (emptyInUserNamespaces) { setColdRetrying(false); return }
    if (coldRetriesRef.current >= 4) { setColdRetrying(false); return }
    setColdRetrying(true)
    const t = window.setTimeout(() => { coldRetriesRef.current += 1; refetchTable() }, 2000)
    return () => window.clearTimeout(t)
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }, [combinedRows.length, rowsQuery.isFetching, sveltosProfilesActive, mode, sveltosProfiles.isFetching, combinedError, apiResourcesLoading, hasActiveGitOpsRowResource, emptyInUserNamespaces])

  const handleRowAction = (row: GitOpsRow, action: GitOpsRowAction) => {
    if (row.tool === 'sveltos') {
      if ((action !== 'pause' && action !== 'resume') || sveltosSupport === 'unsupported') return
      const profile = row.raw as SveltosProfileSummary | undefined
      if (!profile?.uid) return
      const apiBase = getApiBase()
      setSveltosPauseSelection({
        clusterKey,
        reviewed: {
          profile,
          uid: profile.uid,
          apiBase,
          hasExplicitApiBase: false,
          connectionId: connectionHeaderValue(apiBase),
          pause: action === 'pause',
        },
      })
      return
    }
    const { kindName: kind, namespace, name, id } = row
    const settle = { onSuccess: refetchTableAfterMutation, onSettled: () => markAction(id, action, false) }
    markAction(id, action, true)
    switch (action) {
      case 'sync':
        // Argo Sync is the one action that confirms — same dialog the
        // detail page uses. The mutation fires from onConfirm; clear the
        // in-flight flag here since the dialog now owns the lifecycle.
        markAction(id, action, false)
        argoSync.reset()
        setSyncSelection({ rowId: id, clusterKey })
        return
      case 'refresh':
        argoRefresh.mutate({ namespace, name, hard: false }, settle)
        return
      case 'hard-refresh':
        argoRefresh.mutate({ namespace, name, hard: true }, settle)
        return
      case 'terminate':
        argoTerminate.mutate({ namespace, name }, settle)
        return
      case 'suspend':
        if (row.tool === 'argo') argoSuspend.mutate({ namespace, name }, settle)
        else fluxSuspend.mutate({ kind, namespace, name }, settle)
        return
      case 'resume':
        if (row.tool === 'argo' && isArgoAutoSyncSwitchedOff(row.raw) && (argoResumeUpgrade || argoResumeBlockedReason)) {
          markAction(id, action, false)
          return
        }
        if (row.tool === 'argo') argoResume.mutate({ namespace, name }, settle)
        else fluxResume.mutate({ kind, namespace, name }, settle)
        return
      case 'reconcile':
        fluxReconcile.mutate({ kind, namespace, name }, settle)
        return
      case 'sync-with-source':
        fluxSyncWithSource.mutate({ kind, namespace, name }, settle)
        return
    }
  }

  const showSveltosHealthNote = mode === 'applications' && sveltosRows.length > 0
  const headerSlot = (fluxReportsServed || sveltosUnsupported || sveltosProfiles.writeRefreshFailure || showSveltosHealthNote) ? (
    <>
      {sveltosProfiles.writeRefreshFailure && (
        <div className="px-4 pt-3">
          <AlertBanner
            variant="info"
            title={sveltosProfiles.writeRefreshFailure.outcomeMessage}
            message={
              <span className="inline-flex flex-wrap items-center gap-2">
                <span>Could not refresh profile details: {sveltosProfiles.writeRefreshFailure.errorMessage}</span>
                <button
                  type="button"
                  onClick={() => { void sveltosProfiles.refetch() }}
                  className="font-medium text-accent-text hover:underline"
                >
                  Reload
                </button>
              </span>
            }
          />
        </div>
      )}
      {sveltosUnsupported && (
        <div className="px-4 pt-3">
          <AlertBanner
            variant="info"
            title="Sveltos profiles need a newer Radar"
            message={sveltosOverviewUpgrade ? <RadarUpgradeNote requirement={sveltosOverviewUpgrade} /> : 'Upgrade Radar on this cluster to view Sveltos delivery profiles.'}
          />
        </div>
      )}
      {showSveltosHealthNote && (
        <p className="border-b border-theme-border px-4 py-2 text-xs text-theme-text-secondary">
          Sveltos rows show delivery. Workload health on managed clusters is available in Radar Hub.
        </p>
      )}
      {fluxReportsServed && <FluxOperatorCard available refetchInterval={GITOPS_ROWS_REFRESH_INTERVAL_MS} />}
    </>
  ) : undefined

  const profilesFooterSlot = sveltosProfilesActive && (
    sveltosProfiles.hasNextPage || sveltosProfiles.loadMoreError
  ) ? (
    <div className="flex flex-wrap items-center gap-3 border-t border-theme-border px-4 py-2.5 text-xs text-theme-text-secondary">
      {sveltosProfiles.hasNextPage && (
        <>
          <span>
            Showing {sveltosProfiles.data?.profiles?.items.length ?? 0}
            {sveltosProfiles.data?.profiles?.total != null ? ` of ${sveltosProfiles.data.profiles.total}` : ''} Sveltos profiles. Search and filters apply to loaded rows.
          </span>
          <button
            type="button"
            disabled={sveltosProfiles.isFetchingNextPage}
            onClick={() => void sveltosProfiles.fetchNextPage()}
            className="font-medium text-accent-text hover:underline disabled:opacity-60"
          >
            {sveltosProfiles.isFetchingNextPage ? 'Loading more…' : 'Load more'}
          </button>
        </>
      )}
      {sveltosProfiles.loadMoreError && (
        <>
          <span className="text-red-500">
            Could not load more Sveltos profiles: {sveltosProfiles.loadMoreError.message}
          </span>
          <button
            type="button"
            onClick={() => void sveltosProfiles.fetchNextPage()}
            className="font-medium text-accent-text hover:underline"
          >
            Retry
          </button>
        </>
      )}
    </div>
  ) : undefined

  const clusterQuery = searchParams.get('q') ?? ''
  const clusterState = searchParams.get('state') ?? undefined
  const updateClusterFilter = (nextQuery: string, nextState?: string) => {
    const params = new URLSearchParams(searchParams)
    if (nextQuery) params.set('q', nextQuery)
    else params.delete('q')
    if (nextState) params.set('state', nextState)
    else params.delete('state')
    setSearchParams(params, { replace: nextState === clusterState })
  }

  return (
    <>
      <SharedGitOpsTableView
        headerSlot={headerSlot}
        footerSlot={profilesFooterSlot}
        rows={combinedRows}
        mode={mode}
        onModeChange={next => {
          if (next === mode) return
          const params = new URLSearchParams(searchParams)
          if (next === 'clusters') params.set('view', 'clusters')
          else params.delete('view')
          setSearchParams(params)
        }}
        coverageStatus={combinedCoverageStatus}
        partialCoverageMessage={partialCoverageMessage}
        loading={apiResourcesLoading || countsQuery.isLoading || rowsQuery.isLoading || (sveltosProfilesActive && mode === 'applications' && sveltosProfiles.isLoading) || coldRetrying}
        error={combinedError}
        clusters={sveltosActive || (mode === 'clusters' && apiResourcesLoading && sveltosSupport !== 'unsupported') ? {
          loadedCount: sveltosClusterRows.length,
          total: sveltosRegistrations.data?.registrations?.total,
          coverageStatus: clusterCoverage?.inventory,
          loading: clustersLoading,
          summaryTiles: buildSveltosClusterSummaryTiles(sveltosClusterRows, {
            coverageStatus: clusterCoverage?.inventory,
            deliveryIncomplete: clusterCoverage?.deliveryIncomplete,
            activeState: clusterState,
            hasQuery: Boolean(clusterQuery),
            onSelectState: (nextState) => updateClusterFilter(clusterQuery, nextState),
            onClear: () => updateClusterFilter('', undefined),
          }),
          sidebarFilters: (
            <SveltosClusterFilterFacets
              rows={sveltosClusterRows}
              coverageStatus={clusterCoverage?.inventory}
              deliveryIncomplete={clusterCoverage?.deliveryIncomplete}
              activeState={clusterState}
              onSelectState={(nextState) => updateClusterFilter(clusterQuery, nextState)}
            />
          ),
          activeFilterCount: clusterState ? 1 : 0,
          onClearFilters: () => updateClusterFilter('', undefined),
          render: (searchInputRef) => sveltosRegistrations.error && !sveltosRegistrations.data ? (
            <div className="p-4">
              <AlertBanner
                variant="error"
                title="Could not load Sveltos cluster registrations"
                message={sveltosRegistrations.error.message}
                action={
                  <button type="button" className="text-sm font-medium text-accent-text hover:underline"
                    onClick={() => void sveltosRegistrations.refetch()}>
                    Retry
                  </button>
                }
              />
            </div>
          ) : (
            <>
              <SveltosClusterTable
                rows={sveltosClusterRows}
                coverageStatus={clusterCoverage?.inventory ?? (sveltosRegistrations.isError ? 'unknown' : 'complete')}
                deliveryIncomplete={clusterCoverage?.deliveryIncomplete}
                truncated={((sveltosRegistrations.data?.registrations?.items.length ?? 0) < (sveltosRegistrations.data?.registrations?.total ?? 0))}
                totalRegistrations={sveltosRegistrations.data?.registrations?.total}
                hasMore={sveltosRegistrations.hasNextPage}
                loadingMore={sveltosRegistrations.isFetchingNextPage}
                onLoadMore={() => { void sveltosRegistrations.fetchNextPage() }}
                loadMoreError={sveltosRegistrations.loadMoreError?.message}
                loading={clustersLoading}
                filter={{
                  query: clusterQuery,
                  state: clusterState,
                  onChange: updateClusterFilter,
                }}
                searchInputRef={searchInputRef}
                onClearNamespaces={namespaces.length > 0 ? onClearNamespaces : undefined}
                renderCluster={({ ref }) => (
                  <SveltosHostLinkElement
                    link={detailLink({ kind: ref.kind, group: ref.group, namespace: ref.namespace, name: ref.name })}
                    className="text-accent-text hover:underline"
                  >
                    {ref.namespace}/{ref.name}
                  </SveltosHostLinkElement>
                )}
                onOpenCluster={({ ref }) =>
                  navigateToDetail({ kind: ref.kind, group: ref.group, namespace: ref.namespace, name: ref.name })
                }
              />
            </>
          ),
        } : undefined}
        counts={countsQuery.data?.counts ?? {}}
        countsUnavailable={combinedCountsUnavailable}
        freshnessSlot={
          <FreshnessControl
            mode="auto"
            dataUpdatedAt={mode === 'clusters' ? sveltosRegistrations.dataUpdatedAt : Math.min(
              argoFluxRowsUpdatedAt || profileRowsUpdatedAt,
              profileRowsUpdatedAt || argoFluxRowsUpdatedAt,
            )}
            onRefresh={refetchTable}
            connectionState={connection.state}
          />
        }
        onRowClick={(row) => {
          if (row.tool === 'sveltos' && isSveltosDetailRouteTarget(row)) {
            navigateToDetail({
              kind: row.kind,
              group: row.group,
              namespace: row.namespace || undefined,
              name: row.name,
            })
            return
          }
          const ns = row.namespace || '_'
          const params = new URLSearchParams()
          params.set('apiGroup', row.group)
          navigate(`${gitOpsDetailPath(row.kindName, ns, row.name)}?${params}`)
        }}
        renderRowActions={(row, items) => <GitOpsPermissionRowActions row={row} items={items} />}
        onRowAction={handleRowAction}
        pendingRowActions={pendingActions}
        argoResumeUpgrade={argoResumeUpgrade}
        argoResumeBlockedReason={argoResumeBlockedReason}
        sveltosPauseUpgrade={sveltosUpgrade}
        searchHotkey
        emptyStateTitle={emptyInUserNamespaces ? 'No GitOps resources in your namespaces' : undefined}
        emptyStateBody={emptyInUserNamespaces ? 'No Argo CD or Flux resources in the namespaces you can read. Radar checks only those.' : undefined}
        globalNamespaces={namespaces}
        onClearNamespaces={onClearNamespaces}
      />
      <SyncOptionsDialog
        open={!!syncDialogRow}
        disabledReason={syncDialogDisabledReasons.sync}
        appLabel={syncDialogRow ? `${syncDialogRow.namespace}/${syncDialogRow.name}` : ''}
        multiSource={isArgoMultiSource(syncDialogRow?.raw)}
        comparedRevision={syncDialogRow?.raw?.status?.sync?.revision}
        pinsComparedRevision={argoInheritanceSupport === 'supported' && argoComparedRevisionCurrent(syncDialogRow?.raw)}
        applicationSyncOptions={argoApplicationSyncOptions(syncDialogRow?.raw)}
        autoSyncEnabled={!!syncDialogRow && isArgoAutoSyncEnabled(syncDialogRow.raw)}
        pending={argoSync.isPending}
        syncError={argoSync.error?.message}
        syncRawError={argoSync.error?.rawDetail}
        onCancel={() => setSyncSelection(null)}
        onConfirm={(opts) => {
          if (!syncDialogRow || syncDialogDisabledReasons.sync) return
          const { namespace, name } = syncDialogRow
          argoSync.mutate(
            {
              namespace, name, ...opts,
              applicationSyncOptions: argoApplicationSyncOptions(syncDialogRow.raw),
              isErrorShownInline: () => activeSyncDialog.current === syncSelection,
            },
            { onSuccess: () => {
              refetchTableAfterMutation()
              setSyncSelection(null)
            } },
          )
        }}
      />
      {activeSveltosPause && (
        <SveltosProfilePauseDialog
          reviewed={activeSveltosPause}
          recreated={currentPauseProfile && currentPauseProfile.uid !== activeSveltosPause.uid}
          changed={Boolean(currentPauseProfile && !activeSveltosPause.pause &&
            currentPauseProfile.generation !== activeSveltosPause.profile.generation)}
          onWritten={(result) => {
            const { kind: profKind, namespace: profNs, name: profName } = activeSveltosPause.profile
            const kindPlural = profKind === 'ClusterProfile' ? 'clusterprofiles' : 'profiles'
            void sveltosProfiles.refreshProfileAfterWrite({
              kind: kindPlural,
              namespace: profNs,
              name: profName,
              outcomeMessage: sveltosPauseOutcomeMessage(result.pauseAnnotationPresent, result.outcome),
            })
          }}
          onClose={() => setSveltosPauseSelection(null)}
        />
      )}
    </>
  )
}

function GitOpsDetailView({ namespaces, onOpenResource, onOpenSettings }: GitOpsViewProps) {
  const location = useLocation()
  const navigate = useWorkspaceNavigate()
  const { connection } = useConnection()
  const { showError, showSuccess, showToast } = useToast()
  const parts = location.pathname.split('/').filter(Boolean)
  const kind = parts[2] || 'applications'
  const namespace = parts[3] === '_' ? '' : decodePathPart(parts[3] || '')
  const name = decodePathPart(parts[4] || '')
  const group = new URLSearchParams(location.search).get('apiGroup') || (KIND_BY_NAME.get(kind)?.group ?? '')
  const apiKind = KIND_BY_NAME.get(kind)
  // Parent lineage from the ?from=kind|namespace|name query param. Set by
  // openResourceFromTree when the user clicks a child GitOps node from a
  // parent's graph. Renders an extra breadcrumb segment + "↑ Open parent"
  // button so the user always knows where they came from. Falls back to
  // null (no breadcrumb) for direct/deep links.
  const parent = useMemo<{ kind: string; namespace: string; name: string; group: string } | null>(() => {
    const raw = new URLSearchParams(location.search).get('from')
    if (!raw) return null
    const [pKind = '', pNs = '', pName = ''] = raw.split('|')
    if (!pKind || !pName) return null
    return {
      kind: pKind,
      namespace: pNs,
      name: pName,
      group: KIND_BY_NAME.get(pKind)?.group ?? '',
    }
  }, [location.search])

  const resourceQ = useResource<any>(kind, namespace, name, group)
  const treeQ = useGitOpsTree(kind, namespace, name, group, namespaces)
  const insightsQ = useGitOpsInsights(kind, namespace, name, group, namespaces)
  const switchFlow = useContextSwitchFlow()
  const effectiveGroup = gitOpsDetailGroup(group, resourceQ.data)
  const tool = resourceQ.data ? getGitOpsTool(kind, effectiveGroup) : null
  const isArgoApp = tool === 'argo' && kind === 'applications'
  const status = tool && resourceQ.data ? getGitOpsResourceStatus(kind, resourceQ.data) : null
  // Argo "auto-sync ON" is read from spec.syncPolicy.automated (honoring
  // `enabled: false`), not from health.status === Suspended (which is Argo's
  // CronJob-style suspend).
  // The toggle button reads from this so the label flips correctly when an
  // app is in Manual mode or suspended via Radar's annotations.
  const argoAutoSyncEnabled = isArgoApp && isArgoAutoSyncEnabled(resourceQ.data)
  const appSyncOptions = argoApplicationSyncOptions(resourceQ.data)
  // What a sync of this Application would deploy: its source(s), and the
  // revision(s) Argo last compared with the source(s) compared, which decide
  // whether the sync pins them. A dry-run result describes the value it was
  // run against.
  const deployTargetKey = JSON.stringify([
    kind, namespace, name,
    resourceQ.data?.spec?.source, resourceQ.data?.spec?.sources, resourceQ.data?.spec?.sourceHydrator,
    resourceQ.data?.status?.sync?.revision, resourceQ.data?.status?.sync?.revisions, resourceQ.data?.status?.sync?.comparedTo,
  ])
  // Radar-driven Argo suspension is signaled by annotations that record the
  // pre-suspend prune/selfHeal state for restoration on resume. When present,
  // the app is in a deliberately-paused state (vs. Manual mode, which is a
  // normal operational choice) and should surface a Suspended chip alongside
  // the other status indicators. Shared with the fleet table's row normalizer
  // (isArgoSuspendedByRadar) so both surfaces agree on what "suspended" means.
  const argoSuspendedByRadar = isArgoApp && isArgoSuspendedByRadar(resourceQ.data)
  const effectiveSuspended = (status?.suspended ?? false) || argoSuspendedByRadar
  // Lifecycle gate: when the resource is pending deletion, mutating
  // actions are futile (the controller is processing finalizers and
  // ignores reconcile/sync triggers). Surface it visually + disable
  // the affected buttons. Read-style verbs (Refresh, Hard refresh,
  // Terminate) intentionally remain enabled — see the corresponding
  // carve-out in pkg/gitops/operations.go.
  const terminating = !!insightsQ.data?.summary?.terminating
  const terminatingDescriptions = describeGitOpsTerminating(insightsQ.data?.summary)
  const terminatingChipTooltip = terminatingDescriptions.chipTooltip
  const terminatingActionTooltip = terminatingDescriptions.actionDisabledTooltip
  const [appView, setAppView] = useState<GitOpsDetailTab>('topology')
  const insight = insightsQ.data
  const showDiffSettingsHint = appView === 'changes' && insight?.summary.tool === 'argocd' && insight.summary.kind === 'Application'
    && !!insight.changes?.length && !insight.capabilities?.argoDiffAvailable
  const previousSettings = usePreviousIntegrationSettings(!!onOpenSettings && (
    hasHealthSettingsHint(insight?.summary, insight?.changes)
    || showDiffSettingsHint
  ))
  const settingsNote = previousSettings.argocd ? previousSettingsNote('argocd', previousSettings.argocd) : undefined
  // When the user clicks an actionable issue alert ("OutOfSync — NodePool
  // default is out of sync · View →"), we navigate to Changes and focus
  // that resource. The ref is stringified to a stable key so GitOpsChangesView
  // can find and scroll it; cleared after a few seconds so the highlight
  // doesn't persist past its purpose.
  const [changesFocusKey, setChangesFocusKey] = useState<string | null>(null)
  const [graphPreset, setGraphPreset] = useState<GitOpsTreePreset>('compact')
  const [graphSearch, setGraphSearch] = useState('')
  const [graphKinds, setGraphKinds] = useState<Set<string>>(new Set())
  const [graphSync, setGraphSync] = useState<Set<string>>(new Set())
  const [graphHealth, setGraphHealth] = useState<Set<string>>(new Set())
  const [graphNamespaces, setGraphNamespaces] = useState<Set<string>>(new Set())
  const [graphRoles, setGraphRoles] = useState<Set<string>>(new Set())
  const [graphFullscreen, setGraphFullscreen] = useState(false)
  const [helmValuesOpen, setHelmValuesOpen] = useState(false)

  const { permissions: actionPermissions, disabledReasons: actionDisabledReasons, permissionCheckUnavailable } = useGitOpsActionCapabilities(kind, effectiveGroup, namespace, name)
  const argoSync = useArgoSync()
  const remediationSync = useArgoSync({ reportErrors: false })
  const argoResourceValidation = useArgoResourceValidation()
  const argoRefresh = useArgoRefresh()
  const argoTerminate = useArgoTerminate()
  const argoSuspend = useArgoSuspend()
  const argoResume = useArgoResume()
  const argoRollback = useArgoRollback()
  const { upgrade: argoRollbackUpgrade, blockedReason: argoRollbackBlockedReason } = useRadarFeature('argoRollback')
  const { upgrade: argoResumeUpgrade, blockedReason: argoResumeBlockedReason } = useRadarFeature('argoAutoSyncEnable')
  const { support: argoInheritanceSupport } = useRadarFeature('argoSyncInheritance')
  const { support: argoSelfHealOffSupport } = useRadarFeature('argoEnableSelfHealOff')
  const applyResource = useApplyResource()
  const fluxReconcile = useFluxReconcile()
  const fluxSyncWithSource = useFluxSyncWithSource()
  const fluxSuspend = useFluxSuspend()
  const fluxResume = useFluxResume()

  const appKey = JSON.stringify([getApiBase(), connection.context, kind, effectiveGroup, namespace, name])
  const [syncDialog, setSyncDialog] = useState<{ appKey: string; target: ArgoSyncDialogTarget } | null>(null)
  if (syncDialog && syncDialog.appKey !== appKey) setSyncDialog(null)
  const syncDialogTarget = syncDialog?.appKey === appKey ? syncDialog.target : null
  const activeSyncDialog = useActiveSyncDialog(syncDialogTarget ? syncDialog : null)
  const argoSyncBusy = argoSync.isPending || remediationSync.isPending || applyResource.isPending
  const [validatedTargetKey, setValidatedTargetKey] = useState<string | null>(null)
  const validationStale = validatedTargetKey !== null && validatedTargetKey !== deployTargetKey
  // Doubles as the "open" flag (truthy = dialog open) and the data carrier
  // for which history entry to roll back to.
  const [rollbackTarget, setRollbackTarget] = useState<GitOpsHistoryItem | null>(null)
  // Disambiguates which refresh button is in flight (both share argoRefresh).
  const [refreshKind, setRefreshKind] = useState<'normal' | 'hard'>('normal')

  function openArgoSyncDialog(target: ArgoSyncDialogTarget) {
    if (argoSyncBusy) return
    argoSync.reset()
    argoResourceValidation.reset()
    setSyncDialog({ appKey, target })
  }

  function closeArgoSyncDialog() {
    argoResourceValidation.reset()
    setSyncDialog(null)
  }

  const detailRow = tool && resourceQ.data ? normalizeDetailResource(kind, effectiveGroup, tool, resourceQ.data) : null
  const tree = treeQ.data ?? null
  const helmValues = useMemo(() => (tool ? extractHelmValues(kind, resourceQ.data) : null), [tool, kind, resourceQ.data])
  const graphFilters = useMemo<GitOpsTreeFilters>(() => ({
    kinds: graphKinds,
    sync: graphSync,
    health: graphHealth,
    namespaces: graphNamespaces,
    roles: graphRoles,
  }), [graphHealth, graphKinds, graphNamespaces, graphRoles, graphSync])
  const graphFacets = useMemo(() => buildTreeFacets(tree), [tree])
  // The tree and insights load separately; either one seeing a remote
  // destination is enough to keep its resources from opening here.
  const remoteDestination = tool !== null && !!(tree?.remoteDestination || insightsQ.data?.summary?.remoteDestination)
  const destination = useDestinationCluster(remoteDestination, kind, namespace, name, effectiveGroup)

  function openResourceFromTree(ref: GitOpsTreeRef | GitOpsInsightRef, node?: GitOpsTreeNode) {
    // Locality comes from the node, not the name: a remote app can deploy a
    // same-named copy of itself to its destination.
    if (node?.role !== 'root' && isDestinationRef(tree, remoteDestination, ref)) {
      const toast = destinationToast(`${ref.kind} ${ref.namespace ? `${ref.namespace}/` : ''}${ref.name}`, destination)
      const target = destination.context
      showToast(toast.message, {
        type: 'info',
        detail: toast.detail,
        action: toast.actionLabel && target ? {
          label: toast.actionLabel,
          onClick: () => switchFlow.requestSwitch(target, {
            kind: kindToPluralWithGroup(ref.kind, ref.group ?? ''),
            namespace: ref.namespace || '',
            name: ref.name,
            group: ref.group,
          }),
        } : undefined,
      })
      return
    }
    if (node?.missing) {
      const nextStep = node.sync === 'Synced'
        ? 'Argo reports it as synced. Refresh the application to check its status.'
        : 'Review the desired changes and sync policy before deciding whether to sync.'
      showToast(`${ref.kind} ${ref.name} is not present in this cluster. ${nextStep}`, { type: 'info' })
      return
    }
    if (isGitOpsDetailRef(ref) && isValidKubernetesName(ref.name)) {
      const detailKind = kindToPluralWithGroup(ref.kind, ref.group ?? '')
      // The tree's root node is this page's own subject — clicking it must not
      // open a nested copy of the same detail page (which stacks an identical
      // "GitOps / X / X" breadcrumb, and again, ad infinitum). A self-reference
      // opens the standard resource drawer instead, matching how every other
      // resource in Radar responds to a click — the header already represents
      // this resource, so a full navigation would be redundant, but a raw
      // metadata/YAML drawer is not.
      if (detailKind === kind && (ref.namespace || '') === (namespace || '') && ref.name === name) {
        onOpenResource({
          kind: kindToPluralWithGroup(ref.kind, ref.group ?? ''),
          namespace: ref.namespace || '',
          name: ref.name,
          group: ref.group,
        })
        return
      }
      const params = new URLSearchParams()
      if (ref.group) params.set('apiGroup', ref.group)
      // Lineage breadcrumb support: when the user opens a child GitOps CR
      // from inside a parent's tree, encode the parent into the URL so
      // the child page can render "GitOps / parent / child" + "↑ Open
      // parent" affordance. Encoded as kind|namespace|name (a single
      // "from" param keeps the URL short; multi-level lineage isn't
      // supported here yet — the deepest valid breadcrumb is parent →
      // child. Going further would need either a chain encoding or
      // history-state walking, both deferred until the use case shows up).
      const fromKind = apiKind?.name ?? kind
      if (fromKind && name) {
        params.set('from', `${fromKind}|${namespace || ''}|${name}`)
      }
      navigate(`${gitOpsDetailPath(detailKind, ref.namespace || '_', ref.name)}?${params}`)
      return
    }
    onOpenResource({
      kind: kindToPluralWithGroup(ref.kind, ref.group ?? ''),
      namespace: ref.namespace || '',
      name: ref.name,
      group: ref.group,
    })
  }

  const isRunning = resourceQ.data?.status?.operationState?.phase === 'Running'
  const operationInProgress = isArgoOperationInProgress(resourceQ.data)
  const isFluxWorkload = tool === 'flux' && (kind === 'kustomizations' || kind === 'helmreleases')
  const isFlux = tool === 'flux'
  const notGitOpsError = resourceQ.data && tool === null
    ? new Error(notGitOpsMessage(resourceQ.data.kind ?? apiKind?.kind ?? kind, effectiveGroup, namespace, name))
    : null

  // Detail-page shortcuts. Skip when a modal is already open so a stray "s"
  // in an input field doesn't pop another sync dialog.
  const shortcutsEnabled = !syncDialogTarget && !rollbackTarget
  useRegisterShortcut({
    id: 'gitops-detail-sync',
    keys: 's',
    description: isArgoApp ? 'Open sync options' : 'Reconcile',
    category: 'GitOps',
    scope: 'gitops',
    handler: () => {
      const reason = actionDisabledReasons[isArgoApp ? 'sync' : 'reconcile']
      if (reason) { showToast(reason, { type: 'info', id: `gitops-denied:${reason}` }); return }
      if (effectiveSuspended || terminating || operationInProgress) return
      if (isArgoApp) openArgoSyncDialog({ scope: 'application' })
      else if (isFlux) fluxReconcile.mutate({ kind, namespace, name })
    },
    enabled: shortcutsEnabled && (isArgoApp || isFlux) && !effectiveSuspended && !terminating && !(isArgoApp && (operationInProgress || argoSyncBusy)),
  })
  useRegisterShortcut({
    id: 'gitops-detail-refresh',
    keys: 'r',
    description: 'Refresh application',
    category: 'GitOps',
    scope: 'gitops',
    handler: () => {
      if (!isArgoApp) return
      if (actionDisabledReasons.refresh) { showToast(actionDisabledReasons.refresh, { type: 'info', id: `gitops-denied:${actionDisabledReasons.refresh}` }); return }
      setRefreshKind('normal')
      argoRefresh.mutate({ namespace, name, hard: false })
    },
    enabled: shortcutsEnabled && isArgoApp,
  })
  useRegisterShortcut({
    id: 'gitops-detail-hard-refresh',
    keys: 'Shift+R',
    description: 'Hard refresh (re-resolve source from Git)',
    category: 'GitOps',
    scope: 'gitops',
    handler: () => {
      if (!isArgoApp) return
      if (actionDisabledReasons.refresh) { showToast(actionDisabledReasons.refresh, { type: 'info', id: `gitops-denied:${actionDisabledReasons.refresh}` }); return }
      setRefreshKind('hard')
      argoRefresh.mutate({ namespace, name, hard: true })
    },
    enabled: shortcutsEnabled && isArgoApp,
  })
  useRegisterShortcut({
    id: 'gitops-detail-terminate',
    keys: 't',
    description: 'Terminate running sync',
    category: 'GitOps',
    scope: 'gitops',
    handler: () => {
      if (actionDisabledReasons.terminate) { showToast(actionDisabledReasons.terminate, { type: 'info', id: `gitops-denied:${actionDisabledReasons.terminate}` }); return }
      if (isArgoApp && isRunning) argoTerminate.mutate({ namespace, name })
    },
    enabled: shortcutsEnabled && isArgoApp && isRunning,
  })

  // Adapt the OSS-internal row + insights data into the layout's props.
  // The bulk of the JSX is now in <GitOpsDetailLayout>; this wrapper does
  // the OSS-specific things the layout can't (call OSS-side data hooks,
  // open OSS dialogs, talk to OSS Toast, hit OSS keyboard registry).
  const isApplicationSet = kind === 'applicationsets'
  const argoSpec = isArgoApp ? resourceQ.data?.spec : undefined
  const configuredSources: Array<{ repoURL?: string; path?: string; chart?: string; ref?: string }> =
    isArgoApp && isArgoMultiSource(resourceQ.data) ? argoSpec.sources : []
  const hydrated = argoSpec?.sourceHydrator
  const configuredSource: (typeof configuredSources)[number] | undefined = hydrated ? {
    repoURL: hydrated.syncSource?.repoURL || hydrated.drySource?.repoURL,
    path: hydrated.syncSource?.path,
  } : configuredSources[0]
  const repository = configuredSource ? configuredSource.repoURL : detailRow?.repository
  const detail: GitOpsDetailMetadata = {
    project: detailRow?.project,
    repository: repository ? formatGitOpsSourceUrl(repository) : undefined,
    path: (configuredSource ? configuredSource.path : detailRow?.path) || undefined,
    chart: (configuredSource ? configuredSource.chart : detailRow?.chart) || undefined,
    sources: configuredSources.length > 1 ? configuredSources.map(({ repoURL, path, chart, ref }) => ({
      repository: repoURL ? formatGitOpsSourceUrl(repoURL) : undefined,
      path, chart, ref,
    })) : undefined,
    // An empty destination means "in-cluster" for an Application - that is
    // Argo's default when the field is unset. For an ApplicationSet it means
    // the template's destination was a generator placeholder, which is not the
    // same claim, so the server half is dropped rather than asserted.
    destination: isApplicationSet && !detailRow?.destination
      ? (detailRow?.destinationNamespace ? `Namespace: ${detailRow.destinationNamespace}` : '')
      : formatGitOpsDestination(detailRow?.destination, detailRow?.destinationNamespace),
    autoSyncMode: insightsQ.data?.summary?.autoSyncMode,
  }

  const argoHandlers: ArgoActionHandlers | undefined = isArgoApp ? {
    onSyncRequested: () => openArgoSyncDialog({ scope: 'application' }),
    onRefresh: (refreshType) => {
      setRefreshKind(refreshType)
      argoRefresh.mutate({ namespace, name, hard: refreshType === 'hard' })
    },
    onTerminate: () => argoTerminate.mutate({ namespace, name }),
    onSuspend: () => argoSuspend.mutate({ namespace, name }),
    onResume: () => {
      if (isArgoAutoSyncSwitchedOff(resourceQ.data) && (argoResumeUpgrade || argoResumeBlockedReason)) return
      argoResume.mutate({ namespace, name })
    },
    syncing: argoSyncBusy,
    refreshing: argoRefresh.isPending,
    refreshingKind: refreshKind,
    terminating: argoTerminate.isPending,
    suspending: argoSuspend.isPending,
    resuming: argoResume.isPending,
    autoSyncEnabled: argoAutoSyncEnabled,
    isRunning,
    operationInProgress,
    resumeUpgrade: isArgoAutoSyncSwitchedOff(resourceQ.data) ? argoResumeUpgrade : null,
    autoSyncController: argoAutoSyncController(resourceQ.relationships, { namespace, name }),
    resumeSettings: argoInheritanceSupport === 'unknown' || argoSelfHealOffSupport === 'unknown'
      ? argoResumeSettings(resourceQ.data, undefined)
      : argoResumeSettings(resourceQ.data, argoInheritanceSupport === 'supported', argoSelfHealOffSupport === 'supported'),
    resumeBlockedReason: isArgoAutoSyncSwitchedOff(resourceQ.data) ? argoResumeBlockedReason : undefined,
  } : undefined

  const fluxHandlers: FluxActionHandlers | undefined = isFlux ? {
    onReconcile: () => fluxReconcile.mutate({ kind, namespace, name }),
    onSyncWithSource: () => fluxSyncWithSource.mutate({ kind, namespace, name }),
    onSuspend: () => fluxSuspend.mutate({ kind, namespace, name }),
    onResume: () => fluxResume.mutate({ kind, namespace, name }),
    reconciling: fluxReconcile.isPending,
    syncingWithSource: fluxSyncWithSource.isPending,
    suspending: fluxSuspend.isPending,
    resuming: fluxResume.isPending,
  } : undefined

  return (
    <GitOpsDetailLayout
      identity={{
        kind,
        group,
        namespace,
        name,
        toolLabel: tool === 'argo' ? 'ArgoCD' : tool === 'flux' ? 'FluxCD' : undefined,
        kindLabel: apiKind?.kind ?? kind,
      }}
      parent={parent}
      status={status ? { sync: status.sync, health: status.health, suspended: effectiveSuspended } : null}
      terminating={terminating}
      terminatingChipTooltip={terminatingChipTooltip}
      terminatingActionTooltip={terminatingActionTooltip}
      detail={tool ? detail : undefined}
      insight={tool ? insightsQ.data ?? null : null}
      warnings={tree?.warnings}
      insightLoading={insightsQ.isLoading}
      healthDocsUrl={GITOPS_HEALTH_DOCS_URL}
      remoteDestinationHint={<RemoteDestinationCloudHint />}
      onOpenSettings={onOpenSettings}
      settingsNote={showDiffSettingsHint ? undefined : settingsNote}
      renderRevisionMeta={
        isArgoApp && insightsQ.data?.capabilities?.revisionMetadataAvailable
          ? (revision) => (
              <RevisionMetaChip appNamespace={namespace} appName={name} revision={revision} />
            )
          : undefined
      }
      onSelectIssue={(issue) => {
        const ref = issue.refs?.[0]
        if (!ref) return
        setAppView('changes')
        setChangesFocusKey(gitOpsInsightChangeKey(ref))
        // Window the highlight: 4s is long enough to find the row visually
        // but short enough that it doesn't linger if the user navigates
        // away and back.
        window.setTimeout(() => setChangesFocusKey(null), 4000)
      }}
      remediationPending={argoSyncBusy}
      onRemediate={(remediation) => {
        if (remediation.kind === 'create-namespace' && remediation.target) {
          const nsName = remediation.target
          const apiBase = getApiBase()
          const expectedConnection = { apiBase, connectionId: connectionHeaderValue(apiBase) }
          const yamlManifest = `apiVersion: v1\nkind: Namespace\nmetadata:\n  name: ${nsName}\n`
          applyResource.mutate(
            { yaml: yamlManifest, mode: 'apply' },
            {
              onSuccess: () => {
                // Defer the success toast until we know whether the follow-on
                // sync was triggered, so a successful create-namespace + sync
                // failure doesn't yield a misleading "sync triggered" toast.
                if (isArgoApp) {
                  void remediationSync.mutateAsync({ namespace, name, applicationSyncOptions: appSyncOptions, expectedConnection }).then(
                    () => showSuccess(`Created namespace ${nsName}`, 'Sync triggered to retry the apply.'),
                    (error: Error) => {
                      const title = `Created namespace ${nsName}, but sync failed`
                      if (error instanceof GitOpsActionError) {
                        showError(title, `${error.notificationDetail}\nCheck the application’s status before retrying Sync.`, error.rawDetail)
                      } else {
                        showError(title, error.message)
                      }
                    },
                  )
                } else {
                  showSuccess(`Created namespace ${nsName}`)
                }
              },
              onError: (err: unknown) => {
                const msg = err instanceof Error ? err.message : 'Unknown error'
                showError(
                  `Couldn't create namespace ${nsName}`,
                  msg.includes('forbidden')
                    ? 'Radar lacks RBAC to create namespaces in this cluster. Create it manually or have a cluster-admin do it.'
                    : msg,
                )
              },
            },
          )
        }
      }}
      helmValues={helmValues}
      helmValuesOpen={helmValuesOpen}
      onToggleHelmValues={() => setHelmValuesOpen((v) => !v)}
      helmValuesContent={helmValues ? <CodeViewer code={helmValues.yaml} language="yaml" showLineNumbers maxHeight="320px" /> : null}
      isArgoApp={isArgoApp}
      isFlux={isFlux}
      isFluxWorkload={isFluxWorkload}
      actionDisabledReasons={actionDisabledReasons}
      actionPermissions={actionPermissions}
      permissionCheckUnavailable={permissionCheckUnavailable}
      argo={argoHandlers}
      flux={fluxHandlers}
      activeTab={appView}
      onTabChange={(tab) => setAppView(tab)}
      fullscreen={graphFullscreen}
      onToggleFullscreen={() => setGraphFullscreen(!graphFullscreen)}
      resourceLoading={resourceQ.isLoading}
      resourceError={(resourceQ.error as Error | null) ?? notGitOpsError}
      onNavigateRoot={() => navigate('/gitops')}
      onNavigateParent={parent ? () => {
        const params = new URLSearchParams()
        if (parent.group) params.set('apiGroup', parent.group)
        navigate(`${gitOpsDetailPath(parent.kind, parent.namespace || '_', parent.name)}?${params}`)
      } : undefined}
      manageDocumentTitle={false /* title handled centrally in App's radarPageTitle */}
      renderTabBarCounts={({ tab }) => (
        tab === 'topology' && tree ? <TopologyCounts tree={tree} /> : null
      )}
      renderTabBarAccessory={({ tab }) => (
        tab === 'topology' ? (
          <button
            type="button"
            onClick={() => {
              setGraphSearch('')
              setGraphKinds(new Set())
              setGraphSync(new Set())
              setGraphHealth(new Set())
              setGraphNamespaces(new Set())
              setGraphRoles(new Set())
            }}
            className="rounded px-2 py-1 text-xs text-theme-text-tertiary hover:bg-theme-hover hover:text-theme-text-primary"
          >
            Clear filters
          </button>
        ) : null
      )}
      renderTabBody={({ tab }) => {
        if (tab === 'activity') {
          return (
            <GitOpsActivityInsightView
              insight={insightsQ.data}
              error={insightsQ.error as Error | null}
              rollbackDisabledReason={actionDisabledReasons.rollback}
              onRollback={isArgoApp && !operationInProgress ? (item) => {
                if (argoRollbackUpgrade || argoRollbackBlockedReason || parseArgoRollbackID(item.id) == null) return
                setRollbackTarget(item)
              } : undefined}
              rollbackUpgrade={argoRollbackUpgrade}
              rollbackBlockedReason={argoRollbackBlockedReason}
            />
          )
        }
        if (tab === 'changes') {
          return (
            <GitOpsChangesView
              insight={insightsQ.data}
              error={insightsQ.error as Error | null}
              onOpenResource={openResourceFromTree}
              onSyncResource={isArgoApp ? (resource) => openArgoSyncDialog({ scope: 'resource', resource }) : undefined}
              syncResourceDisabledReason={isArgoApp ? (
                terminating
                  ? terminatingActionTooltip
                  : effectiveSuspended
                    ? 'Resume the Application before syncing a resource.'
                    : operationInProgress || argoSyncBusy
                      ? 'Wait for the current sync operation to finish.'
                      : actionDisabledReasons.sync
              ) : undefined}
              focusKey={changesFocusKey}
              tree={tree}
              renderResourceDiff={isArgoApp ? (ref, fallbackDrift) => (
                <ArgoResourceDiffLoader appNamespace={namespace} appName={name} resourceRef={ref} fallbackDrift={fallbackDrift} />
              ) : undefined}
              onOpenSettings={onOpenSettings}
              settingsNote={settingsNote}
            />
          )
        }
        // topology
        return (
          <div className="grid min-h-0 min-w-0 flex-1 grid-cols-[280px_minmax(0,1fr)] max-lg:grid-cols-1 max-lg:grid-rows-[auto_minmax(0,1fr)]">
            <GitOpsGraphFilterRail
              facets={graphFacets}
              preset={graphPreset}
              onPresetChange={setGraphPreset}
              search={graphSearch}
              onSearchChange={setGraphSearch}
              kinds={graphKinds}
              onToggleKind={(value) => toggleSet(graphKinds, setGraphKinds, value)}
              sync={graphSync}
              onToggleSync={(value) => toggleSet(graphSync, setGraphSync, value)}
              health={graphHealth}
              onToggleHealth={(value) => toggleSet(graphHealth, setGraphHealth, value)}
              namespaces={graphNamespaces}
              onToggleNamespace={(value) => toggleSet(graphNamespaces, setGraphNamespaces, value)}
              roles={graphRoles}
              onToggleRole={(value) => toggleSet(graphRoles, setGraphRoles, value)}
            />
            <div className="min-h-0 min-w-0 border-l border-theme-border max-lg:border-l-0 max-lg:border-t">
              <RolloutPromoteHost>
              <GitOpsTreeGraph
                tree={tree}
                loading={treeQ.isLoading}
                error={treeQ.error as Error | null}
                onNodeClick={openResourceFromTree}
                preset={graphPreset}
                onPresetChange={setGraphPreset}
                query={graphSearch}
                onQueryChange={setGraphSearch}
                filters={graphFilters}
                showToolbar={false}
                issues={insightsQ.data?.issues}
              />
              </RolloutPromoteHost>
            </div>
          </div>
        )
      }}
    >
      {/* Modals — portaled to body, only render the ones for the current tool. */}
      {switchFlow.confirmDialog}
      {isArgoApp && (
        <>
          <SyncOptionsDialog
            open={!!syncDialogTarget}
            appLabel={`${namespace}/${name}`}
            multiSource={isArgoMultiSource(resourceQ.data)}
            pinsComparedRevision={argoInheritanceSupport === 'supported' && argoComparedRevisionCurrent(resourceQ.data)}
            resource={syncDialogTarget?.scope === 'resource' ? syncDialogTarget.resource : undefined}
            disabledReason={actionDisabledReasons.sync}
            comparedRevision={resourceQ.data?.status?.sync?.revision}
            applicationSyncOptions={appSyncOptions}
            pending={argoSync.isPending}
            autoSyncEnabled={argoAutoSyncEnabled}
            validationPending={argoResourceValidation.isPending}
            operationInProgress={operationInProgress}
            validationResult={validationStale ? null : argoResourceValidation.data}
            validationError={validationStale ? undefined : argoResourceValidation.error?.message}
            validationRawError={validationStale ? undefined : argoResourceValidation.error?.rawDetail}
            syncError={argoSync.error?.message}
            syncRawError={argoSync.error?.rawDetail}
            onCancel={closeArgoSyncDialog}
            onValidationReset={() => argoResourceValidation.reset()}
            onValidate={syncDialogTarget?.scope === 'resource' ? (opts) => {
              if (actionDisabledReasons.validate) return
              argoSync.reset()
              setValidatedTargetKey(deployTargetKey)
              argoResourceValidation.mutate(buildArgoResourceSyncVars(namespace, name, syncDialogTarget.resource, opts, appSyncOptions))
            } : undefined}
            onConfirm={(opts) => {
              if (!syncDialogTarget || actionDisabledReasons.sync) return
              if (argoResourceValidation.isError) argoResourceValidation.reset()
              const variables = syncDialogTarget.scope === 'resource'
                ? buildArgoResourceSyncVars(namespace, name, syncDialogTarget.resource, opts, appSyncOptions)
                : { namespace, name, ...opts, applicationSyncOptions: appSyncOptions }
              argoSync.mutate({
                ...variables,
                isErrorShownInline: () => activeSyncDialog.current === syncDialog,
              }, { onSuccess: closeArgoSyncDialog })
            }}
          />
          <RollbackDialog
            open={!!rollbackTarget}
            appLabel={`${namespace}/${name}`}
            revision={rollbackTarget?.revision || ''}
            historyId={rollbackTarget?.id}
            disabledReason={actionDisabledReasons.rollback}
            source={rollbackTarget?.source}
            multiSourceWarning={rollbackTarget?.rollbackMultiSourceWarning}
            pending={argoRollback.isPending}
            blockedReason={argoRollbackBlockedReason || (argoRollbackUpgrade ? radarUpgradeNoteText(argoRollbackUpgrade) : undefined)}
            onCancel={() => setRollbackTarget(null)}
            onConfirm={(opts) => {
              if (argoRollbackUpgrade || argoRollbackBlockedReason) {
                showError('Rollback unavailable', argoRollbackBlockedReason || radarUpgradeNoteText(argoRollbackUpgrade!))
                setRollbackTarget(null)
                return
              }
              if (actionDisabledReasons.rollback) return
              const id = parseArgoRollbackID(rollbackTarget?.id)
              if (id == null) {
                showError('Rollback target became invalid', 'The history entry changed while the dialog was open. Reselect a target and try again.')
                setRollbackTarget(null)
                return
              }
              argoRollback.mutate({ namespace, name, id, ...opts }, {
                onSettled: () => setRollbackTarget(null),
              })
            }}
          />
        </>
      )}
    </GitOpsDetailLayout>
  )
}
type HelmValuesSource = 'flux' | 'argo-object' | 'argo-string' | 'argo-parameters'
interface HelmValuesData {
  yaml: string
  keyCount: number
  source: HelmValuesSource
}

// Both Flux HelmRelease and Argo CD Application-with-Helm-source carry user
// overrides for chart values, but spell them differently. We surface them via
// a single disclosure on the GitOps detail page; this helper normalizes the
// four flavors we may encounter into one renderable shape.
function extractHelmValues(kind: string, resource: any): HelmValuesData | null {
  if (!resource) return null
  if (kind === 'helmreleases') {
    const values = resource?.spec?.values
    if (values && typeof values === 'object' && Object.keys(values).length > 0) {
      return { yaml: safeStringifyYaml(values), keyCount: Object.keys(values).length, source: 'flux' }
    }
    return null
  }
  if (kind === 'applications') {
    const helm = resource?.spec?.source?.helm
    if (helm?.valuesObject && typeof helm.valuesObject === 'object' && Object.keys(helm.valuesObject).length > 0) {
      return {
        yaml: safeStringifyYaml(helm.valuesObject),
        keyCount: Object.keys(helm.valuesObject).length,
        source: 'argo-object',
      }
    }
    if (typeof helm?.values === 'string' && helm.values.trim() !== '') {
      const parsed = tryParseYaml(helm.values)
      const keyCount = parsed && typeof parsed === 'object' && !Array.isArray(parsed) ? Object.keys(parsed).length : 0
      return { yaml: helm.values, keyCount, source: 'argo-string' }
    }
    if (Array.isArray(helm?.parameters) && helm.parameters.length > 0) {
      const obj: Record<string, unknown> = {}
      for (const param of helm.parameters) {
        if (param?.name) obj[param.name] = param.value
      }
      if (Object.keys(obj).length === 0) return null
      return {
        yaml: safeStringifyYaml(obj),
        keyCount: Object.keys(obj).length,
        source: 'argo-parameters',
      }
    }
  }
  return null
}

function safeStringifyYaml(value: unknown): string {
  try {
    return yaml.stringify(value, { lineWidth: 0 })
  } catch {
    return JSON.stringify(value, null, 2)
  }
}

function tryParseYaml(value: string): unknown {
  try {
    return yaml.parse(value)
  } catch {
    return null
  }
}

// AppFact + ViewButton + ActionButton moved into
// @skyhook-io/k8s-ui's GitOpsDetailLayout (shared with hub-web's fleet
// detail page). The OSS wrapper above mounts the layout instead of
// rendering its own header chrome.



// notGitOpsMessage matches the tree/insights endpoints' refusal text.
function notGitOpsMessage(kind: string, group: string, namespace: string, name: string): string {
  const kindGroup = group ? `${kind}.${group}` : kind
  const ref = namespace ? `${namespace}/${name}` : name
  return `${kindGroup} ${ref} is not a supported Argo CD or Flux resource, so it has no GitOps view`
}

function normalizeDetailResource(kind: string, group: string, tool: 'argo' | 'flux', resource: any): GitOpsRow | null {
  if (tool === 'argo' && kind === 'applications') return normalizeArgoApplication(resource)
  if (tool === 'argo' && kind === 'applicationsets') return normalizeArgoApplicationSet(resource)
  if (tool === 'flux' && kind === 'kustomizations') return normalizeFluxKustomization(resource)
  if (tool === 'flux' && kind === 'helmreleases') return normalizeFluxHelmRelease(resource)
  const status = getGitOpsResourceStatus(kind, resource)
  return {
    id: `${group}/${kind}/${resource.metadata?.namespace ?? ''}/${resource.metadata?.name ?? ''}`,
    mode: 'applications',
    tool,
    kindName: kind,
    kind: resource.kind ?? kind,
    group,
    name: resource.metadata?.name ?? '',
    namespace: resource.metadata?.namespace ?? '',
    project: resource.metadata?.namespace ?? '',
    labels: resource.metadata?.labels ?? {},
    sync: status?.sync ?? 'Unknown',
    health: status?.health ?? 'Unknown',
    suspended: status?.suspended ?? resource.spec?.suspend === true,
    repository: resource.spec?.url ?? resource.spec?.sourceRef?.name ?? '',
    targetRevision: resource.status?.artifact?.revision ?? resource.status?.lastAppliedRevision ?? resource.status?.lastAttemptedRevision ?? '',
    path: resource.spec?.path ?? '',
    chart: resource.spec?.chart?.spec?.chart ?? '',
    destination: 'in-cluster',
    destinationNamespace: resource.spec?.targetNamespace ?? resource.metadata?.namespace ?? '',
    createdAt: resource.metadata?.creationTimestamp ?? '',
    lastSync: '',
    autoSync: !resource.spec?.suspend,
    terminating: isTerminating(resource),
    terminationStartedAt: terminationStartedAt(resource),
    raw: resource,
  }
}


function decodePathPart(value: string): string {
  try {
    return decodeURIComponent(value)
  } catch {
    return value
  }
}

function isGitOpsDetailRef(ref: GitOpsTreeRef | GitOpsInsightRef): boolean {
  const kind = ref.kind.toLowerCase()
  if (ref.group === SVELTOS_CONFIG_GROUP) return kind === 'clusterprofile' || kind === 'profile'
  if (ref.group === 'argoproj.io') {
    return kind === 'application' || kind === 'applicationset' || kind === 'appproject'
  }
  if (ref.group === 'kustomize.toolkit.fluxcd.io') return kind === 'kustomization'
  if (ref.group === 'helm.toolkit.fluxcd.io') return kind === 'helmrelease'
  // Flux source CRs (GitRepository/HelmRepository/OCIRepository/Bucket/HelmChart)
  // are NOT GitOps detail-page CRs — they're config objects with spec/status
  // but no managed-resource tree. The standard resource drawer renders them
  // cleanly. Keep this in sync with pkg/gitops/tree/graph.go classifyGitOpsKind.
  return false
}

function isValidKubernetesName(name: string): boolean {
  return /^[a-z0-9]([-a-z0-9]*[a-z0-9])?$/.test(name)
}

function hasAPIResource(resources: APIResource[] | undefined, name: string, group: string): boolean {
  return (resources ?? []).some((resource) => resource.name === name && resource.group === group)
}

function isTerminating(resource: any): boolean {
  return Boolean(resource?.metadata?.deletionTimestamp)
}

// terminationStartedAt extracts the RFC3339 deletion timestamp, or
// undefined when the resource isn't being deleted. Centralized so all
// three normalizers (Argo, Flux Kustomization, Flux HelmRelease) agree
// on the field path.
function terminationStartedAt(resource: any): string | undefined {
  return resource?.metadata?.deletionTimestamp || undefined
}


// Inline counts for the topology toolbar — answers "how many resources, how
// many of them are healthy / drifted" at a glance, without making the user
// count facets in the filter rail.
export function TopologyCounts({ tree }: { tree: GitOpsResourceTree }) {
  const counted = (tree.nodes ?? []).filter((n) => n.role !== 'group' && n.role !== 'root')
  // Dependencies (Flux sources, charts, dependsOn targets) are consumed, not
  // managed: they get their own count and never inflate the managed totals.
  const nodes = counted.filter((n) => !n.dependency)
  const dependencies = counted.length - nodes.length
  const total = nodes.length
  if (counted.length === 0) return null
  // A resource confirmed gone reads "Not found in cluster" whatever health
  // the controller still reports, so it counts as degraded and nowhere else.
  const isDegraded = (n: GitOpsTreeNode) => {
    const h = (n.health || '').toLowerCase()
    return !!n.missing || h === 'degraded' || h === 'missing' || h === 'unhealthy'
  }
  const withHealth = (health: string) => nodes.filter((n) => !n.missing && (n.health || '').toLowerCase() === health).length
  const healthy = withHealth('healthy')
  // Named so the counts add up to the total. Empty health (no verdict at all,
  // e.g. a ConfigMap Argo has no check for) is not Unknown.
  const progressing = withHealth('progressing')
  const suspended = withHealth('suspended')
  const unknown = withHealth('unknown')
  const degraded = nodes.filter(isDegraded).length
  const failingDependencies = counted.filter((n) => n.dependency && isDegraded(n)).length
  const outOfSync = nodes.filter((n) => (n.sync || '').toLowerCase() === 'outofsync').length
  return (
    <div className="hidden min-w-0 flex-1 items-center gap-3 truncate text-[11px] text-theme-text-tertiary sm:flex">
      <span><span className="text-theme-text-primary">{total}</span> resources shown</span>
      {dependencies > 0 && <span><span className="text-theme-text-primary">{dependencies}</span> {dependencies === 1 ? 'dependency' : 'dependencies'}</span>}
      {failingDependencies > 0 && <span className="flex items-center gap-1 font-medium text-red-600 dark:text-red-400"><span className="h-1.5 w-1.5 rounded-full bg-red-500" /> {failingDependencies} {failingDependencies === 1 ? 'dependency' : 'dependencies'} failing</span>}
      {healthy > 0 && <span className="flex items-center gap-1"><span className="h-1.5 w-1.5 rounded-full bg-emerald-500" /> {healthy} healthy</span>}
      {progressing > 0 && <span className="flex items-center gap-1"><span className="h-1.5 w-1.5 rounded-full bg-amber-500" /> {progressing} progressing</span>}
      {suspended > 0 && <span className="flex items-center gap-1"><span className="h-1.5 w-1.5 rounded-full bg-sky-500" /> {suspended} suspended</span>}
      {unknown > 0 && <span className="flex items-center gap-1"><span className="h-1.5 w-1.5 rounded-full bg-theme-text-tertiary" /> {unknown} unknown</span>}
      {/* Bad-news counts use status colors on the number itself so the worst
          fact in the row visually pops, not just the dot next to it. */}
      {degraded > 0 && <span className="flex items-center gap-1 font-medium text-red-600 dark:text-red-400"><span className="h-1.5 w-1.5 rounded-full bg-red-500" /> {degraded} degraded</span>}
      {outOfSync > 0 && <span className="flex items-center gap-1 font-medium text-amber-700 dark:text-amber-400"><span className="h-1.5 w-1.5 rounded-full bg-amber-500" /> {outOfSync} out of sync</span>}
    </div>
  )
}

