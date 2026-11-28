import { useEffect } from 'react'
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
const ARGO_SOURCE_KINDS = new Set(['rollouts', 'workflows'])

// Mirrors backend workloadReadTargets in internal/server/workload_logs.go.
// CronJob is deliberately excluded because getWorkloadPods does not cover it.
export function supportsWorkloadSource(kind: string, group?: string): boolean {
  const k = kind.toLowerCase()
  const g = (group ?? '').toLowerCase()
  if (APPS_SOURCE_KINDS.has(k)) return !g || g === 'apps'
  if (k === 'jobs') return !g || g === 'batch'
  if (ARGO_SOURCE_KINDS.has(k)) return !g || g === 'argoproj.io'
  return false
}

export type WorkloadSourceQueryResult = UseQueryResult<WorkloadSourceResponse, Error> & {
  support: RadarFeatureSupport
  upgrade: RadarUpgradeRequirement | null
}

export function useWorkloadSource(
  kind: string,
  namespace: string,
  name: string,
  enabled = true,
): WorkloadSourceQueryResult {
  const normalizedKind = kind.toLowerCase()
  const { guard, gatedKey, support, upgrade } = useRadarFeature('workloadSource')
  const query = useQuery<WorkloadSourceResponse, Error>({
    queryKey: ['workload-source', getApiBase(), normalizedKind, namespace, name, ...gatedKey],
    queryFn: ({ signal }) =>
      guard(() =>
        fetchJSON<WorkloadSourceResponse>(
          `/workloads/${encodeURIComponent(normalizedKind)}/${encodeURIComponent(namespace)}/${encodeURIComponent(name)}/source`,
          signal,
        ),
      ),
    staleTime: 60_000,
    retry: shouldRetryRadarQuery,
    enabled: enabled && Boolean(normalizedKind && namespace && name),
  })

  const { error, refetch } = query
  useEffect(() => {
    if (support === 'supported' && error instanceof RadarFeatureUnsupportedError) {
      void refetch()
    }
  }, [support, error, refetch])

  return { ...query, support, upgrade }
}

export function toWorkloadSourceState(query: WorkloadSourceQueryResult): WorkloadSourceState {
  if (query.support === 'unsupported' || isRadarFeatureUnsupported(query.error, 'workloadSource')) {
    return {
      status: 'unsupported',
      upgrade: getRadarUpgradeRequirement(query.error) ?? query.upgrade ?? undefined,
    }
  }
  if (query.data) {
    return { status: 'ready', data: query.data }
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
