import { isApiGroup } from './resource-utils-cnpg'
import { healthColors, type StatusBadge } from './resource-utils'

export function isVolumeAttachment(data: any): boolean {
  return data?.kind === 'VolumeAttachment' && isApiGroup(data.apiVersion, 'storage.k8s.io')
}

/**
 * The attacher's latest failure. It clears attachError only when an attach
 * succeeds, and writes detachError only while the object is being deleted.
 * An attached volume can carry an attachError: the attacher attaches again when
 * the driver doesn't list the volume on the node, and a failure leaves attached
 * set.
 */
export function getVolumeAttachmentError(data: any): { action: 'Attach' | 'Detach'; message: string; time?: string } | undefined {
  const deleting = !!data?.metadata?.deletionTimestamp
  const error = deleting ? data.status?.detachError : data?.status?.attachError
  if (!error) return undefined
  return {
    action: deleting ? 'Detach' : 'Attach',
    message: error.message?.trim() || 'The storage driver recorded an error without a message.',
    time: error.time,
  }
}

export function getVolumeAttachmentStatus(data: any): StatusBadge {
  const badge = (text: string, level: StatusBadge['level']): StatusBadge => ({ text, level, color: healthColors[level] })
  const error = getVolumeAttachmentError(data)
  const deleting = !!data?.metadata?.deletionTimestamp
  if (data?.status?.attached === true && !deleting) return error ? badge('Attached, error', 'degraded') : badge('Attached', 'healthy')
  if (error) return badge(`${error.action} failed`, 'unhealthy')
  if (deleting) return badge('Detaching', 'neutral')
  if (data?.status?.attached === false) return badge('Not attached yet', 'neutral')
  return badge('Not reported', 'unknown')
}

export function getVolumeAttachmentColumnValue(data: any, column: string): string | undefined {
  if (!isVolumeAttachment(data)) return undefined
  switch (column) {
    case 'status': return getVolumeAttachmentStatus(data).text
    case 'volume': return data.spec?.source?.persistentVolumeName ?? 'Inline volume'
    case 'node': return data.spec?.nodeName ?? ''
    case 'attacher': return data.spec?.attacher ?? ''
    default: return undefined
  }
}

/** What the list search matches besides the name, which is a hash. Empty for other kinds. */
export function getVolumeAttachmentSearchFields(data: any): string[] {
  if (!isVolumeAttachment(data)) return []
  return [data.spec?.source?.persistentVolumeName, data.spec?.nodeName].filter(Boolean)
}
