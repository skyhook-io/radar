import { isHeldByAttacher, isVolumeAttachment } from '../resources/resource-utils-volumeattachment'
import { AlertBanner } from './drawer-components'

const MAX_NAMED = 5

export function VolumeAttachmentDeleteNotice({ resources, force = false }: { resources: any[]; force?: boolean }) {
  const attachments = resources.filter(isVolumeAttachment)
  if (attachments.length === 0) return null
  const one = attachments.length === 1
  const more = attachments.length - MAX_NAMED
  const deleting = attachments.every(data => data.metadata?.deletionTimestamp)
  const disks = one ? 'the disk from its node' : 'these disks from their nodes'
  return <AlertBanner
    variant="warning"
    className="mb-2"
    title={force
      ? `${one ? 'The disk' : 'These disks'} can stay attached`
      : deleting ? 'Already being deleted'
        : attachments.every(isHeldByAttacher) ? `This asks the storage driver to detach ${disks}` : `This can detach ${disks}`}
    message={<>
      {attachments.slice(0, MAX_NAMED).map(data => <p key={data.metadata?.name} className="break-words">
        {data.spec?.source?.persistentVolumeName ?? 'Inline volume'} on {data.spec?.nodeName}
      </p>)}
      {more > 0 && <p>and {more} more</p>}
      <p className="mt-1">{force
        ? "Force delete removes only Kubernetes' record. First check with the storage provider that the disk is detached. If it isn't, a new Pod may not start, or two nodes may write to the disk."
        : deleting ? `Deleting again changes nothing. To see why ${one ? "it is stuck, read the attachment's page" : "they are stuck, read each attachment's page"}.` : 'A Pod that still uses the volume can lose access to it.'}</p>
    </>}
  />
}
