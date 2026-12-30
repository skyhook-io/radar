import { useCallback } from 'react'
import { fetchJSON, createWorkloadLogStream } from '../../api/client'
import { WorkloadLogsViewer as SharedWorkloadLogsViewer } from '@skyhook-io/k8s-ui'
import { StoredLogsAction } from './WithStoredLogs'
import type { WorkloadLogsFetchParams, WorkloadLogsResult } from '@skyhook-io/k8s-ui'
import { useDesktopDownload } from '../../hooks/useDesktopDownload'
import { useTheme } from '../../context/ThemeContext'
import { useLokiJobRunsReady, withLokiRunFallback } from '../../api/loki'

interface WorkloadLogsViewerProps {
  kind: string
  namespace: string
  name: string
  /** Start streaming on mount. Default true — workload logs are aggregated from live pods. */
  snapshotOnly?: boolean
  role?: string
  autoStream?: boolean
}

export function WorkloadLogsViewer({ kind, namespace, name, autoStream = true, snapshotOnly = false, role }: WorkloadLogsViewerProps) {
  const desktopDownload = useDesktopDownload()
  const { theme } = useTheme()
  const lokiRuns = useLokiJobRunsReady()

  const fetchAll = useCallback(async (params: WorkloadLogsFetchParams): Promise<WorkloadLogsResult> => {
    const query = new URLSearchParams()
    if (params.container) query.set('container', params.container)
    if (role) query.set('role', role)
    if (params.tailLines && !(snapshotOnly && params.sinceSeconds)) query.set('tailLines', String(params.tailLines))
    if (params.sinceSeconds) query.set('sinceSeconds', String(params.sinceSeconds))
    const qs = query.toString()
    const data = await fetchJSON<WorkloadLogsResult>(
      `${snapshotOnly ? `/jobsets/${namespace}/${name}` : `/workloads/${kind}/${namespace}/${name}`}/logs${qs ? `?${qs}` : ''}`, { signal: params.signal }
    )
    // A finished run whose pods are gone may still be in Loki.
    return snapshotOnly ? data : withLokiRunFallback(kind, namespace, name, data, lokiRuns, params.signal, params.container)
  }, [kind, namespace, name, snapshotOnly, role, lokiRuns])

  const makeStream = useCallback((params: WorkloadLogsFetchParams) => {
    return createWorkloadLogStream(kind, namespace, name, params)
  }, [kind, namespace, name])

  return (
    <SharedWorkloadLogsViewer
      key={`${kind}/${namespace}/${name}/${role ?? ''}`}
      name={name}
      fetchAll={fetchAll}
      createStream={snapshotOnly ? undefined : makeStream}
      overrideDownload={desktopDownload}
      // Light logs on a dark app are never wanted: dark theme pins the palette,
      // light theme only sets where it starts and leaves the toggle available.
      forceDark={theme === 'dark' ? true : undefined}
      defaultDark={false}
      autoStream={autoStream}
      readSnapshotWhenPodsGone={lokiRuns && ['job', 'jobs'].includes(kind.toLowerCase()) && !snapshotOnly}
      emptySourceAction={<StoredLogsAction />}
    />
  )
}
