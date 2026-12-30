import { Database, HardDrive } from 'lucide-react'
import type { ResourceRef } from '../../../types'
import { healthToSeverity } from '../../../utils/badge-colors'
import { formatRelativeAgeTime } from '../../../utils/format'
import { Badge } from '../../ui/Badge'
import { AlertBanner, Property, PropertyList, ResourceLink, Section } from '../../ui/drawer-components'
import { TimeValue } from '../../ui/ScheduleValue'
import { getVolumeAttachmentError, getVolumeAttachmentStatus, isHeldByAttacher } from '../resource-utils-volumeattachment'

export function VolumeAttachmentRenderer({ data, onNavigate }: { data: any; onNavigate?: (ref: ResourceRef) => void }) {
  const spec = data.spec ?? {}
  const state = getVolumeAttachmentStatus(data)
  const error = getVolumeAttachmentError(data)
  const attached = data.status?.attached
  const volume = spec.source?.persistentVolumeName
  const deletedAt = data.metadata?.deletionTimestamp
  const stillAttached = attached === true && !deletedAt
  const detaching = !!deletedAt && isHeldByAttacher(data)
  const outside = 'Some cloud providers run this controller outside the cluster.'
  const forceDelete = 'Before you force delete, check with the storage provider that the disk is detached. Force delete removes only this record.'
  const retries = `${spec.attacher} retries while its controller runs.${detaching ? ' Check that the node is up.' : ''} If the error doesn't say what to fix, look for the driver's controller Pod, often in kube-system, and read the logs of the driver's own container first. The csi-attacher container mostly repeats this error. ${outside}`
  const metadata = Object.entries(data.status?.attachmentMetadata ?? {})
  return <>
    {error && <AlertBanner
      variant={stillAttached ? 'warning' : 'error'}
      title={`Last ${error.action.toLowerCase()} attempt failed${error.time ? `, ${formatRelativeAgeTime(error.time)}` : ''}`}
      message={<>{error.message}<span className="mt-1 block">{stillAttached ? 'Kubernetes still counts the volume as attached, but the driver may not. Check the Pod that uses it.'
        : deletedAt ? `${retries} ${forceDelete}` : retries}</span></>}
    />}
    <Section title="Volume Attachment" icon={HardDrive} defaultExpanded>
      <PropertyList>
        <Property label="Status" value={<Badge severity={healthToSeverity(state.level)}>{state.text}</Badge>} />
        {detaching && <Property label="Attached" value={attached === true ? 'Yes' : 'Not recorded as attached'} />}
        {deletedAt && data.status?.attachError?.message && <Property label="Last attach error" value={data.status.attachError.message} />}
        {deletedAt && !detaching && data.status?.detachError?.message && <Property label="Last detach error" value={data.status.detachError.message} />}
        <Property label="Volume" value={volume ? <ResourceLink kind="persistentvolumes" name={volume} onNavigate={onNavigate} /> : 'Inline volume'} />
        <Property label="Node" value={spec.nodeName && <ResourceLink kind="nodes" name={spec.nodeName} onNavigate={onNavigate} />} />
        <Property label="Attacher" value={spec.attacher} />
        {!deletedAt && attached !== true && <Property label="Attach requested" value={<TimeValue timestamp={data.metadata?.creationTimestamp} />} />}
        {deletedAt && <Property label={detaching ? 'Detach requested' : 'Deletion requested'} value={<TimeValue timestamp={deletedAt} />} />}
      </PropertyList>
      {!error && (deletedAt || attached === false) && <p className="mt-3 text-xs text-theme-text-tertiary">
        {deletedAt && !detaching
          ? "The storage driver doesn't hold this record any more, or never did. Something else does: see the finalizers in the YAML."
          : <>{detaching ? "The storage driver hasn't reported a detach error." : "The storage driver hasn't reported a result yet."} If this takes more than a few minutes, check that {detaching && 'the node is up and that '}the driver's controller Pod runs, often in kube-system. {outside}{detaching && ` ${forceDelete}`}</>}
      </p>}
      {!error && stillAttached && <p className="mt-3 text-xs text-theme-text-tertiary">Attached doesn't mean the node is up. If this volume can attach to only one node and a Pod on another node waits for it, check this node first.</p>}
    </Section>
    {metadata.length > 0 && <Section title={`Driver metadata (${metadata.length})`} icon={Database} defaultExpanded={false}>
      <PropertyList>
        {metadata.map(([key, value]) => <Property key={key} label={key} value={String(value)} />)}
      </PropertyList>
      {metadata.some(([, value]) => value === '[REDACTED]') && <p className="mt-2 text-xs text-theme-text-tertiary">Radar hides these values, because some storage drivers put a connection password here.</p>}
    </Section>}
  </>
}
