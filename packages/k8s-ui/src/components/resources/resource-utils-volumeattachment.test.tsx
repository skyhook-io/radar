import { describe, it, expect } from 'vitest'
import { renderToStaticMarkup } from 'react-dom/server'
import { getGenericResourceStatus } from './generic-status'
import { getCellFilterValue } from './resource-utils'
import { resourceToYaml } from '../../utils/yaml'
import { getVolumeAttachmentColumnValue, getVolumeAttachmentError, getVolumeAttachmentSearchFields, getVolumeAttachmentStatus } from './resource-utils-volumeattachment'
import { VolumeAttachmentDeleteNotice } from '../ui/VolumeAttachmentDeleteNotice'
import { VolumeAttachmentRenderer } from './renderers/VolumeAttachmentRenderer'

const attachment = (): any => ({
  apiVersion: 'storage.k8s.io/v1', kind: 'VolumeAttachment',
  metadata: { name: 'csi-1' },
  spec: { attacher: 'ebs.csi.aws.com', nodeName: 'node-1', source: { persistentVolumeName: 'pv-1' } },
  status: { attached: true, attachmentMetadata: { devicePath: '/dev/xvdaa' } },
})
const failure = { message: 'persistentvolume "pv-1" not found', time: '2026-12-23T07:00:00Z' }
const deleting = '2026-12-23T07:05:00Z'

describe('getVolumeAttachmentStatus', () => {
  const cases: [string, (d: any) => void, string, string, string?][] = [
    ['attached', () => {}, 'Attached', 'healthy'],
    ['not attached and no error', d => { d.status = { attached: false } }, 'Not attached yet', 'neutral'],
    ['attach error', d => { d.status = { attached: false, attachError: failure } }, 'Attach failed', 'unhealthy', failure.message],
    ['attached, but a later attach failed', d => { d.status.attachError = failure }, 'Attached, error', 'degraded', failure.message],
    ['being deleted', d => { d.metadata.deletionTimestamp = deleting }, 'Detaching', 'neutral'],
    ['old attach error while being deleted', d => { d.metadata.deletionTimestamp = deleting; d.status.attachError = failure }, 'Detaching', 'neutral'],
    ['detach error', d => { d.metadata.deletionTimestamp = deleting; d.status.detachError = failure }, 'Detach failed', 'unhealthy', failure.message],
    ['error without a message', d => { d.status = { attached: false, attachError: {} } }, 'Attach failed', 'unhealthy', 'The storage driver recorded an error without a message.'],
    ['no status', d => { delete d.status }, 'Not reported', 'unknown'],
  ]
  for (const [name, change, text, level, reason] of cases) it(name, () => {
    const d = attachment(); change(d)
    const status = getVolumeAttachmentStatus(d)
    expect([status.text, status.level]).toEqual([text, level])
    expect(getVolumeAttachmentError(d)?.message).toBe(reason)
    const generic = getGenericResourceStatus(d)
    expect([generic?.text, generic?.reason]).toEqual([text, reason])
  })
})

describe('VolumeAttachment columns', () => {
  it('reads the volume, node and attacher for cells and filters', () => {
    const d = attachment()
    expect(['status', 'volume', 'node', 'attacher'].map(c => getVolumeAttachmentColumnValue(d, c))).toEqual(['Attached', 'pv-1', 'node-1', 'ebs.csi.aws.com'])
    expect(getCellFilterValue(d, 'node', 'volumeattachments')).toBe('node-1')
    expect(getVolumeAttachmentColumnValue(d, 'age')).toBeUndefined()
  })
  it('names a volume defined inside the Pod', () => {
    const d = attachment(); d.spec.source = { inlineVolumeSpec: {} }
    expect(getVolumeAttachmentColumnValue(d, 'volume')).toBe('Inline volume')
  })
  it('gives the list search the volume and node, and nothing for other kinds', () => {
    expect(getVolumeAttachmentSearchFields(attachment())).toEqual(['pv-1', 'node-1'])
    const inline = attachment(); inline.spec.source = { inlineVolumeSpec: {} }
    expect(getVolumeAttachmentSearchFields(inline)).toEqual(['node-1'])
    // An empty string here would make a "does not match" pattern keep every row.
    expect(getVolumeAttachmentSearchFields({ apiVersion: 'v1', kind: 'Pod', metadata: { name: 'kube-proxy' } })).toEqual([])
  })
  it('leaves the Longhorn kind of the same name alone', () => {
    expect(getVolumeAttachmentColumnValue({ ...attachment(), apiVersion: 'longhorn.io/v1beta2' }, 'status')).toBeUndefined()
  })
})

describe('VolumeAttachmentRenderer', () => {
  const render = (change: (d: any) => void = () => {}) => {
    const d = attachment(); change(d)
    return renderToStaticMarkup(<VolumeAttachmentRenderer data={d} onNavigate={() => {}} />)
  }
  it('links the volume and node, and shows the driver metadata', () => {
    const html = render()
    expect(html).toMatch(/<button[^>]*>[^<]*(<[^>]*>)*pv-1/)
    expect(html).toMatch(/<button[^>]*>[^<]*(<[^>]*>)*node-1/)
    expect(html).toContain('Driver metadata (1)')
    expect(html).toContain('/dev/xvdaa')
    expect(html).not.toContain('Radar hides these values')
    expect(html).not.toContain('>Yes<')
    expect(html).not.toContain('failed')
  })
  it('says why the server hid the driver metadata', () => {
    expect(render(d => { d.status.attachmentMetadata.devicePath = '[REDACTED]' })).toContain('Radar hides these values')
  })
  it('leaves hidden values out of the YAML a person edits and saves', () => {
    const d = attachment(); d.status.attachmentMetadata.devicePath = '[REDACTED]'
    expect(resourceToYaml(d)).toContain('nodeName: node-1')
    expect(resourceToYaml(d)).not.toContain('REDACTED')
  })
  it('explains a failed attach and a failed detach', () => {
    const attach = render(d => { d.status = { attached: false, attachError: failure } })
    expect(attach).toContain('Last attach attempt failed, ')
    expect(attach).toContain('pv-1&quot; not found')
    expect(attach).toContain('ebs.csi.aws.com retries while its controller runs.')
    expect(attach).toContain('Attach requested')
    const detach = render(d => { d.metadata.deletionTimestamp = deleting; d.status.detachError = failure })
    expect(detach).toContain('Last detach attempt failed, ')
    expect(detach).toContain('Detach requested')
    expect(detach).toContain('>Yes<')
    expect(detach).toContain('Force delete removes only this record')
    const attached = render(d => { d.status.attachError = failure })
    expect(attached).toContain('Last attach attempt failed, ')
    expect(attached).toContain('Kubernetes still counts the volume as attached, but the driver may not.')
    expect(attached).not.toContain('retries')
  })
  it('does not call a pending attach a failure', () => {
    const html = render(d => { d.status = { attached: false } })
    expect(html).toContain('Not attached yet')
    expect(html).toContain('reported a result yet.')
    expect(html).toContain('check that its controller runs.')
    expect(html).not.toContain('Force delete')
    expect(html).not.toContain('failed')
  })
  it('warns about force delete when a detach has no reported error', () => {
    const html = render(d => { d.metadata.deletionTimestamp = deleting; d.status = { attached: false, attachError: failure } })
    expect(html).toContain('Detaching')
    expect(html).toContain('Not confirmed')
    expect(html).toContain('Last attach error')
    expect(html).toContain('pv-1&quot; not found')
    expect(html).toContain('Force delete removes only this record')
  })
})

describe('VolumeAttachmentDeleteNotice', () => {
  const pod = { apiVersion: 'v1', kind: 'Pod', metadata: { name: 'web' } }
  const held = (): any => { const d = attachment(); d.metadata.finalizers = ['external-attacher/ebs-csi-aws-com']; return d }
  const notice = (resources: any[], force?: boolean) => renderToStaticMarkup(<VolumeAttachmentDeleteNotice resources={resources} force={force} />)
  it('names the disk and says what a normal and a forced delete do to it', () => {
    const normal = notice([held()])
    expect(normal).toContain('This asks the storage driver to detach the disk')
    expect(normal).toContain('pv-1 on node-1')
    const forced = notice([pod, attachment()], true)
    expect(forced).toContain('The disk can stay attached')
    expect(forced).toContain('pv-1 on node-1')
  })
  it('names the first five disks of a bulk delete', () => {
    const many = Array.from({ length: 7 }, (_, i) => { const d = held(); d.metadata.name = `csi-${i}`; d.spec.source.persistentVolumeName = `pv-${i}`; return d })
    const html = notice(many)
    expect(html).toContain('detach these disks')
    expect(html).toContain('pv-4 on node-1')
    expect(html).not.toContain('pv-5')
    expect(html).toContain('and 2 more')
  })
  it('claims a detach only when the driver will be asked for one', () => {
    expect(notice([attachment()])).toBe('')
    const d = held(); d.status = { attached: false }
    expect(notice([d])).not.toBe('')
    d.metadata.deletionTimestamp = deleting
    expect(notice([d])).toBe('')
    expect(notice([d], true)).not.toBe('')
  })
  it('says nothing for other kinds', () => {
    expect(notice([pod, undefined])).toBe('')
    expect(notice([pod], true)).toBe('')
  })
})
