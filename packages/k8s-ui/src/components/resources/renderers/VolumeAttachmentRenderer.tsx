import { Database, HardDrive } from 'lucide-react'
import type { ResourceRef } from '../../../types'
import { healthToSeverity } from '../../../utils/badge-colors'
import { formatRelativeAgeTime } from '../../../utils/format'
import { Badge } from '../../ui/Badge'
import { AlertBanner, Property, PropertyList, ResourceLink, Section } from '../../ui/drawer-components'
import { TimeValue } from '../../ui/ScheduleValue'
import { getVolumeAttachmentError, getVolumeAttachmentStatus } from '../resource-utils-volumeattachment'

export function VolumeAttachmentRenderer({ data, onNavigate }: { data: any; onNavigate?: (ref: ResourceRef) => void }) {
  const spec = data.spec ?? {}
  const state = getVolumeAttachmentStatus(data)
  const error = getVolumeAttachmentError(data)
  const attached = data.status?.attached
  const volume = spec.source?.persistentVolumeName
  const deletedAt = data.metadata?.deletionTimestamp
  const stillAttached = attached === true && !deletedAt
  const retries = `${spec.attacher} retries while its controller runs. If this continues, check that controller's logs.`
  const metadata = Object.entries(data.status?.attachmentMetadata ?? {})
  return <>
    {error && <AlertBanner
      variant={stillAttached ? 'warning' : 'error'}
      title={`Last ${error.action.toLowerCase()} attempt failed${error.time ? `, ${formatRelativeAgeTime(error.time)}` : ''}`}
      message={<>{error.message}<span className="mt-1 block">{stillAttached ? 'Kubernetes still counts the volume as attached, but the driver may not. Check the Pod that uses it.'
        : deletedAt ? `${retries} Force delete removes only this record; the disk can stay attached to the node.` : retries}</span></>}
    />}
    <Section title="Volume Attachment" icon={HardDrive} defaultExpanded>
      <PropertyList>
        <Property label="Status" value={<Badge severity={healthToSeverity(state.level)}>{state.text}</Badge>} />
        {deletedAt && <Property label="Attached" value={attached === true ? 'Yes' : 'Never confirmed'} />}
        <Property label="Volume" value={volume ? <ResourceLink kind="persistentvolumes" name={volume} onNavigate={onNavigate} /> : 'Inline volume'} />
        <Property label="Node" value={spec.nodeName && <ResourceLink kind="nodes" name={spec.nodeName} onNavigate={onNavigate} />} />
        <Property label="Attacher" value={spec.attacher} />
        {!deletedAt && attached !== true && <Property label="Attach requested" value={<TimeValue timestamp={data.metadata?.creationTimestamp} />} />}
        {deletedAt && <Property label="Detach requested" value={<TimeValue timestamp={deletedAt} />} />}
      </PropertyList>
      {!error && (deletedAt || attached === false) && <p className="mt-3 text-xs text-theme-text-tertiary">The attacher hasn't reported a result yet.{deletedAt && ' This object goes away once the volume is detached.'}</p>}
    </Section>
    {metadata.length > 0 && <Section title={`Driver metadata (${metadata.length})`} icon={Database} defaultExpanded={false}>
      <PropertyList>
        {metadata.map(([key, value]) => <Property key={key} label={key} value={String(value)} />)}
      </PropertyList>
      {metadata.some(([, value]) => value === '[REDACTED]') && <p className="mt-2 text-xs text-theme-text-tertiary">Radar hides these values, because some storage drivers put a connection password here.</p>}
    </Section>}
  </>
}
