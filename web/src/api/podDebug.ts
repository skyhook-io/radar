import { useEffect, useMemo } from 'react'
import { useQuery, useQueryClient } from '@tanstack/react-query'
import type { AccessReason } from '@skyhook-io/k8s-ui'
import { getApiBase } from './config'
import { fetchJSON, useRadarFeature } from './client'
import { connectionHeaders, connectionHeaderValue, useCurrentConnectionId } from './connectionBinding'

/** Leaving the profile out is Automatic. */
export type DebugProfile = 'general' | 'restricted'

export function createPodDebugContainer(namespace: string, podName: string, connection: string | undefined, request: {
  targetContainer: string
  uid: string
  image?: string
  profile?: DebugProfile
}) {
  return fetchJSON<{ containerName: string; image: string; status: 'running' | 'pending' }>(
    `/pods/${namespace}/${podName}/debug`, {
      method: 'POST',
      headers: { 'Content-Type': 'application/json', ...connectionHeaders(connection) },
      body: JSON.stringify({ ...request, returnImmediately: true }),
    },
  )
}

/** Set when Radar stopped the container, so a terminal still open in it can say so. */
export const debugContainerStoppedKey = (podUID: string, container: string) => ['pod-debug-stopped', podUID, container]

export function stopPodDebugContainer(namespace: string, podName: string, connection: string | undefined, request: { uid: string; container: string }) {
  return fetchJSON<{ container: string; status: 'terminated' }>(`/pods/${namespace}/${podName}/debug/stop`, {
    method: 'POST',
    headers: { 'Content-Type': 'application/json', ...connectionHeaders(connection) },
    body: JSON.stringify(request),
  })
}

interface RefusedAttempt { message: string; rechecked: boolean }
type PodDebugAccess = { exec?: boolean; refusedAttempt?: RefusedAttempt; reasonCode?: AccessReason } & ({ state: 'allowed'; image: string } | { state: 'unknown'; image?: string } | { state: 'denied' | 'unavailable' | 'check_failed' })

function needsNamedRecheck(state?: { data?: PodDebugAccess; error: unknown }) {
  const answer = state?.data?.state
  return !!state?.error || answer === 'denied' || answer === 'unavailable' || answer === 'check_failed'
}

export function podDebugAccessKey(namespace: string, name: string, uid: string, base = getApiBase(), connection = connectionHeaderValue()) {
  return ['pod-debug-access', base, connection, namespace, name, uid]
}

export function usePodDebugAccess(namespace: string, name: string, uid: string, enabled: boolean, execOnly = false, namespaceGrant?: string) {
  const { support } = useRadarFeature('podDebugAccess')
  const client = useQueryClient()
  const base = getApiBase()
  const connection = useCurrentConnectionId()
  const key = useMemo(() => [...podDebugAccessKey(namespace, name, uid, base, connection), execOnly], [namespace, name, uid, base, connection, execOnly])
  const query = useQuery<PodDebugAccess>({
    queryKey: key,
    queryFn: async () => {
      const answer = await fetchJSON<PodDebugAccess>(`/pods/${namespace}/${name}/debug-access${execOnly ? '?execOnly=true' : ''}`, {
        headers: connectionHeaders(connection),
      })
      const refusal = client.getQueryData<PodDebugAccess>(key)?.refusedAttempt
      return answer.state !== 'allowed' && refusal ? { ...answer, refusedAttempt: refusal } : answer
    },
    enabled: q => support === 'supported' && (enabled || (!!namespaceGrant && needsNamedRecheck(q.state))),
    staleTime: 15_000,
    retry: false,
    refetchOnWindowFocus: true,
  })
  const recheck = query.refetch
  useEffect(() => {
    // A newly visible namespace grant can disagree with a previous named denial.
    // Ask about this Pod again rather than letting either cached answer outvote the other.
    const previous = client.getQueryState<PodDebugAccess>(key)
    if (namespaceGrant && support === 'supported' && needsNamedRecheck(previous)) void recheck({ cancelRefetch: false })
  }, [namespaceGrant, support, client, key, recheck])
  const access = query.data
  const unverifiedImage = support === 'supported' && !execOnly && !query.error && access?.state === 'unknown' && access.exec ? access.image : undefined
  async function recheckAccess() {
    const previous = client.getQueryData<PodDebugAccess>(key)?.refusedAttempt
    const result = await recheck()
    if (previous && !result.error && result.data?.state === 'unknown') {
      client.setQueryData<PodDebugAccess>(key, answer => answer?.refusedAttempt === previous
        ? { ...answer, refusedAttempt: { ...previous, rechecked: true } } : answer)
    }
  }
  function rememberRefusal(message: string) {
    client.setQueryData<PodDebugAccess>(key, answer => answer?.state === 'unknown'
      ? { ...answer, refusedAttempt: { message, rechecked: false } } : answer)
    void recheck({ cancelRefetch: false })
  }
  function clearRefusal() {
    if (!access?.refusedAttempt) return
    client.setQueryData<PodDebugAccess>(key, current => current && current.refusedAttempt === access.refusedAttempt
      ? { ...current, refusedAttempt: undefined } : current)
  }
  const unverifiedReview = unverifiedImage ? { refused: access?.refusedAttempt, rememberRefusal, recheckAccess, clearRefusal } : undefined
  return { unverifiedImage, unverifiedReview, recheckAccess, query, support, recheckSupport: () => client.invalidateQueries({queryKey: ['capabilities'], exact: true}) }
}
