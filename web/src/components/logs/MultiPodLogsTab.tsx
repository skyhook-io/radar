import { useEffect } from 'react'
import { clsx } from 'clsx'
import { Terminal } from 'lucide-react'
import { Tooltip, getDefaultLogContainerName, getInitContainerNames, getLogContainerNames, getRestartedContainerNames } from '@skyhook-io/k8s-ui'
import { usePodLogs, useResource } from '../../api/client'
import type { ResourceRef } from '../../types'
import { LogsViewer } from './LogsViewer'
import { PodLogsUnavailable } from './PodLogsUnavailable'

export function MultiPodLogsTab({
  pods,
  namespace,
  selectedPod,
  onSelectPod,
  initialContainer,
  defaultPod,
  selectedPodNote,
  emptyMessage = 'No pods available',
}: {
  pods: ResourceRef[]
  namespace: string
  selectedPod: string | null
  onSelectPod: (name: string | null) => void
  initialContainer?: string | null
  /** Opened when nothing is selected; the first Pod otherwise. */
  defaultPod?: string
  /** Shown instead of the viewer when the caller knows the selected Pod has no output yet. */
  selectedPodNote?: string
  emptyMessage?: string
}) {
  useEffect(() => {
    if (pods.length > 0 && !selectedPod) {
      onSelectPod(pods.some((p) => p.name === defaultPod) ? defaultPod! : pods[0].name)
    }
  }, [pods, selectedPod, onSelectPod, defaultPod])

  const podNamespace = pods.find((p) => p.name === selectedPod)?.namespace || namespace

  const readable = selectedPod && !selectedPodNote ? selectedPod : ''
  const { data: logsData, error: containersError } = usePodLogs(podNamespace, readable, {
    tailLines: 1,
  })
  const serverContainers = logsData?.containers || []

  // A terminated pod (common for Job/CronJob children) has nothing to follow —
  // only stream live ones. Wait for the pod to load before deciding so we don't
  // briefly auto-stream a completed pod while its phase is still unknown.
  const { data: selectedPodResource, isLoading: podLoading } = useResource<any>('Pod', podNamespace, readable)
  const phase = selectedPodResource?.status?.phase
  const autoStream = !!phase && phase !== 'Succeeded' && phase !== 'Failed'
  // The server lists regular containers before init ones; follow the Pod's run order like the other log views.
  const specContainers = getLogContainerNames(selectedPodResource)
  const containers = serverContainers.length > 0 && specContainers.length > 0 ? specContainers : serverContainers

  // A selected Pod that left the list (deleted, replaced, or not in a newer
  // list) stays selectable so its loaded lines aren't thrown away, but is
  // marked, and the other Pods stay one click away.
  const unlisted = selectedPod && !pods.some((p) => p.name === selectedPod) ? selectedPod : null
  const chips = unlisted ? [...pods, { kind: 'Pod', namespace: podNamespace, name: unlisted }] : pods

  if (chips.length === 0) {
    return (
      <div className="flex flex-col items-center justify-center h-full text-theme-text-tertiary">
        <Terminal className="w-12 h-12 mb-4 opacity-50" />
        <p>{emptyMessage}</p>
      </div>
    )
  }

  return (
    <div className="h-full flex flex-col">
      {(chips.length > 1 || unlisted) && (
        <div className="shrink-0 border-b border-theme-border bg-theme-surface/50 px-4 py-2 flex gap-2 overflow-x-auto">
          {chips.map((pod) => (
            <Tooltip key={pod.name} content={pod.name} disabled={pod.name.length <= 40}>
              <button
                onClick={() => onSelectPod(pod.name)}
                aria-pressed={selectedPod === pod.name}
                aria-label={
                  pod.name.length > 40 ? `${pod.name}${pod.name === unlisted ? ', not in this list' : ''}` : undefined
                }
                className={clsx(
                  'px-3 py-1.5 text-sm rounded-lg whitespace-nowrap transition-colors',
                  selectedPod === pod.name
                    ? 'selection-strong selection-text'
                    : 'bg-theme-elevated text-theme-text-secondary hover:bg-theme-hover',
                )}
              >
                {pod.name.length > 40 ? '...' + pod.name.slice(-37) : pod.name}
                {pod.name === unlisted && <span className="ml-1.5 text-xs opacity-75">· not in this list</span>}
              </button>
            </Tooltip>
          ))}
        </div>
      )}
      {selectedPod && selectedPodNote && (
        <div
          role="status"
          className="flex flex-1 flex-col items-center justify-center gap-1 px-6 text-center text-theme-text-tertiary"
        >
          <Terminal className="mb-3 h-12 w-12 opacity-50" />
          <p className="text-sm font-medium text-theme-text-secondary">No logs shown for {selectedPod}</p>
          <p className="text-sm">{selectedPodNote}</p>
        </div>
      )}
      {selectedPod && !selectedPodNote && containersError && !logsData && (
        <PodLogsUnavailable podName={selectedPod} error={containersError} />
      )}
      {selectedPod && !selectedPodNote && containers.length > 0 && !podLoading && (
        <div className="flex-1 min-h-0">
          <LogsViewer
            key={selectedPod}
            namespace={podNamespace}
            podName={selectedPod}
            containers={containers}
            initialContainer={initialContainer || getDefaultLogContainerName(selectedPodResource)}
            initContainers={getInitContainerNames(selectedPodResource)}
            restartedContainers={getRestartedContainerNames(selectedPodResource)}
            autoStream={autoStream}
          />
        </div>
      )}
    </div>
  )
}
