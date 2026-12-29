import { useEffect, useRef } from 'react'
import { AlertBanner, Disclosure, PaneLoader, RadarUpgradeNote } from '@skyhook-io/k8s-ui'
import { logsContainer, podLogsUnavailableReason } from '@skyhook-io/k8s-ui/components/resources/resource-utils-ray'
import { isStableClientError, useRadarFeature, useWorkloadPods } from '../../api/client'
import type { ResourceRef } from '../../types'
import { MultiPodLogsTab } from './MultiPodLogsTab'
import { rayClusterPodsError, useLogsReadability, useSidecarsMarked } from './rayClusterPods'

// The generic Logs tab lists Pods recalled from history, deleted ones
// included. A RayCluster's tab lists the Pods its current incarnation owns
// instead (the same request as the renderer's Runtime Pods), and falls back to
// the history list, saying so, when that list can't be read: the route needs
// get rayclusters and list pods, which a reader of Pod logs may lack.
export function RayClusterLogsTab({
  namespace,
  name,
  uid,
  suspendRequested,
  rootLoading,
  rootError,
  historyPods,
  selectedPod,
  onSelectPod,
}: {
  namespace: string
  name: string
  uid: string | undefined
  suspendRequested: boolean
  rootLoading: boolean
  rootError: Error | null
  historyPods: ResourceRef[]
  selectedPod: string | null
  onSelectPod: (name: string | null) => void
}) {
  const { support, upgrade } = useRadarFeature('rayClusterPods')
  const sidecarsMarked = useSidecarsMarked()
  const readability = useLogsReadability(namespace)
  const logsDenied = readability === 'denied'
  const unsupported = support === 'unsupported'
  const query = useWorkloadPods('rayclusters', namespace, uid && !unsupported ? name : '', { ownerUID: uid, limit: 200, refetchInterval: 5000 })
  const owned = !unsupported && uid && query.data && !isStableClientError(query.error) ? query.data : undefined
  const defaultPod = owned?.pods[0]?.name
  const loading = !unsupported && (uid ? query.isLoading : rootLoading)

  // A pick made from the recorded Pods while the owned list was failing gives
  // way to the owned list's first Pod once it arrives, unless still owned:
  // the recorded Pod may well be deleted.
  // Only a recorded list actually shown counts: a selection that predates
  // this tab (a deep link, or a Pod that has since left the owned list) stays.
  const showedRecorded = useRef(false)
  useEffect(() => {
    if (!owned) { if (!loading) showedRecorded.current = true; return }
    if (showedRecorded.current && defaultPod && selectedPod && !owned.pods.some(pod => pod.name === selectedPod)) onSelectPod(defaultPod)
    showedRecorded.current = false
  }, [owned, loading, defaultPod, selectedPod, onSelectPod])

  if (loading) return <PaneLoader label={uid ? 'Reading runtime Pods…' : 'Reading RayCluster…'} className="h-full" />

  // Shown by name so the strip holds still while health changes; the least
  // healthy Pod (the route's order) is the one opened first.
  const pods: ResourceRef[] = owned
    ? [...owned.pods].sort((a, b) => a.name.localeCompare(b.name)).map(pod => ({ kind: 'Pod', namespace, name: pod.name }))
    : historyPods
  const selected = owned?.pods.find(pod => pod.name === selectedPod)
  const container = selected ? logsContainer(selected, sidecarsMarked) : undefined
  const reason = unsupported ? '' : !uid ? rootError?.message ?? 'The RayCluster could not be read.' : rayClusterPodsError(query.error, support) ?? 'Its current Pods could not be read.'
  const refreshError = owned && query.error ? rayClusterPodsError(query.error, support) : undefined
  const sentence = (text: string) => /[.!?]$/.test(text) ? text : `${text}.`

  type ListProvenance = {
    variant: 'warning' | 'info'
    title: string
    summary: string
    detail?: string
  }
  const listProvenance: ListProvenance | undefined = !owned && !unsupported && (historyPods.length > 0 || reason)
    ? {
        variant: 'warning',
        title: 'Current Pods unavailable',
        summary: historyPods.length > 0
          ? 'Showing Pods Radar has recorded for this RayCluster, which can include deleted ones.'
          : 'Could not read current Pods for this RayCluster.',
        detail: reason ? sentence(reason) : undefined,
      }
    : !owned && unsupported && historyPods.length > 0
      ? {
          variant: 'info',
          title: 'Showing recorded Pods',
          summary: 'Showing Pods Radar has recorded for this RayCluster, which can include deleted ones.',
        }
      : refreshError
        ? {
            variant: 'info',
            title: 'Pod list not refreshed',
            summary: 'Showing the last list Radar read.',
            detail: sentence(refreshError),
          }
        : undefined

  const capNotice = owned?.truncated
    ? {
        title: 'Pod list capped',
        message: `Showing the ${owned.pods.length} least healthy of ${owned.total} Pods. Runtime Pods on Overview can narrow to the head or one worker group (each view is capped at 200).${logsDenied ? '' : ' Open logs from Overview for Pods with available output.'}`,
      }
    : undefined

  const secondaryNotices: { title: string; message: string }[] = []
  let primaryNotice: { variant: 'warning' | 'info'; title: string; message: string } | undefined

  if (logsDenied) {
    const deniedBase = 'Reading a Pod\'s logs in this namespace needs get on pods/log, which you don\'t have.'
    primaryNotice = {
      variant: 'warning',
      title: 'Pod logs not readable',
      message: listProvenance ? `${deniedBase} ${listProvenance.summary}` : deniedBase,
    }
    if (listProvenance?.detail) {
      secondaryNotices.push({ title: listProvenance.title, message: listProvenance.detail })
    }
    if (capNotice) secondaryNotices.push(capNotice)
  } else if (listProvenance) {
    primaryNotice = {
      variant: listProvenance.variant,
      title: listProvenance.title,
      message: listProvenance.detail ? `${listProvenance.summary} ${listProvenance.detail}` : listProvenance.summary,
    }
    if (capNotice) secondaryNotices.push(capNotice)
  } else if (capNotice) {
    primaryNotice = {
      variant: 'info',
      title: capNotice.title,
      message: capNotice.message,
    }
  }
  const upgradeRequirement = unsupported && upgrade ? upgrade : null

  return (
    <div className="flex h-full flex-col">
      {primaryNotice ? (
        <div className="shrink-0 px-4 pt-3">
          <AlertBanner
            variant={primaryNotice.variant}
            title={primaryNotice.title}
            message={primaryNotice.message}
            className="mb-0"
          >
            {upgradeRequirement && (
              <RadarUpgradeNote requirement={upgradeRequirement} className="mt-2" />
            )}
            {secondaryNotices.length > 0 && (
              <Disclosure
                className="mt-2"
                summary={
                  secondaryNotices.length === 1
                    ? `1 more note: ${secondaryNotices[0].title}`
                    : `${secondaryNotices.length} more notes: ${secondaryNotices.map(note => note.title).join(', ')}`
                }
                summaryClassName="text-xs font-medium text-theme-text-secondary hover:text-theme-text-primary"
              >
                <ul className="mt-1.5 space-y-1 text-xs text-theme-text-secondary">
                  {secondaryNotices.map(note => (
                    <li key={note.title}>
                      <span className="font-medium text-theme-text-primary">{note.title}:</span> {note.message}
                    </li>
                  ))}
                </ul>
              </Disclosure>
            )}
          </AlertBanner>
        </div>
      ) : upgradeRequirement ? (
        <div className="shrink-0 px-4 pt-3">
          <RadarUpgradeNote requirement={upgradeRequirement} />
        </div>
      ) : null}
      <div className="min-h-0 flex-1">
        <MultiPodLogsTab
          pods={pods}
          namespace={namespace}
          selectedPod={selectedPod}
          onSelectPod={onSelectPod}
          defaultPod={defaultPod}
          initialContainer={container}
          selectedPodNote={logsDenied ? 'You can\'t read Pod logs in this namespace.' : selected ? podLogsUnavailableReason(selected) : undefined}
          emptyMessage={owned ? `This RayCluster has no Pods right now.${suspendRequested ? ' Its suspension is requested.' : ''}` : 'Radar hasn\'t recorded any Pods for this RayCluster.'}
        />
      </div>
    </div>
  )
}
