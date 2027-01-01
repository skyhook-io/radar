import { isApiGroup } from './resource-utils-cnpg'
import { healthColors, type StatusBadge } from './resource-utils'
import type { ConditionTone } from '../ui/drawer-components'
import { formatMemoryBytes, parseQuantity } from '../../utils/format'
import { pluralize } from '../../utils/pluralize'

export const KUBEVIRT_GROUP = 'kubevirt.io'

export const isVirtualMachine = (data: any): boolean => data?.kind === 'VirtualMachine' && isApiGroup(data.apiVersion, KUBEVIRT_GROUP)
export const isVirtualMachineInstance = (data: any): boolean => data?.kind === 'VirtualMachineInstance' && isApiGroup(data.apiVersion, KUBEVIRT_GROUP)

export interface KubeVirtStatus extends StatusBadge { reason?: string; message?: string }

function nonEmptyString(v: unknown): string | undefined {
  return typeof v === 'string' && v ? v : undefined
}

/** The object entries of a list; anything else is an empty list. */
export const objects = (v: unknown): any[] => Array.isArray(v) ? v.filter(item => item && typeof item === 'object') : []

const state = (text: string, level: StatusBadge['level']): KubeVirtStatus => ({ text, level, color: healthColors[level] })

const UNHEALTHY_REASONS = new Set([
  'CrashLoopBackOff', 'ErrImagePull', 'ImagePullBackOff', 'InvalidImageName',
  'ErrorPvcNotFound', 'FailedPvcNotFound', 'GuestFailed', 'PausedIOError',
])

const failing = (text: string, reason: string, message?: string): KubeVirtStatus =>
  ({ ...state(text, UNHEALTHY_REASONS.has(reason) ? 'unhealthy' : 'degraded'), reason, message: message || undefined })

interface Condition { status?: string; reason?: string; message?: string }

function condition(data: any, type: string): Condition {
  const c = objects(data?.status?.conditions).find(item => item.type === type)
  return { status: nonEmptyString(c?.status), reason: nonEmptyString(c?.reason), message: nonEmptyString(c?.message) }
}

// KubeVirt's own reason for a guest it couldn't sync is a sentence, not a token.
const syncReason = (reason?: string): string => reason && !reason.includes(' ') ? reason : 'GuestSyncFailed'

function refused(data: any, text: string): KubeVirtStatus | undefined {
  for (const type of ['Failure', 'ManualRecoveryRequired']) {
    const c = condition(data, type)
    if (c.status === 'True') return failing(text, c.reason || type, c.message || `KubeVirt reports ${type}`)
  }
  return undefined
}

function running(data: any, text: string): KubeVirtStatus {
  const refusal = refused(data, text)
  if (refusal) return refusal
  const sync = condition(data, 'Synchronized')
  if (sync.status === 'False') return failing(text, syncReason(sync.reason), sync.message)
  const ready = condition(data, 'Ready')
  if (ready.status === 'True') return state(text, 'healthy')
  if (ready.status !== 'False') return { ...state(text, 'unknown'), message: "KubeVirt hasn't reported whether the guest is ready" }
  return text === 'Migrating' || migrating(data) ? state(text, 'neutral') : failing(text, ready.reason || 'NotReady', ready.message)
}

// A VMI records a live migration beside its phase.
function migrating(data: any): boolean {
  const migration = data.status?.migrationState
  return !!nonEmptyString(migration?.startTimestamp) && !nonEmptyString(migration?.endTimestamp)
}

/** Kubelet's message when the pause is the only readiness gate that fails. Mirrors pkg/conditions. */
export const PAUSED_GATE_MESSAGE = 'the status of pod readiness gate "kubevirt.io/virtual-machine-unpaused" is not "True", but False'

function paused(data: any): KubeVirtStatus {
  const pause = condition(data, 'Paused')
  const refusal = pause.reason === 'PausedIOError' ? undefined : refused(data, 'Paused')
  if (refusal) return refusal
  if (pause.reason === 'PausedByMigrationMonitor') return state('Paused', 'neutral')
  if (pause.reason === 'PausedByUser') {
    const ready = condition(data, 'Ready')
    return ready.status === 'False' && ready.message !== PAUSED_GATE_MESSAGE
      ? failing('Paused', ready.reason || 'NotReady', ready.message)
      : state('Paused', 'neutral')
  }
  return failing('Paused', pause.reason || 'PausedUnknown', pause.message)
}

function blocked(data: any, text: string): KubeVirtStatus | undefined {
  const refusal = refused(data, text)
  if (refusal || text === 'Stopped' || text === 'Stopping') return refusal
  const sync = condition(data, 'Synchronized')
  if (sync.status === 'False') return failing(text, syncReason(sync.reason), sync.message)
  const scheduled = condition(data, 'PodScheduled')
  if (scheduled.status === 'False' && scheduled.reason === 'Unschedulable') return failing(text, scheduled.reason, scheduled.message)
  return undefined
}

function failedMessage(data: any): string | undefined {
  for (const type of ['Synchronized', 'PodScheduled']) {
    const c = condition(data, type)
    if (c.status === 'False' && c.message) return c.message
  }
  return undefined
}

function startFailures(data: any): number {
  const n = data.status?.startFailure?.consecutiveFailCount
  return Number.isInteger(n) ? n : 0
}

function startFailureMessage(data: any): string {
  const n = startFailures(data)
  const message = n > 1 ? `The guest failed to start ${n} times in a row; KubeVirt keeps retrying` : 'The guest failed to start; KubeVirt keeps retrying'
  const cause = failedMessage(data)
  return cause ? `${message}. Last error: ${cause}` : message
}

/**
 * A VM's status: KubeVirt's own printableStatus, plus the failures it leaves
 * out. Stopped, starting and stopping VMs aren't ready by design. Mirrors
 * VirtualMachine in pkg/kubevirt; both run over pkg/kubevirt/testdata/status.json.
 */
export function getVirtualMachineStatus(data: any): KubeVirtStatus {
  if (data?.metadata?.deletionTimestamp) return state('Terminating', 'neutral')
  const text = nonEmptyString(data?.status?.printableStatus)
  if (!text) return state('Not reported', 'unknown')
  switch (text) {
    case 'Running':
    case 'Migrating': return running(data, text)
    case 'Paused': return paused(data)
    case 'Unknown': return failing(text, 'GuestStateUnknown', "KubeVirt can't get the state of this virtual machine")
    case 'CrashLoopBackOff': return failing(text, text, startFailureMessage(data))
    case 'DataVolumeError': return failing(text, text, 'A DataVolume this virtual machine uses reports an error')
  }
  if (text.startsWith('Err') || text.endsWith('BackOff')) return failing(text, text, failedMessage(data))
  if (text === 'Starting' && startFailures(data) > 0) return failing(text, 'CrashLoopBackOff', startFailureMessage(data))
  return blocked(data, text) ?? state(text, 'neutral')
}

/** A VMI's phase with its conditions. Mirrors VirtualMachineInstance in pkg/kubevirt. */
export function getVirtualMachineInstanceStatus(data: any): KubeVirtStatus {
  if (data?.metadata?.deletionTimestamp) return state('Terminating', 'neutral')
  const phase = nonEmptyString(data?.status?.phase)
  if (!phase) return state('Not reported', 'unknown')
  switch (phase) {
    case 'Running': return condition(data, 'Paused').status === 'True' ? paused(data) : running(data, phase)
    case 'Succeeded': return state(phase, 'neutral')
    case 'Failed': return failing(phase, 'GuestFailed', failedMessage(data) ?? 'The instance failed; KubeVirt reported no details')
    case 'Unknown': return failing(phase, 'GuestStateUnknown', "KubeVirt can't get the state of this virtual machine instance")
  }
  return blocked(data, phase) ?? state(phase, 'neutral')
}

/** The status of a VM or VMI; undefined for any other object. */
export function getKubeVirtStatus(data: any): KubeVirtStatus | undefined {
  if (isVirtualMachine(data)) return getVirtualMachineStatus(data)
  return isVirtualMachineInstance(data) ? getVirtualMachineInstanceStatus(data) : undefined
}

export const isKubeVirtFailing = (status: KubeVirtStatus): boolean => status.level === 'degraded' || status.level === 'unhealthy'

/** Why the VM or VMI reads as it does, for the status tooltip. */
export function getKubeVirtStatusReason(status: KubeVirtStatus): string | undefined {
  return status.reason && status.reason !== status.text
    ? [status.reason, status.message].filter(Boolean).join(': ')
    : status.message
}

/** A condition is a failure only when the status it feeds is one: Ready is False on every stopped VM. */
export function getKubeVirtConditionTone(status: KubeVirtStatus, cond: any): ConditionTone {
  const problem: ConditionTone = status.level === 'unhealthy' ? 'fail' : status.level === 'degraded' ? 'warning' : 'neutral'
  if (cond.type === 'Ready' && cond.status === 'False' && (status.text === 'Stopped' || status.text === 'Stopping')) return 'neutral'
  switch (cond.type) {
    case 'Failure':
    case 'ManualRecoveryRequired':
      return cond.status === 'True' ? problem : 'neutral'
    case 'Paused':
      return cond.status === 'True' && cond.reason === status.reason ? problem : 'neutral'
    case 'RestartRequired':
      return cond.status === 'True' ? 'warning' : 'neutral'
    case 'Ready':
    case 'Synchronized':
    case 'PodScheduled':
      return cond.status === 'True' ? 'ok' : cond.status === 'False' ? problem : 'unknown'
    default:
      return cond.status === 'True' ? 'ok' : 'neutral'
  }
}

/** spec.running is the older form of Always and Halted. Mirrors RunStrategy in pkg/kubevirt. */
export function getVMRunStrategy(data: any): string | undefined {
  const on = data?.spec?.running
  return nonEmptyString(data?.spec?.runStrategy) ?? (on === true ? 'Always' : on === false ? 'Halted' : undefined)
}

/** The guest's spec: the VMI's own, or the template a VM creates it from. */
export function getVMISpec(data: any): any {
  return (isVirtualMachine(data) ? data.spec?.template?.spec : data?.spec) ?? {}
}

const count = (v: unknown): number => Number.isInteger(v) && (v as number) > 0 ? (v as number) : 1

export interface KubeVirtCPU { vcpus: number; topology?: string }

/**
 * vCPUs the guest gets: what it runs with when KubeVirt reports it, else the
 * configured topology, else the CPU request or limit rounded up, else KubeVirt's
 * default of one. Undefined when an instancetype sets it.
 */
export function getKubeVirtCPU(data: any): KubeVirtCPU | undefined {
  const spec = getVMISpec(data)
  const topology = data?.status?.currentCPUTopology ?? spec.domain?.cpu
  if (topology && (topology.sockets || topology.cores || topology.threads)) {
    const [sockets, cores, threads] = [count(topology.sockets), count(topology.cores), count(topology.threads)]
    return { vcpus: sockets * cores * threads, topology: [pluralize(sockets, 'socket'), pluralize(cores, 'core'), pluralize(threads, 'thread')].join(', ') }
  }
  if (data?.spec?.instancetype) return undefined
  const resources = spec.domain?.resources
  const cores = parseQuantity(resources?.limits?.cpu) ?? parseQuantity(resources?.requests?.cpu)
  return { vcpus: Math.max(1, Math.ceil(cores ?? 1)) }
}

/** Guest memory in bytes, current where KubeVirt reports it. Undefined when nothing on the object sets it. */
export function getKubeVirtMemory(data: any): number | undefined {
  const domain = getVMISpec(data).domain
  for (const quantity of [data?.status?.memory?.guestCurrent, domain?.memory?.guest, domain?.resources?.requests?.memory, domain?.resources?.limits?.memory]) {
    const bytes = parseQuantity(quantity)
    if (bytes) return bytes
  }
  return undefined
}

export interface KubeVirtRef { kind: string; name: string; group?: string }

export interface KubeVirtDisk {
  name: string
  /** "Disk", "CD-ROM", "LUN" or "Filesystem", with the bus; undefined when no device uses the volume. */
  device?: string
  bootOrder?: number
  /** What backs the disk, without any inline content. */
  source: string
  refs?: KubeVirtRef[]
  /** The name the guest sees, such as vda. */
  target?: string
}

type Source = Pick<KubeVirtDisk, 'source' | 'refs'>

const named = (source: string, kind: string, name: unknown, group?: string): Source => {
  const n = nonEmptyString(name)
  return n ? { source, refs: [{ kind, name: n, group }] } : { source }
}

function cloudInitSource(type: string, source: any): Source {
  const secrets = [...new Set([source.secretRef?.name, source.networkDataSecretRef?.name].filter(nonEmptyString))]
  const inline = ['userData', 'userDataBase64', 'networkData', 'networkDataBase64'].some(field => source[field])
  if (secrets.length > 0) return { source: inline ? `${type}, partly set in the spec, and Secret` : `${type} from Secret`, refs: secrets.map(name => ({ kind: 'Secret', name })) }
  return { source: inline ? `${type}, set in the spec` : type }
}

function volumeSource(volume: any): Source {
  if (volume.persistentVolumeClaim) return named('PersistentVolumeClaim', 'PersistentVolumeClaim', volume.persistentVolumeClaim.claimName)
  if (volume.dataVolume) return named('DataVolume', 'DataVolume', volume.dataVolume.name, 'cdi.kubevirt.io')
  if (volume.ephemeral) return named('Temporary copy of PersistentVolumeClaim', 'PersistentVolumeClaim', volume.ephemeral.persistentVolumeClaim?.claimName)
  if (volume.memoryDump) return named('Memory dump to PersistentVolumeClaim', 'PersistentVolumeClaim', volume.memoryDump.claimName)
  if (volume.containerDisk) return { source: `Container disk ${volume.containerDisk.image ?? ''}`.trim() }
  if (volume.cloudInitNoCloud) return cloudInitSource('Cloud-init', volume.cloudInitNoCloud)
  if (volume.cloudInitConfigDrive) return cloudInitSource('Cloud-init config drive', volume.cloudInitConfigDrive)
  if (volume.sysprep) {
    return volume.sysprep.secret ? named('Sysprep from Secret', 'Secret', volume.sysprep.secret.name) : named('Sysprep from ConfigMap', 'ConfigMap', volume.sysprep.configMap?.name)
  }
  if (volume.configMap) return named('ConfigMap', 'ConfigMap', volume.configMap.name)
  if (volume.secret) return named('Secret', 'Secret', volume.secret.secretName)
  if (volume.serviceAccount) return named('ServiceAccount token', 'ServiceAccount', volume.serviceAccount.serviceAccountName)
  if (volume.emptyDisk) return { source: ['Empty disk, deleted with the instance', volume.emptyDisk.capacity].filter(Boolean).join(', ') }
  if (volume.hostDisk) return { source: `Host disk ${volume.hostDisk.path ?? ''}`.trim() }
  if (volume.downwardAPI) return { source: 'Downward API' }
  if (volume.downwardMetrics) return { source: 'Host metrics' }
  return { source: Object.keys(volume).find(key => key !== 'name') ?? 'No source set' }
}

/** Every disk and volume of the guest, joined by name. */
export function getKubeVirtDisks(data: any): KubeVirtDisk[] {
  const spec = getVMISpec(data)
  const targets = new Map(objects(data?.status?.volumeStatus).map(v => [v.name, nonEmptyString(v.target)]))
  const volumes = new Map(objects(spec.volumes).map(v => [v.name, v]))
  const devices = [
    ...objects(spec.domain?.devices?.disks).map(disk => {
      const [type, device] = disk.cdrom ? ['CD-ROM', disk.cdrom] : disk.lun ? ['LUN', disk.lun] : ['Disk', disk.disk]
      return { name: disk.name, bootOrder: disk.bootOrder, device: device?.bus ? `${type}, ${device.bus}` : type }
    }),
    ...objects(spec.domain?.devices?.filesystems).map(fs => ({ name: fs.name, bootOrder: undefined, device: 'Filesystem' })),
  ]
  const attached = new Set(devices.map(d => d.name))
  return [
    ...devices.map(d => ({ ...d, target: targets.get(d.name), ...(volumes.has(d.name) ? volumeSource(volumes.get(d.name)) : { source: 'Empty' }) })),
    ...[...volumes.values()].filter(v => !attached.has(v.name)).map(v => ({ name: v.name, target: targets.get(v.name), ...volumeSource(v) })),
  ]
}

export interface KubeVirtNetwork {
  name: string
  network: string
  /** How the guest is connected: masquerade, bridge, sriov or a plugin's name. */
  binding?: string
  model?: string
  mac?: string
  ips: string[]
}

const BINDINGS: [string, string][] = [['masquerade', 'masquerade'], ['bridge', 'bridge'], ['sriov', 'SR-IOV'], ['passtBinding', 'passt'], ['passt', 'passt'], ['macvtap', 'macvtap'], ['slirp', 'slirp']]

const interfaceIPs = (i: any): string[] => (Array.isArray(i?.ipAddresses) && i.ipAddresses.some(nonEmptyString) ? i.ipAddresses : [i?.ipAddress]).filter(nonEmptyString)

/** Configured networks with the addresses the running guest has, then interfaces only the guest agent reports. */
export function getKubeVirtNetworks(data: any): KubeVirtNetwork[] {
  const spec = getVMISpec(data)
  const interfaces = new Map(objects(spec.domain?.devices?.interfaces).map(i => [i.name, i]))
  const reported = objects(data?.status?.interfaces)
  const configured = objects(spec.networks).map(network => {
    const iface = interfaces.get(network.name)
    const live = reported.find(i => i.name === network.name)
    return {
      name: network.name,
      network: network.pod ? 'Pod network' : network.multus?.networkName ?? (network.resourceClaim ? 'Device from a ResourceClaim' : 'Not specified'),
      binding: iface?.binding?.name ?? BINDINGS.find(([key]) => iface?.[key])?.[1],
      model: nonEmptyString(iface?.model),
      mac: nonEmptyString(live?.mac) ?? nonEmptyString(iface?.macAddress),
      ips: interfaceIPs(live),
    }
  })
  const known = new Set(configured.map(n => n.name))
  return [
    ...configured,
    ...reported.filter(i => !known.has(i.name)).map(i => ({
      name: i.interfaceName || i.name || i.mac || 'Unnamed', network: i.name ? 'Not in the spec' : 'Reported by the guest agent', mac: nonEmptyString(i.mac), ips: interfaceIPs(i),
    })),
  ]
}

/** The guest's OS, which only KubeVirt's guest agent reports. */
export function getGuestOS(data: any): string | undefined {
  const os = data?.status?.guestOSInfo
  return nonEmptyString(os?.prettyName) ?? nonEmptyString([os?.name, os?.version].filter(Boolean).join(' '))
}

export function getKubeVirtColumnValue(data: any, column: string): string | undefined {
  const status = getKubeVirtStatus(data)
  if (!status) return undefined
  switch (column) {
    case 'status': return status.text
    case 'vmRunStrategy': return getVMRunStrategy(data) ?? ''
    case 'vmInstancetype': return nonEmptyString(data.spec?.instancetype?.name) ?? ''
    case 'vmCPU': return getKubeVirtCPU(data)?.vcpus.toString() ?? ''
    case 'vmMemory': {
      const bytes = getKubeVirtMemory(data)
      return bytes ? formatMemoryBytes(bytes) : ''
    }
    case 'vmMessage': return isKubeVirtFailing(status) ? status.message ?? status.reason ?? '' : ''
    case 'vmNode': return nonEmptyString(data.status?.nodeName) ?? ''
    case 'vmIP': return interfaceIPs(objects(data.status?.interfaces)[0])[0] ?? ''
    case 'vmGuestOS': return getGuestOS(data) ?? ''
    default: return undefined
  }
}

/** Numeric sort keys; -1 sorts unreported values first. */
export function getKubeVirtSortValue(data: any, column: string): string | number | undefined {
  if (isVirtualMachine(data) || isVirtualMachineInstance(data)) {
    if (column === 'vmCPU') return getKubeVirtCPU(data)?.vcpus ?? -1
    if (column === 'vmMemory') return getKubeVirtMemory(data) ?? -1
  }
  return getKubeVirtColumnValue(data, column)
}
