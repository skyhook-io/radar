import { isVolumeAttachment } from '../resources/resource-utils-volumeattachment'
import { AlertBanner } from './drawer-components'

export function VolumeAttachmentDeleteNotice({ resources, force = false }: { resources: any[]; force?: boolean }) {
  const attachments = resources.filter(isVolumeAttachment)
  if (force ? attachments.length === 0 : attachments.every(data => data.metadata?.deletionTimestamp)) return null
  return <AlertBanner
    variant="warning"
    className="mb-2"
    title={force ? 'The disk can stay attached to the node' : 'This asks the storage driver to detach the disk'}
    message={force
      ? "Force delete removes only Kubernetes' record of the attachment. Check with the storage provider that the disk is detached first."
      : 'A Pod that still uses the volume can lose access to it.'}
  />
}
