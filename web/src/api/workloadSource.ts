import { useEffect, useRef } from 'react'
import { useQueries, useQuery, useQueryClient, type QueryClient, type UseQueryResult } from '@tanstack/react-query'
import { getRadarUpgradeRequirement, type RadarUpgradeRequirement } from '@skyhook-io/k8s-ui/types/fetch-error'
import type { WorkloadSourceResponse, WorkloadSourceState } from '@skyhook-io/k8s-ui'
import { kindToPluralWithGroup } from '@skyhook-io/k8s-ui/utils/navigation'
import type { K8sEvent } from '../types'
import { fetchJSON, useRadarFeature } from './client'
import { getApiBase } from './config'
import {
  isRadarFeatureUnsupported,
  RadarFeatureUnsupportedError,
  shouldRetryRadarQuery,
  type RadarFeatureSupport,
} from './radarFeatures'

const APPS_SOURCE_KINDS = new Set(['deployments', 'statefulsets', 'daemonsets', 'replicasets'])
const BATCH_SOURCE_KINDS = new Set(['jobs', 'cronjobs'])
const ARGO_SOURCE_KINDS = new Set(['rollouts', 'workflows'])

// GitOps managers and Flux source objects whose updates can change a workload's
// reported deployment source from another namespace (e.g. argocd / flux-system).
const GITOPS_SOURCE_MANAGER_KINDS: Readonly<Record<string, string>> = {
  applications: 'argoproj.io',
  kustomizations: 'kustomize.toolkit.fluxcd.io',
  helmreleases: 'helm.toolkit.fluxcd.io',
  gitrepositories: 'source.toolkit.fluxcd.io',
  ocirepositories: 'source.toolkit.fluxcd.io',
  buckets: 'source.toolkit.fluxcd.io',
  helmrepositories: 'source.toolkit.fluxcd.io',
  helmcharts: 'source.toolkit.fluxcd.io',
  externalartifacts: 'source.toolkit.fluxcd.io',
  artifactgenerators: 'source.extensions.fluxcd.io',
}

export const WORKLOAD_SOURCE_INVALIDATION_THROTTLE_MS = 5_000
export const WORKLOAD_SOURCE_REFETCH_INTERVAL_MS = 120_000

// Mirrors backend workloadSourceTargets in internal/server/workload_source.go.
export function supportsWorkloadSource(kind: string, group?: string): boolean {
  const k = kind.toLowerCase()
  const g = (group ?? '').toLowerCase()
  if (APPS_SOURCE_KINDS.has(k)) return !g || g === 'apps'
  if (BATCH_SOURCE_KINDS.has(k)) return !g || g === 'batch'
  if (ARGO_SOURCE_KINDS.has(k)) return !g || g === 'argoproj.io'
  return false
}

export type WorkloadSourceInvalidationScope =
  | { scope: 'all' }
  | { scope: 'namespace'; namespace: string }
  | { scope: 'workload'; kind: string; namespace: string; name: string }

// Determines which cached ['workload-source', ...] queries an SSE resource
// change can make stale: a Pod in the workload's namespace, the workload itself,
// or a GitOps manager / Flux source object (which may live in another namespace).
export function workloadSourceInvalidationScope(
  event: Pick<K8sEvent, 'kind' | 'group' | 'namespace' | 'name'>,
): WorkloadSourceInvalidationScope | null {
  const group = (event.group ?? '').toLowerCase()
  const pluralKind = kindToPluralWithGroup(event.kind, group).toLowerCase()

  if (GITOPS_SOURCE_MANAGER_KINDS[pluralKind] === group) {
    return { scope: 'all' }
  }
  if (pluralKind === 'pods' && !group) {
    return event.namespace ? { scope: 'namespace', namespace: event.namespace } : null
  }
  if (supportsWorkloadSource(pluralKind, group) && event.namespace && event.name) {
    return { scope: 'workload', kind: pluralKind, namespace: event.namespace, name: event.name }
  }
  return null
}

interface WorkloadSourceTarget {
  apiBase: string
  kind: string
  namespace: string
  name: string
}

function parseWorkloadSourceQueryKey(queryKey: readonly unknown[]): WorkloadSourceTarget | null {
  if (
    queryKey.length < 5 ||
    queryKey[0] !== 'workload-source' ||
    typeof queryKey[1] !== 'string' ||
    typeof queryKey[2] !== 'string' ||
    typeof queryKey[3] !== 'string' ||
    typeof queryKey[4] !== 'string'
  ) {
    return null
  }
  return {
    apiBase: queryKey[1],
    kind: queryKey[2],
    namespace: queryKey[3],
    name: queryKey[4],
  }
}

export interface WorkloadSourceInvalidator {
  handleEvent: (queryClient: QueryClient, event: K8sEvent) => void
  reset: () => void
}

// Invalidates matching ['workload-source', ...] queries in response to SSE
// resource changes, throttled to at most once per window (default 5s) per
// workload (leading edge + trailing edge for bursts within the window).
export function createWorkloadSourceInvalidator(
  throttleMs = WORKLOAD_SOURCE_INVALIDATION_THROTTLE_MS,
): WorkloadSourceInvalidator {
  const buckets = new Map<
    string,
    { lastInvalidatedAt: number; timer: ReturnType<typeof setTimeout> | null }
  >()

  const invalidateTarget = (queryClient: QueryClient, target: WorkloadSourceTarget) => {
    void queryClient.invalidateQueries(
      {
        queryKey: ['workload-source', target.apiBase, target.kind, target.namespace, target.name],
      },
      { cancelRefetch: false },
    )
  }

  return {
    handleEvent(queryClient, event) {
      const scope = workloadSourceInvalidationScope(event)
      if (!scope) return

      const matched = new Map<string, WorkloadSourceTarget>()
      for (const query of queryClient.getQueryCache().findAll({ queryKey: ['workload-source'] })) {
        const target = parseWorkloadSourceQueryKey(query.queryKey)
        if (!target) continue
        if (scope.scope === 'namespace' && target.namespace !== scope.namespace) continue
        if (
          scope.scope === 'workload' &&
          (target.kind !== scope.kind ||
            target.namespace !== scope.namespace ||
            target.name !== scope.name)
        ) {
          continue
        }
        const key = `${target.apiBase}\0${target.kind}\0${target.namespace}\0${target.name}`
        if (!matched.has(key)) matched.set(key, target)
      }
      if (matched.size === 0) return

      const now = Date.now()
      for (const [key, entry] of buckets) {
        if (entry.timer === null && now - entry.lastInvalidatedAt >= throttleMs) {
          buckets.delete(key)
        }
      }

      for (const [key, target] of matched) {
        const entry = buckets.get(key)
        const elapsed = entry ? now - entry.lastInvalidatedAt : Infinity
        if (elapsed >= throttleMs) {
          if (entry?.timer !== null && entry?.timer !== undefined) clearTimeout(entry.timer)
          buckets.set(key, { lastInvalidatedAt: now, timer: null })
          invalidateTarget(queryClient, target)
        } else if (entry && entry.timer === null) {
          const delay = throttleMs - elapsed
          entry.timer = setTimeout(() => {
            entry.timer = null
            entry.lastInvalidatedAt = Date.now()
            invalidateTarget(queryClient, target)
          }, delay)
        }
      }
    },

    reset() {
      for (const entry of buckets.values()) {
        if (entry.timer !== null) clearTimeout(entry.timer)
      }
      buckets.clear()
    },
  }
}

function shouldDropCachedSourceOnError(error: unknown): boolean {
  const status = (error as { status?: number } | null)?.status
  return status === 401 || status === 403 || status === 404
}

export type WorkloadSourceQueryResult = UseQueryResult<WorkloadSourceResponse, Error> & {
  support: RadarFeatureSupport
  upgrade: RadarUpgradeRequirement | null
  cachedData?: WorkloadSourceResponse
}

// Evicts cached data on the existing query entry without deleting the entry
// (removeQueries on a mounted query triggers a fresh refetch) and without
// calling setQueryData(undefined) (which is a no-op in TanStack Query v5).
function evictCachedWorkloadSource(queryClient: QueryClient, queryKey: readonly unknown[]) {
  queryClient.getQueryCache().find({ queryKey, exact: true })?.setState({
    data: undefined,
    dataUpdatedAt: 0,
  })
}

export function useWorkloadSource(
  kind: string,
  namespace: string,
  name: string,
  enabled = true,
  uid?: string,
): WorkloadSourceQueryResult {
  const normalizedKind = kind.toLowerCase()
  const normalizedUid = typeof uid === 'string' ? uid : ''
  const apiBase = getApiBase()
  const workloadBase = `${apiBase}|${normalizedKind}|${namespace}|${name}`
  const lastSuccessRef = useRef<{ base: string; uid: string; data: WorkloadSourceResponse } | null>(null)
  // The resource's UID arrives after the first render (list row first, full
  // object later). An unknown UID on either side is the same workload; only two
  // known, different UIDs mean it was replaced and the old answer must go.
  const last = lastSuccessRef.current
  const sameWorkloadCached =
    last &&
    last.base === workloadBase &&
    (last.uid === normalizedUid || last.uid === '' || normalizedUid === '')
      ? last.data
      : undefined

  const queryClient = useQueryClient()
  const { guard, gatedKey, support, upgrade } = useRadarFeature('workloadSource')
  const query = useQuery<WorkloadSourceResponse, Error>({
    queryKey: ['workload-source', apiBase, normalizedKind, namespace, name, normalizedUid, ...gatedKey],
    queryFn: async ({ signal, queryKey }) => {
      try {
        return await guard(() =>
          fetchJSON<WorkloadSourceResponse>(
            `/workloads/${encodeURIComponent(normalizedKind)}/${encodeURIComponent(namespace)}/${encodeURIComponent(name)}/source`,
            signal,
          ),
        )
      } catch (err) {
        if (shouldDropCachedSourceOnError(err)) {
          lastSuccessRef.current = null
          evictCachedWorkloadSource(queryClient, queryKey)
        }
        throw err
      }
    },
    placeholderData: () => sameWorkloadCached,
    staleTime: 60_000,
    // Fallback for large clusters where namespace-scoped SSE streams filter out
    // cross-namespace GitOps manager or Flux source events.
    refetchInterval: (q) =>
      support === 'unsupported' || isRadarFeatureUnsupported(q.state.error, 'workloadSource')
        ? false
        : WORKLOAD_SOURCE_REFETCH_INTERVAL_MS,
    refetchIntervalInBackground: false,
    retry: shouldRetryRadarQuery,
    enabled: enabled && Boolean(normalizedKind && namespace && name),
  })

  const dropCached = shouldDropCachedSourceOnError(query.error)

  useEffect(() => {
    if (dropCached) {
      lastSuccessRef.current = null
    } else if (query.data && !query.isPlaceholderData) {
      lastSuccessRef.current = { base: workloadBase, uid: normalizedUid, data: query.data }
    } else if (lastSuccessRef.current && !sameWorkloadCached) {
      lastSuccessRef.current = null
    }
  }, [dropCached, query.data, query.isPlaceholderData, workloadBase, normalizedUid, sameWorkloadCached])

  const { error, refetch } = query
  useEffect(() => {
    if (support === 'supported' && error instanceof RadarFeatureUnsupportedError) {
      void refetch()
    }
  }, [support, error, refetch])

  return {
    ...query,
    support,
    upgrade,
    cachedData: dropCached ? undefined : (query.data ?? sameWorkloadCached),
  }
}

export function toWorkloadSourceState(query: WorkloadSourceQueryResult): WorkloadSourceState {
  if (query.support === 'unsupported' || isRadarFeatureUnsupported(query.error, 'workloadSource')) {
    return {
      status: 'unsupported',
      upgrade: getRadarUpgradeRequirement(query.error) ?? query.upgrade ?? undefined,
    }
  }
  const data = shouldDropCachedSourceOnError(query.error) ? undefined : (query.data ?? query.cachedData)
  if (data) {
    if (query.error) {
      return {
        status: 'ready',
        data,
        refreshError: query.error.message || 'Unknown error',
        onRetry: () => {
          void query.refetch()
        },
      }
    }
    return { status: 'ready', data }
  }
  if (query.error) {
    return {
      status: 'error',
      message: query.error.message || 'Unknown error',
      onRetry: () => {
        void query.refetch()
      },
    }
  }
  return { status: 'loading' }
}

export interface WorkloadSourceTargetRef {
  kind: string
  group?: string
  namespace: string
  name: string
}

export type WorkloadSourcesRead =
  | { status: 'loading' }
  | { status: 'unreadable'; denied: boolean; message?: string }
  | { status: 'ready'; source: WorkloadSourceResponse; stale?: boolean }

// The most workloads one page reads source for at once. Past this limit across
// environments, cross-environment comparison is skipped while the viewed
// environment's own workloads are still read when they fit within the limit.
export const WORKLOAD_SOURCES_MAX = 24

/** Source reads for several workloads, sharing the per-workload cache and
 *  invalidation of useWorkloadSource. Returns null when the feature is
 *  unsupported, disabled, or there are more than WORKLOAD_SOURCES_MAX targets. */
export function useWorkloadSources(targets: WorkloadSourceTargetRef[], enabled = true): Map<string, WorkloadSourcesRead> | null {
  const apiBase = getApiBase()
  const queryClient = useQueryClient()
  const { guard, gatedKey, support } = useRadarFeature('workloadSource')
  const usable = enabled && support === 'supported' && targets.length > 0 && targets.length <= WORKLOAD_SOURCES_MAX
  const resolved = targets.map((t) => ({ ...t, plural: kindToPluralWithGroup(t.kind, t.group ?? '').toLowerCase() }))
  const results = useQueries({
    queries: resolved.map((t) => ({
      // Not 'workload-source': the per-Pod SSE invalidation that keeps one
      // workload's Source section current would refetch every workload of every
      // environment on each Pod change. These follow the poll instead.
      queryKey: ['app-workload-source', apiBase, t.plural, t.namespace, t.name, ...gatedKey],
      queryFn: async ({ signal, queryKey }: { signal: AbortSignal; queryKey: readonly unknown[] }) => {
        try {
          return await guard(() =>
            fetchJSON<WorkloadSourceResponse>(
              `/workloads/${encodeURIComponent(t.plural)}/${encodeURIComponent(t.namespace)}/${encodeURIComponent(t.name)}/source`,
              signal,
            ),
          )
        } catch (err) {
          if (shouldDropCachedSourceOnError(err)) {
            evictCachedWorkloadSource(queryClient, queryKey)
          }
          throw err
        }
      },
      staleTime: 60_000,
      refetchInterval: (q: { state: { error: Error | null } }) =>
        isRadarFeatureUnsupported(q.state.error, 'workloadSource') ? false : WORKLOAD_SOURCE_REFETCH_INTERVAL_MS,
      refetchIntervalInBackground: false,
      retry: shouldRetryRadarQuery,
      enabled: usable && supportsWorkloadSource(t.plural, t.group),
    })),
  })
  const resultsRef = useRef(results)
  resultsRef.current = results
  const hasUnsupportedError = results.some((r) => r.error instanceof RadarFeatureUnsupportedError)
  useEffect(() => {
    if (support !== 'supported' || !hasUnsupportedError) return
    for (const r of resultsRef.current) {
      if (r.error instanceof RadarFeatureUnsupportedError) {
        void r.refetch()
      }
    }
  }, [support, hasUnsupportedError])
  if (!usable) return null
  if (results.some((r) => isRadarFeatureUnsupported(r.error, 'workloadSource'))) return null
  const out = new Map<string, WorkloadSourcesRead>()
  resolved.forEach((t, i) => {
    const r = results[i]
    const key = workloadSourceTargetKey(t)
    const status = (r.error as { status?: number } | null)?.status
    const denied = status === 403
    const dropCached = shouldDropCachedSourceOnError(r.error)
    // Auth loss, refusal, or missing workload outranks the cached answer.
    if (r.data && !dropCached) out.set(key, { status: 'ready', source: r.data, ...(r.error ? { stale: true } : {}) })
    else if (r.error) out.set(key, { status: 'unreadable', denied, message: r.error.message })
    else out.set(key, { status: 'loading' })
  })
  return out
}

export function workloadSourceTargetKey(t: WorkloadSourceTargetRef): string {
  return `${(t.group ?? '').toLowerCase()}/${t.kind.toLowerCase()}/${t.namespace}/${t.name}`
}
