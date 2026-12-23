import { Database, HardDrive } from 'lucide-react'
import type { ResourceRef } from '../../../types'
import { healthToSeverity } from '../../../utils/badge-colors'
import { formatRelativeAgeTime } from '../../../utils/format'
import { Badge } from '../../ui/Badge'
import { AlertBanner, Property, PropertyList, ResourceLink, Section } from '../../ui/drawer-components'
import { TimeValue } from '../../ui/ScheduleValue'
import { getVolumeAttachmentError, getVolumeAttachmentStatus } from '../resource-utils-volumeattachment'

const RETRY_NOTE = {
  Attach: 'The attacher retries while it is running. The error clears once the volume is attached.',
  Detach: 'The attacher retries while it is running. This object goes away once the volume is detached.',
}

export function VolumeAttachmentRenderer({ data, onNavigate }: { data: any; onNavigate?: (ref: ResourceRef) => void }) {
  const spec = data.spec ?? {}
  const state = getVolumeAttachmentStatus(data)
  const error = getVolumeAttachmentError(data)
  const attached = data.status?.attached
  const volume = spec.source?.persistentVolumeName
  const deletedAt = data.metadata?.deletionTimestamp
  const stillAttached = attached === true && !deletedAt
  const metadata = Object.entries(data.status?.attachmentMetadata ?? {})
  return <>
    {error && <AlertBanner
      variant={stillAttached ? 'warning' : 'error'}
      title={`${stillAttached ? 'Last attach attempt' : error.action} failed${error.time ? `, ${formatRelativeAgeTime(error.time)}` : ''}`}
      message={<>{error.message}<span className="mt-1 block">{stillAttached ? 'Kubernetes still counts the volume as attached.' : RETRY_NOTE[error.action]}</span></>}
    />}
    <Section title="Volume Attachment" icon={HardDrive} defaultExpanded>
      <PropertyList>
        <Property label="Status" value={<Badge severity={healthToSeverity(state.level)}>{state.text}</Badge>} />
        {deletedAt && <Property label="Attached" value={attached === true ? 'Yes' : attached === false ? 'No' : 'Not reported'} />}
        <Property label="Volume" value={volume ? <ResourceLink kind="persistentvolumes" name={volume} onNavigate={onNavigate} /> : 'Inline volume'} />
        <Property label="Node" value={spec.nodeName && <ResourceLink kind="nodes" name={spec.nodeName} onNavigate={onNavigate} />} />
        <Property label="Attacher" value={spec.attacher} />
        {deletedAt && <Property label="Detach requested" value={<TimeValue timestamp={deletedAt} />} />}
      </PropertyList>
      {!error && !deletedAt && attached === false && <p className="mt-3 text-xs text-theme-text-tertiary">The attacher hasn't reported a result yet.</p>}
    </Section>
    {metadata.length > 0 && <Section title={`Attachment metadata (${metadata.length})`} icon={Database} defaultExpanded={false}>
      <PropertyList>
        {metadata.map(([key, value]) => <Property key={key} label={key} value={String(value)} />)}
      </PropertyList>
      {metadata.some(([, value]) => value === '[REDACTED]') && <p className="mt-2 text-xs text-theme-text-tertiary">Radar hides these values, because some storage drivers put a connection password here.</p>}
    </Section>}
  </>
}
