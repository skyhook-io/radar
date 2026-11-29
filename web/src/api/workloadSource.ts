import { useEffect, useRef } from 'react'
import { useQuery, type UseQueryResult } from '@tanstack/react-query'
import {
  getRadarUpgradeRequirement,
  type RadarUpgradeRequirement,
  type WorkloadSourceResponse,
  type WorkloadSourceState,
} from '@skyhook-io/k8s-ui'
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

// Mirrors backend workloadSourceTargets in internal/server/workload_source.go.
export function supportsWorkloadSource(kind: string, group?: string): boolean {
  const k = kind.toLowerCase()
  const g = (group ?? '').toLowerCase()
  if (APPS_SOURCE_KINDS.has(k)) return !g || g === 'apps'
  if (BATCH_SOURCE_KINDS.has(k)) return !g || g === 'batch'
  if (ARGO_SOURCE_KINDS.has(k)) return !g || g === 'argoproj.io'
  return false
}

export interface WorkloadSourceFreshness {
  uid?: string
  rolloutKey?: string
}

// Extracts workload identity (UID) and rollout/run progress signals from the
// resource object already held by WorkloadView so rollouts and same-name
// replacements trigger a fresh source read without thrashing on unrelated ticks.
export function workloadSourceFreshness(resource: any): WorkloadSourceFreshness {
  if (!resource || typeof resource !== 'object') return {}
  const meta = resource.metadata ?? {}
  const status = resource.status ?? {}
  const podTemplateHash =
    resource.spec?.template?.metadata?.labels?.['pod-template-hash'] ??
    meta.labels?.['pod-template-hash'] ??
    ''
  const activeCount = Array.isArray(status.active) ? status.active.length : status.active
  const parts = [
    meta.generation ?? '',
    meta.annotations?.['deployment.kubernetes.io/revision'] ?? '',
    podTemplateHash,
    status.observedGeneration ?? '',
    status.replicas ?? '',
    status.updatedReplicas ?? '',
    status.readyReplicas ?? '',
    status.availableReplicas ?? '',
    status.currentRevision ?? '',
    status.updateRevision ?? '',
    status.currentNumberScheduled ?? '',
    status.updatedNumberScheduled ?? '',
    status.numberReady ?? '',
    status.currentPodHash ?? '',
    status.stableRS ?? '',
    activeCount ?? '',
    status.succeeded ?? '',
    status.failed ?? '',
    status.lastScheduleTime ?? '',
    status.lastSuccessfulTime ?? '',
    status.phase ?? '',
    status.finishedAt ?? '',
  ]
  return {
    uid: typeof meta.uid === 'string' && meta.uid ? meta.uid : undefined,
    rolloutKey: parts.join('|'),
  }
}

export type WorkloadSourceQueryResult = UseQueryResult<WorkloadSourceResponse, Error> & {
  support: RadarFeatureSupport
  upgrade: RadarUpgradeRequirement | null
  cachedData?: WorkloadSourceResponse
}

export function useWorkloadSource(
  kind: string,
  namespace: string,
  name: string,
  enabled = true,
  freshness?: WorkloadSourceFreshness,
): WorkloadSourceQueryResult {
  const normalizedKind = kind.toLowerCase()
  const uid = freshness?.uid ?? ''
  const rolloutKey = freshness?.rolloutKey ?? ''
  const apiBase = getApiBase()
  const workloadBase = `${apiBase}|${normalizedKind}|${namespace}|${name}`
  const lastSuccessRef = useRef<{ base: string; uid: string; data: WorkloadSourceResponse } | null>(null)
  // The resource's UID arrives after the first render (list row first, full
  // object later). An unknown UID on either side is the same workload; only two
  // known, different UIDs mean it was replaced and the old answer must go.
  const last = lastSuccessRef.current
  const sameWorkloadCached =
    last && last.base === workloadBase && (last.uid === uid || last.uid === '' || uid === '') ? last.data : undefined

  const { guard, gatedKey, support, upgrade } = useRadarFeature('workloadSource')
  const query = useQuery<WorkloadSourceResponse, Error>({
    queryKey: ['workload-source', apiBase, normalizedKind, namespace, name, uid, rolloutKey, ...gatedKey],
    queryFn: ({ signal }) =>
      guard(() =>
        fetchJSON<WorkloadSourceResponse>(
          `/workloads/${encodeURIComponent(normalizedKind)}/${encodeURIComponent(namespace)}/${encodeURIComponent(name)}/source`,
          signal,
        ),
      ),
    placeholderData: () => sameWorkloadCached,
    staleTime: 60_000,
    retry: shouldRetryRadarQuery,
    enabled: enabled && Boolean(normalizedKind && namespace && name),
  })

  useEffect(() => {
    if (query.data && !query.isPlaceholderData) {
      lastSuccessRef.current = { base: workloadBase, uid, data: query.data }
    } else if (lastSuccessRef.current && !sameWorkloadCached) {
      lastSuccessRef.current = null
    }
  }, [query.data, query.isPlaceholderData, workloadBase, uid, sameWorkloadCached])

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
    cachedData: query.data ?? sameWorkloadCached,
  }
}

export function toWorkloadSourceState(query: WorkloadSourceQueryResult): WorkloadSourceState {
  if (query.support === 'unsupported' || isRadarFeatureUnsupported(query.error, 'workloadSource')) {
    return {
      status: 'unsupported',
      upgrade: getRadarUpgradeRequirement(query.error) ?? query.upgrade ?? undefined,
    }
  }
  const data = query.data ?? query.cachedData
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
