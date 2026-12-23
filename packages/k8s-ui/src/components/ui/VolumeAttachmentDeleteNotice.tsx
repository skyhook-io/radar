import { isVolumeAttachment } from '../resources/resource-utils-volumeattachment'
import { AlertBanner } from './drawer-components'

const MAX_NAMED = 5

// The external-attacher adds its finalizer before it calls the driver. Without
// one it drops the object and never asks for a detach.
function asksForDetach(data: any): boolean {
  if (data.metadata?.deletionTimestamp) return false
  return data.status?.attached === true || !!data.metadata?.finalizers?.some((finalizer: string) => finalizer.startsWith('external-attacher/'))
}

export function VolumeAttachmentDeleteNotice({ resources, force = false }: { resources: any[]; force?: boolean }) {
  const attachments = resources.filter(data => isVolumeAttachment(data) && (force || asksForDetach(data)))
  if (attachments.length === 0) return null
  const one = attachments.length === 1
  const more = attachments.length - MAX_NAMED
  return <AlertBanner
    variant="warning"
    className="mb-2"
    title={force
      ? `${one ? 'The disk' : 'These disks'} can stay attached`
      : `This asks the storage driver to detach ${one ? 'the disk' : `${attachments.length} disks`}`}
    message={<>
      {attachments.slice(0, MAX_NAMED).map(data => <p key={data.metadata?.name} className="break-words">
        {data.spec?.source?.persistentVolumeName ?? 'Inline volume'} on {data.spec?.nodeName}
      </p>)}
      {more > 0 && <p>and {more} more</p>}
      <p className="mt-1">{force
        ? "Force delete removes only Kubernetes' record. First check with the storage provider that the disk is detached. If it isn't, a new Pod may not start, or two nodes may write to the disk."
        : 'A Pod that still uses the volume can lose access to it.'}</p>
    </>}
  />
}
