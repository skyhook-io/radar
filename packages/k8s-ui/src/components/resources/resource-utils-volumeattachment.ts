import { isApiGroup } from './resource-utils-cnpg'
import { healthColors, type StatusBadge } from './resource-utils'

export function isVolumeAttachment(data: any): boolean {
  return data?.kind === 'VolumeAttachment' && isApiGroup(data.apiVersion, 'storage.k8s.io')
}

/**
 * The external-attacher adds its finalizer before it calls the driver and
 * removes it once the volume is detached. A deleted object without it waits for
 * something else.
 */
export function isHeldByAttacher(data: any): boolean {
  const driver = String(data?.spec?.attacher ?? '').replace(/[^a-zA-Z0-9-]/g, '-').replace(/-$/, '-X')
  return !!data?.metadata?.finalizers?.includes(`external-attacher/${driver}`)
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
  const error = !deleting ? data?.status?.attachError : isHeldByAttacher(data) ? data.status?.detachError : undefined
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
  if (deleting) return badge(isHeldByAttacher(data) ? 'Detaching' : 'Deleting', 'neutral')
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

const STATUS_BY_URGENCY = ['Attach failed', 'Detach failed', 'Attached, error', 'Detaching', 'Deleting', 'Not attached yet', 'Not reported', 'Attached']

/** Status sorts by urgency, so what needs a look comes first. */
export function getVolumeAttachmentSortValue(data: any, column: string): string | number | undefined {
  const value = getVolumeAttachmentColumnValue(data, column)
  return column === 'status' && value !== undefined ? STATUS_BY_URGENCY.indexOf(value) : value
}

/** What a plain list search matches besides the name, which is a hash. Empty for other kinds. */
export function getVolumeAttachmentSearchFields(data: any): string[] {
  if (!isVolumeAttachment(data)) return []
  return [data.spec?.source?.persistentVolumeName, data.spec?.nodeName].filter(Boolean)
}
