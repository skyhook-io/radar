import { useState } from 'react'
import { useMutation, useQueryClient } from '@tanstack/react-query'
import { Square } from 'lucide-react'
import { ActionConfirmDialog } from '@skyhook-io/k8s-ui'
import { actionDialogResult } from '../../api/actions'
import { useRadarFeature } from '../../api/client'
import { connectionHeaderValue } from '../../api/connectionBinding'
import { debugContainerStoppedKey, stopPodDebugContainer } from '../../api/podDebug'
import { usePodDebugContext } from './PodDebugPermission'

export function StopDebugContainer({ pod, container }: { pod: { namespace: string; name: string; uid: string }; container: string }) {
  const { namespace, name } = pod
  const context = usePodDebugContext()
  const { support } = useRadarFeature('podDebugStop')
  const client = useQueryClient()
  const [open, setOpen] = useState(false)
  const [reviewed, setReviewed] = useState<{ uid: string; connection?: string }>({ uid: pod.uid })
  const stop = useMutation({
    mutationFn: () => stopPodDebugContainer(namespace, name, reviewed.connection, { uid: reviewed.uid, container }),
    // Failures show in the dialog.
    meta: { successMessage: 'Debug container stopped' },
    onSuccess: () => {
      client.setQueryData(debugContainerStoppedKey(reviewed.uid, container), true)
      setOpen(false)
    },
    onSettled: () => client.invalidateQueries({ queryKey: ['resource', 'pods', namespace, name] }),
  })
  if (support !== 'supported' && !open) return null
  return <>
    <button type="button" className="btn-secondary flex shrink-0 items-center gap-1.5 px-2 py-1 text-xs" aria-label={`Stop ${container}`}
      onClick={() => { stop.reset(); setReviewed({ uid: pod.uid, connection: connectionHeaderValue() }); setOpen(true) }}>
      <Square className="h-3.5 w-3.5" />Stop
    </button>
    <ActionConfirmDialog open={open} title="Stop debug container?" context={context} subject={{ kind: 'Pod', namespace, name }}
      effect={<>This stops <code className="inline-code break-all">{container}</code> and ends every terminal open in it. The app isn’t stopped. Quit any debugger attached to it first. The container’s entry stays on the Pod until the Pod is deleted.</>}
      writes={[{ summary: `Run a stop command in container ${container} of ${namespace}/${name} (create pods/exec)` }]}
      confirmLabel="Stop debug container" disruptive isLoading={stop.isPending}
      result={actionDialogResult(stop.error, { error: 'The debug container was not stopped', unknown: 'Radar could not confirm whether the debug container stopped' })}
      onClose={() => { if (!stop.isPending) setOpen(false) }} onConfirm={() => stop.mutate()} />
  </>
}
