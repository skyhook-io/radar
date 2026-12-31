import { describe, it, expect } from 'vitest'
import { renderToStaticMarkup } from 'react-dom/server'
import fixtures from '../../../../../pkg/kubevirt/testdata/status.json'
import { getGenericResourceStatus } from './generic-status'
import { getCellFilterValue } from './resource-utils'
import {
  getKubeVirtColumnValue,
  getKubeVirtConditionTone,
  getKubeVirtCPU,
  getKubeVirtDisks,
  getKubeVirtMemory,
  getKubeVirtNetworks,
  getKubeVirtSortValue,
  getVirtualMachineInstanceStatus,
  getVirtualMachineStatus,
  getVMRunStrategy,
} from './resource-utils-kubevirt'
import { VirtualMachineInstanceRenderer, VirtualMachineRenderer } from './renderers/KubeVirtRenderers'

const object = (kind: string, parts: any): any => ({ apiVersion: 'kubevirt.io/v1', kind, ...parts, metadata: { name: 'db', namespace: 'vms', ...parts.metadata } })
const vm = (name: string) => object('VirtualMachine', structuredClone(fixtures.vms.find(c => c.name === name)!.object))
const vmi = (name: string) => object('VirtualMachineInstance', structuredClone(fixtures.vmis.find(c => c.name === name)!.object))
const withSpec = (spec: any, status = {}) => object('VirtualMachine', { spec: { template: { spec } }, status })

describe('status', () => {
  it.each(fixtures.vms)('VM $name → $want', (c: any) => {
    const got = getVirtualMachineStatus(object('VirtualMachine', c.object))
    expect([got.text, got.level, got.reason ?? '']).toEqual([c.want, c.level, c.reason])
  })
  it.each(fixtures.vmis)('VMI $name → $want', (c: any) => {
    const got = getVirtualMachineInstanceStatus(object('VirtualMachineInstance', c.object))
    expect([got.text, got.level, got.reason ?? '']).toEqual([c.want, c.level, c.reason])
  })
  it('explains a failure in the table tooltip and message, and nothing else', () => {
    const missing = vm('missing PVC')
    expect(getGenericResourceStatus(missing)).toMatchObject({ text: 'ErrorPvcNotFound', tone: 'unhealthy', reason: expect.stringContaining('does-not-exist') })
    expect(getKubeVirtColumnValue(missing, 'vmMessage')).toContain('does-not-exist')
    expect(getGenericResourceStatus(vm('halted'))).toMatchObject({ text: 'Stopped', tone: 'neutral', reason: undefined })
    expect(getKubeVirtColumnValue(vm('halted'), 'vmMessage')).toBe('')
  })
  it('keeps the cause of a crash loop while KubeVirt reports it', () => {
    expect(getVirtualMachineStatus(vm('retrying after failed starts')).message).toMatch(/^The guest failed to start 3 times in a row; KubeVirt keeps retrying\. Last error: .*host-passthrough/)
  })
  it('reads spec.running as the older run strategy', () => {
    expect(getVMRunStrategy({ spec: { running: true } })).toBe('Always')
    expect(getVMRunStrategy({ spec: { running: false } })).toBe('Halted')
    expect(getVMRunStrategy({ spec: { runStrategy: 'Manual' } })).toBe('Manual')
    expect(getVMRunStrategy({ spec: {} })).toBeUndefined()
  })
  it('colors a condition only as badly as the status it feeds', () => {
    const notReady = { type: 'Ready', status: 'False', reason: 'VMINotExists' }
    expect(getKubeVirtConditionTone(getVirtualMachineStatus(vm('halted')), notReady)).toBe('neutral')
    expect(getKubeVirtConditionTone(getVirtualMachineStatus(vm('missing PVC')), notReady)).toBe('fail')
    const recovery = getVirtualMachineStatus(vm('stopped, needs manual recovery'))
    expect(getKubeVirtConditionTone(recovery, notReady)).toBe('neutral')
    expect(getKubeVirtConditionTone(recovery, { type: 'ManualRecoveryRequired', status: 'True' })).toBe('warning')
    const pausedByUser = { type: 'Paused', status: 'True', reason: 'PausedByUser' }
    expect(getKubeVirtConditionTone(getVirtualMachineStatus(vm('paused by a user')), pausedByUser)).toBe('neutral')
    const ioError = { type: 'Paused', status: 'True', reason: 'PausedIOError' }
    expect(getKubeVirtConditionTone(getVirtualMachineStatus(vm('paused on a storage error')), ioError)).toBe('fail')
    expect(getKubeVirtConditionTone(getVirtualMachineStatus(vm('running')), { type: 'LiveMigratable', status: 'False' })).toBe('neutral')
    expect(getKubeVirtConditionTone(getVirtualMachineStatus(vm('restart required')), { type: 'RestartRequired', status: 'True' })).toBe('warning')
  })
})

describe('compute', () => {
  it('counts vCPUs as KubeVirt does', () => {
    expect(getKubeVirtCPU(withSpec({ domain: { cpu: { sockets: 2, cores: 4 } } }))).toEqual({ vcpus: 8, topology: '2 sockets, 4 cores, 1 thread' })
    expect(getKubeVirtCPU(withSpec({ domain: { resources: { requests: { cpu: '500m' }, limits: { cpu: '2500m' } } } }))).toEqual({ vcpus: 3 })
    expect(getKubeVirtCPU(withSpec({ domain: {} }))).toEqual({ vcpus: 1 })
    expect(getKubeVirtCPU(withSpec({ domain: { cpu: { sockets: 1 } } }, { currentCPUTopology: { sockets: 2, cores: 1, threads: 1 } }))?.vcpus).toBe(2)
  })
  it("reads a VMI's own spec and what it runs with", () => {
    const instance = object('VirtualMachineInstance', { spec: { domain: { cpu: { cores: 2 }, memory: { guest: '1Gi' } } }, status: { currentCPUTopology: { cores: 4 }, memory: { guestCurrent: '3Gi' } } })
    expect(getKubeVirtCPU(instance)?.vcpus).toBe(4)
    expect(getKubeVirtMemory(instance)).toBe(3 * 1024 ** 3)
    delete instance.status
    expect(getKubeVirtCPU(instance)?.vcpus).toBe(2)
    expect(getKubeVirtMemory(instance)).toBe(1024 ** 3)
  })
  it('leaves sizes an instancetype sets unknown', () => {
    const typed = withSpec({ domain: {} })
    typed.spec.instancetype = { name: 'u1.medium' }
    expect(getKubeVirtCPU(typed)).toBeUndefined()
    expect(getKubeVirtMemory(typed)).toBeUndefined()
    expect(getKubeVirtSortValue(typed, 'vmMemory')).toBe(-1)
    expect(renderToStaticMarkup(<VirtualMachineRenderer data={typed} />)).toContain('Set by the instancetype')
  })
  it('prefers the memory the guest runs with, and sorts by size', () => {
    const spec = { domain: { memory: { guest: '2Gi' }, resources: { requests: { memory: '512Mi' } } } }
    expect(getKubeVirtMemory(withSpec(spec))).toBe(2 * 1024 ** 3)
    expect(getKubeVirtMemory(withSpec(spec, { memory: { guestCurrent: '4Gi' } }))).toBe(4 * 1024 ** 3)
    expect(getKubeVirtMemory(withSpec({ domain: { resources: { requests: { memory: '512Mi' } } } }))).toBe(512 * 1024 ** 2)
    expect(getCellFilterValue(withSpec(spec), 'vmMemory', 'virtualmachines')).toBe('2.00 GiB')
    const larger = withSpec({ domain: { memory: { guest: '10Gi' } } })
    expect(getKubeVirtSortValue(larger, 'vmMemory')).toBeGreaterThan(getKubeVirtSortValue(withSpec(spec), 'vmMemory') as number)
  })
})

describe('disks and networks', () => {
  const data = withSpec({
    domain: { devices: {
      disks: [
        { name: 'root', bootOrder: 1, disk: { bus: 'virtio' } },
        { name: 'iso', cdrom: { bus: 'sata' } },
        { name: 'init', disk: {} },
        { name: 'tray', cdrom: { bus: 'sata' } },
      ],
      interfaces: [{ name: 'default', masquerade: {} }, { name: 'storage', sriov: {} }],
    } },
    volumes: [
      { name: 'root', dataVolume: { name: 'db-root' } },
      { name: 'iso', persistentVolumeClaim: { claimName: 'installer' } },
      { name: 'init', cloudInitNoCloud: { userData: 'password: SENTINEL', networkDataSecretRef: { name: 'net' } } },
      { name: 'dump', memoryDump: { claimName: 'dumps' } },
      { name: 'future', somethingNew: {} },
    ],
    networks: [{ name: 'default', pod: {} }, { name: 'storage', multus: { networkName: 'infra/storage' } }],
  }, { volumeStatus: [{ name: 'root', target: 'vda' }], interfaces: [{ name: 'default', ipAddress: '10.0.0.5', mac: '02:00:00:00:00:01' }, { interfaceName: 'docker0', ipAddresses: ['172.17.0.1'] }] })

  it('joins each disk with what backs it', () => {
    expect(getKubeVirtDisks(data)).toEqual([
      { name: 'root', device: 'Disk, virtio', bootOrder: 1, target: 'vda', source: 'DataVolume', refs: [{ kind: 'DataVolume', name: 'db-root', group: 'cdi.kubevirt.io' }] },
      { name: 'iso', device: 'CD-ROM, sata', source: 'PersistentVolumeClaim', refs: [{ kind: 'PersistentVolumeClaim', name: 'installer' }] },
      { name: 'init', device: 'Disk', source: 'Cloud-init, partly set in the spec, and Secret', refs: [{ kind: 'Secret', name: 'net' }] },
      { name: 'tray', device: 'CD-ROM, sata', source: 'Empty' },
      { name: 'dump', source: 'Memory dump to PersistentVolumeClaim', refs: [{ kind: 'PersistentVolumeClaim', name: 'dumps' }] },
      { name: 'future', source: 'somethingNew' },
    ])
  })
  it('joins each network with its addresses', () => {
    expect(getKubeVirtNetworks(data)).toEqual([
      { name: 'default', network: 'Pod network', binding: 'masquerade', mac: '02:00:00:00:00:01', ips: ['10.0.0.5'] },
      { name: 'storage', network: 'infra/storage', binding: 'SR-IOV', ips: [] },
      { name: 'docker0', network: 'Reported by the guest agent', ips: ['172.17.0.1'] },
    ])
  })
  it.each([
    [{ ipAddress: '10.0.0.5' }, '10.0.0.5'],
    [{ ipAddresses: ['10.0.0.6', 'fd00::6'] }, '10.0.0.6'],
    [{ ipAddress: '10.0.0.7', ipAddresses: [''] }, '10.0.0.7'],
    [{}, ''],
  ])('shows the address of %j in the table', (reported, ip) => {
    const vmi = object('VirtualMachineInstance', { spec: { networks: [{ name: 'default', pod: {} }] }, status: { interfaces: [{ name: 'default', ...reported }] } })
    expect(getKubeVirtColumnValue(vmi, 'vmIP')).toBe(ip)
    expect(getKubeVirtNetworks(vmi)[0].ips[0] ?? '').toBe(ip)
  })
  it('never prints inline cloud-init', () => {
    const html = renderToStaticMarkup(<VirtualMachineRenderer data={data} />)
    expect(html).toContain('Cloud-init, partly set in the spec, and Secret')
    expect(html).not.toContain('SENTINEL')
  })
  it('links both Secrets of a cloud-init volume', () => {
    const both = withSpec({ volumes: [{ name: 'init', cloudInitNoCloud: { secretRef: { name: 'user' }, networkDataSecretRef: { name: 'net' } } }] })
    expect(getKubeVirtDisks(both)[0].refs?.map(r => r.name)).toEqual(['user', 'net'])
  })
  it('survives missing and malformed fields', () => {
    for (const parts of [
      {}, { spec: { template: null } },
      { spec: { dataVolumeTemplates: {}, template: { spec: { domain: null, volumes: {}, networks: 'x' } } }, status: { conditions: {}, startFailure: { consecutiveFailCount: '2' } } },
    ]) {
      expect(renderToStaticMarkup(<VirtualMachineRenderer data={object('VirtualMachine', parts)} />)).toContain('Not reported')
    }
    expect(renderToStaticMarkup(<VirtualMachineInstanceRenderer data={object('VirtualMachineInstance', { status: { conditions: {} } })} />)).toContain('Not reported')
    const odd = object('VirtualMachine', { status: { printableStatus: 'Starting', startFailure: { consecutiveFailCount: '2' } } })
    expect(getVirtualMachineStatus(odd).level).toBe('neutral')
    const oddFields = object('VirtualMachine', { status: { printableStatus: 'Stopped', conditions: [{ type: 'Failure', status: 'True', reason: {}, message: { error: 'x' } }] } })
    expect(getVirtualMachineStatus(oddFields)).toMatchObject({ reason: 'Failure', message: 'KubeVirt reports Failure' })
  })
})

describe('drawers', () => {
  it('shows why a VM is failing, and no banner for one stopped on purpose', () => {
    expect(renderToStaticMarkup(<VirtualMachineRenderer data={vm('missing PVC')} />)).toContain('PVC not found')
    const halted = renderToStaticMarkup(<VirtualMachineRenderer data={vm('halted')} />)
    expect(halted).toContain('Stopped')
    for (const alarm of ['failing', 'triangle-alert']) expect(halted).not.toContain(alarm)
    expect(renderToStaticMarkup(<VirtualMachineRenderer data={vm('restart required')} />)).toContain('Restart needed to apply spec changes')
  })
  it('does not treat a missing guest agent as a failure', () => {
    const html = renderToStaticMarkup(<VirtualMachineInstanceRenderer data={vmi('running')} />)
    expect(html).toContain('Not reported, needs the guest agent')
    expect(html).not.toContain('failing')
  })
})
