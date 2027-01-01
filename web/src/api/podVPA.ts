import { useMemo } from 'react'
import { useQuery, type Query, type QueryClient } from '@tanstack/react-query'
import { CORE_RESOURCES, type Relationships } from '@skyhook-io/k8s-ui'
import { vpaRecommendedTargets, vpaTargetRef, type ContainerRequests } from '@skyhook-io/k8s-ui/utils/vpa'
import { isLowerBound, namespaceWasRead } from '@skyhook-io/k8s-ui/utils/resource-coverage'
import { kindToPluralWithGroup } from '../utils/navigation'
import { isNotFoundError, resourceQueryOptions, useResources } from './client'
import { getApiBase } from './config'
import { useAPIResources } from './apiResources'
import type { APIResource, ResourceRef } from '../types'

const VPA_GROUP = 'autoscaling.k8s.io'

// Mirrors pkg/relations/families.go Autoscalers.Targets so VPA events only
// refresh workload queries that can actually report VPA scalers.
const VPA_TARGET_GROUPS: Record<string, { group: string; allowEmptyGroup: boolean }> = {
  deployments: { group: 'apps', allowEmptyGroup: true },
  statefulsets: { group: 'apps', allowEmptyGroup: true },
  daemonsets: { group: 'apps', allowEmptyGroup: true },
  replicasets: { group: 'apps', allowEmptyGroup: true },
  rollouts: { group: 'argoproj.io', allowEmptyGroup: false },
  clusters: { group: 'postgresql.cnpg.io', allowEmptyGroup: false },
}

interface VPA {
  metadata?: { namespace?: string; name?: string }
  spec?: { targetRef?: { apiVersion?: string; kind?: string; name?: string }; updatePolicy?: { updateMode?: string } }
}

export interface VPARecommendation {
  vpa: ResourceRef
  targets: ContainerRequests
  updateMode?: string
}

export interface VPAEvent {
  group?: string
  namespace: string
  name: string
  structural: boolean
}

export interface VPAInvalidator {
  invalidate: (queryClient: QueryClient, events: readonly VPAEvent[], apiBase?: string) => void
  invalidateLists: (queryClient: QueryClient, updates: ReadonlyMap<string, ReadonlySet<string>>, apiBase?: string) => void
  reset: () => void
}

type QueryLike = { queryKey: readonly unknown[]; state: { error: unknown } }

/** Whether a cached ['resource', ...] query in `namespace` is a VPA-targetable
 * workload that should refresh when a VPA in that namespace changes. */
export function isVPAOwnerQueryInNamespace(
  query: QueryLike,
  namespace: string,
  apiBase?: string,
): boolean {
  const [prefix, kind, ns, , group, scope] = query.queryKey
  if (prefix !== 'resource' || typeof kind !== 'string' || ns !== namespace) return false
  const target = VPA_TARGET_GROUPS[kind]
  if (!target) return false
  const queryGroup = typeof group === 'string' && group !== '' ? group : undefined
  if (queryGroup === undefined ? !target.allowEmptyGroup : queryGroup !== target.group) return false
  if (scope === 'availability') return false
  if (apiBase && scope !== undefined && scope !== apiBase) return false
  return !isNotFoundError(query.state.error)
}

/** Whether a cached VPA detail query matches a changed VPA object in the same
 * cluster and API group (preserving same-object recreation for 404 queries). */
export function isVPADetailQueryMatch(
  query: QueryLike,
  namedKeys: ReadonlySet<string>,
  apiBase?: string,
  expectedGroup = VPA_GROUP,
): boolean {
  const [prefix, kind, ns, name, group, scope] = query.queryKey
  if (prefix !== 'resource' || kind !== 'verticalpodautoscalers') return false
  if (scope === 'availability') return false
  if (apiBase && scope !== undefined && scope !== apiBase) return false
  const queryGroup = typeof group === 'string' && group !== '' ? group : undefined
  if (expectedGroup === VPA_GROUP) {
    if (queryGroup !== undefined && queryGroup !== VPA_GROUP) return false
  } else if (queryGroup !== expectedGroup) {
    return false
  }
  return namedKeys.has(`${String(ns ?? '')}/${String(name ?? '')}`)
}

/** Whether a cached VPA list query overlaps the changed VPA namespaces in the
 * same cluster and API group. Supports both ResourcesView's `string[]`
 * namespace key and useResources' comma-joined string key. */
export function isVPAListQueryMatch(
  query: { queryKey: readonly unknown[] },
  namespaces: ReadonlySet<string>,
  apiBase?: string,
  expectedGroup = VPA_GROUP,
): boolean {
  const [prefix, kind, group, nsKey, fifth] = query.queryKey
  if (prefix !== 'resources' || kind !== 'verticalpodautoscalers') return false
  const queryGroup = typeof group === 'string' && group !== '' ? group : undefined
  if (expectedGroup === VPA_GROUP) {
    if (queryGroup !== undefined && queryGroup !== VPA_GROUP) return false
  } else if (queryGroup !== expectedGroup) {
    return false
  }
  const scope = typeof fifth === 'string' && fifth !== 'summary' ? fifth : undefined
  if (apiBase && scope !== undefined && scope !== apiBase) return false
  if (Array.isArray(nsKey)) {
    return nsKey.length === 0 || nsKey.some(ns => typeof ns === 'string' && namespaces.has(ns))
  }
  if (typeof nsKey === 'string' && nsKey.length > 0) {
    return nsKey.split(',').some(ns => namespaces.has(ns))
  }
  return true
}

/**
 * Coalesces SSE-driven VPA refreshes without cancelling in-flight requests
 * (matching createGitOpsInsightsInvalidator): marks all matching entries stale,
 * refetches idle active queries immediately, and schedules one trailing refetch
 * after any in-flight fetch settles so initial reads returning pre-event data
 * cannot swallow a VPA event, while imperative fetchQuery calls and 404
 * rechecks are never aborted.
 */
export function createVPAInvalidator(): VPAInvalidator {
  const trailingHashes = new Set<string>()
  let attachedPromises = new WeakSet<Promise<unknown>>()
  let inactiveStalePromises = new WeakSet<Promise<unknown>>()
  let generation = 0

  const refreshWithoutCancelling = (
    queryClient: QueryClient,
    queryKey: readonly unknown[],
    predicate: (query: Query) => boolean,
  ) => {
    const gen = generation
    void queryClient.invalidateQueries({ queryKey, refetchType: 'none', predicate })

    const activeQueries = queryClient.getQueryCache().findAll({ queryKey, type: 'active', predicate })
    for (const q of activeQueries) {
      if (q.state.fetchStatus !== 'fetching') {
        void queryClient.refetchQueries({ queryKey: q.queryKey, exact: true }, { cancelRefetch: false })
        continue
      }
      trailingHashes.add(q.queryHash)
      const inFlight = q.promise
      if (inFlight && !attachedPromises.has(inFlight)) {
        attachedPromises.add(inFlight)
        const runTrailing = () => {
          if (generation !== gen) return
          if (!trailingHashes.delete(q.queryHash)) return
          // Mark stale BEFORE starting the trailing refetch so an unmount that
          // cancels the trailing request reverts to invalidated state rather
          // than restoring the pre-event data as fresh.
          void queryClient.invalidateQueries({ queryKey: q.queryKey, exact: true, refetchType: 'none' })
          if (!q.isActive()) return
          void queryClient.refetchQueries({ queryKey: q.queryKey, exact: true }, { cancelRefetch: false })
        }
        void inFlight.then(runTrailing, runTrailing)
      }
    }

    const fetchingInactive = queryClient
      .getQueryCache()
      .findAll({ queryKey, type: 'inactive', fetchStatus: 'fetching', predicate })
    for (const q of fetchingInactive) {
      const inFlight = q.promise
      if (inFlight && !inactiveStalePromises.has(inFlight)) {
        inactiveStalePromises.add(inFlight)
        const reMarkAfterSettle = () => {
          if (generation !== gen) return
          void queryClient.invalidateQueries({ queryKey: q.queryKey, exact: true, refetchType: 'none' })
          if (q.isActive()) {
            void queryClient.refetchQueries({ queryKey: q.queryKey, exact: true }, { cancelRefetch: false })
          }
        }
        void inFlight.then(reMarkAfterSettle, reMarkAfterSettle)
      }
    }
  }

  const invalidateLists = (
    queryClient: QueryClient,
    updates: ReadonlyMap<string, ReadonlySet<string>>,
    apiBase?: string,
  ) => {
    for (const [group, namespaces] of updates) {
      if (namespaces.size === 0) continue
      refreshWithoutCancelling(
        queryClient,
        ['resources', 'verticalpodautoscalers'],
        (q) => isVPAListQueryMatch(q, namespaces, apiBase, group),
      )
    }
  }

  return {
    invalidate(queryClient, events, apiBase) {
      const detailsByGroup = new Map<string, Set<string>>()
      const structuralListsByGroup = new Map<string, Set<string>>()
      const vpaOwnerNamespaces = new Set<string>()
      for (const event of events) {
        const group = event.group || VPA_GROUP
        if (event.name) {
          let named = detailsByGroup.get(group)
          if (!named) {
            named = new Set()
            detailsByGroup.set(group, named)
          }
          named.add(`${event.namespace}/${event.name}`)
        }
        if (group === VPA_GROUP && event.namespace) {
          vpaOwnerNamespaces.add(event.namespace)
        }
        if (event.structural) {
          let nsSet = structuralListsByGroup.get(group)
          if (!nsSet) {
            nsSet = new Set()
            structuralListsByGroup.set(group, nsSet)
          }
          nsSet.add(event.namespace)
        }
      }

      for (const [group, namedKeys] of detailsByGroup) {
        refreshWithoutCancelling(
          queryClient,
          ['resource', 'verticalpodautoscalers'],
          (q) => isVPADetailQueryMatch(q, namedKeys, apiBase, group),
        )
      }

      if (vpaOwnerNamespaces.size > 0) {
        // If VPA was installed after this cluster's discovery catalog started
        // loading (or resolved without VPA), refresh that exact cluster's
        // discovery entry so useVPARecommendation enables.
        const discoveryKey = !apiBase || apiBase === '/api' ? ['api-resources'] : ['api-resources', apiBase]
        const discoveryQuery = queryClient.getQueryCache().find({ queryKey: discoveryKey, exact: true })
        const cachedDiscovery = discoveryQuery?.state.data as APIResource[] | undefined
        if (discoveryQuery && !cachedDiscovery?.some(r => r.group === VPA_GROUP && r.kind === 'VerticalPodAutoscaler')) {
          refreshWithoutCancelling(queryClient, discoveryKey, (q) => q.queryKey.length === discoveryKey.length)
        }
        refreshWithoutCancelling(
          queryClient,
          ['resource'],
          (q) => {
            for (const ns of vpaOwnerNamespaces) {
              if (isVPAOwnerQueryInNamespace(q, ns, apiBase)) return true
            }
            return false
          },
        )
      }

      invalidateLists(queryClient, structuralListsByGroup, apiBase)
    },

    invalidateLists,

    reset() {
      generation++
      trailingHashes.clear()
      attachedPromises = new WeakSet()
      inactiveStalePromises = new WeakSet()
    },
  }
}

/** The recommendation for a Pod's owner: its Deployment, else its direct owner. */
export function usePodVPARecommendation(relationships?: Relationships): VPARecommendation | undefined {
  return useVPARecommendation(relationships?.deployment ?? relationships?.owner)
}

function useVPAServed(): boolean {
  const { data: apiResources } = useAPIResources()
  return apiResources?.some(r => r.group === VPA_GROUP && r.kind === 'VerticalPodAutoscaler') ?? false
}

/** The recommendation of the one VPA that targets a workload. Reads the
 * workload and VPA under a cluster-scoped cache key, and only on clusters that
 * serve VPAs. Callers that already fetched the workload's relationships (e.g.
 * WorkloadView) pass `knownRelationships` (`null` while loading/errored) to
 * avoid a duplicate workload GET. Several VPAs on one workload is a conflict
 * VPA itself refuses, so none is shown. */
export function useVPARecommendation(
  workload?: ResourceRef,
  knownRelationships?: Relationships | null,
): VPARecommendation | undefined {
  const owner = useVPAServed() ? workload : undefined
  const apiBase = getApiBase()
  const needsOwnerFetch = Boolean(owner) && knownRelationships === undefined
  const ownerQuery = useQuery(resourceQueryOptions<unknown>(
    needsOwnerFetch && owner ? kindToPluralWithGroup(owner.kind, owner.group ?? '') : '', owner?.namespace ?? '', owner?.name ?? '', owner?.group,
    { enabled: needsOwnerFetch, cacheScope: apiBase },
  ))
  const relationships = !owner
    ? undefined
    : knownRelationships !== undefined
      ? (knownRelationships ?? undefined)
      : (ownerQuery.isError ? undefined : ownerQuery.data?.relationships)
  const vpas = (relationships?.scalers ?? []).filter(r => r.kind === 'VerticalPodAutoscaler' && r.group === VPA_GROUP)
  const vpa = vpas.length === 1 ? vpas[0] : undefined
  const vpaQuery = useQuery(resourceQueryOptions<VPA>(vpa ? 'verticalpodautoscalers' : '', vpa?.namespace ?? '', vpa?.name ?? '', VPA_GROUP, { cacheScope: apiBase }))
  const resource = vpaQuery.isError ? undefined : vpaQuery.data?.resource
  if (!owner || !vpa || !resource) return undefined
  const target = vpaTargetRef(resource)
  const ownerGroup = owner.group || CORE_RESOURCES.find(r => r.kind === owner.kind)?.group || ''
  if (!target || target.kind !== owner.kind || target.name !== owner.name || target.namespace !== owner.namespace || (target.group ?? '') !== ownerGroup) {
    return undefined
  }
  return { vpa, targets: vpaRecommendedTargets(resource), updateMode: resource.spec?.updatePolicy?.updateMode }
}

type AppsWorkload = { kind: string; namespace: string; name: string }

/** Looks up the VPA on each apps workload of a scan, in one list read.
 * 'several' when more than one targets it, 'unknown' when the read doesn't show
 * whether one does. No lookup when there is no VPA to show. */
export function useWorkloadVPAs(namespaces: string[], enabled: boolean): ((workload: AppsWorkload) => VPARecommendation | 'several' | 'unknown' | undefined) | undefined {
  const served = useVPAServed()
  const { data, coverage } = useResources<VPA>('verticalpodautoscalers', namespaces, VPA_GROUP, { enabled: enabled && served, cacheScope: getApiBase() })
  return useMemo(() => {
    if (!served || !data?.length) return undefined
    // Past 64 namespaces an answer only counts them. The caller's access narrows
    // the scan the same way, so only Radar's own collection can leave a row's
    // namespace out of a complete read.
    const readAll = coverage?.status === 'complete' && !isLowerBound(coverage)
    const byTarget = new Map<string, VPA | 'several'>()
    for (const vpa of data) {
      const target = vpaTargetRef(vpa)
      if (target?.group !== 'apps') continue
      const key = `${target.kind}/${target.namespace}/${target.name}`
      byTarget.set(key, byTarget.has(key) ? 'several' : vpa)
    }
    return ({ kind, namespace, name }) => {
      const vpa = byTarget.get(`${kind}/${namespace}/${name}`)
      if (!vpa) return readAll || namespaceWasRead(coverage, namespace) ? undefined : 'unknown'
      if (vpa === 'several') return vpa
      return {
        vpa: { kind: 'VerticalPodAutoscaler', group: VPA_GROUP, namespace, name: vpa.metadata?.name ?? '' },
        targets: vpaRecommendedTargets(vpa),
        updateMode: vpa.spec?.updatePolicy?.updateMode,
      }
    }
  }, [served, data, coverage])
}
