// Mirror of pkg/health/node_faults.go: node conditions known health monitors
// write, with the status that means the fault. Both sides are checked against
// pkg/health/testdata/node_faults.json.

export interface NodeFaultCondition {
  type: string
  faultStatus: 'True' | 'False'
  level: 'unhealthy' | 'degraded'
}

const nvsentinel = (type: string): NodeFaultCondition => ({ type, faultStatus: 'True', level: 'unhealthy' })

export const NODE_FAULT_CONDITIONS: NodeFaultCondition[] = [
  ...['GpuMemWatch', 'GpuPcieWatch', 'GpuNvlinkWatch', 'GpuInforomWatch', 'GpuThermalWatch', 'GpuPowerWatch', 'GpuSmWatch', 'GpuPmuWatch', 'GpuMcuWatch', 'GpuDriverWatch', 'GpuNvswitchFatalWatch', 'SysLogsXIDError', 'SysLogsSXIDError', 'SysLogsGPUFallenOff'].map(nvsentinel),
  { type: 'AcceleratedHardwareReady', faultStatus: 'False', level: 'unhealthy' },
  { type: 'GPUMissing', faultStatus: 'True', level: 'unhealthy' },
  { type: 'XIDErrors', faultStatus: 'True', level: 'unhealthy' },
  { type: 'XIDError', faultStatus: 'True', level: 'unhealthy' },
  { type: 'NVLinkStatusInactive', faultStatus: 'True', level: 'degraded' },
  { type: 'NVLinkDown', faultStatus: 'True', level: 'degraded' },
  { type: 'KernelDeadlock', faultStatus: 'True', level: 'unhealthy' },
  { type: 'ReadonlyFilesystem', faultStatus: 'True', level: 'unhealthy' },
]

// Tone of a known fault condition: its fault status takes the table's level,
// the opposite status is healthy. Unknown statuses and unlisted conditions
// return undefined so callers keep their default rendering.
export function getNodeFaultConditionTone(cond: { type?: string; status?: string }): 'fail' | 'warning' | 'ok' | undefined {
  const row = NODE_FAULT_CONDITIONS.find((r) => r.type === cond.type)
  if (!row || (cond.status !== 'True' && cond.status !== 'False')) return undefined
  if (cond.status !== row.faultStatus) return 'ok'
  return row.level === 'degraded' ? 'warning' : 'fail'
}

// Mirror of quarantinedByNVSentinel in internal/k8s/detect_node.go: NVSentinel
// holds the node in quarantine (by cordon, taint or both) and its node-drainer
// owns the evacuation. An empty or "[]" value is no quarantine, and a dry run
// neither cordons nor drains.
export function nvsentinelQuarantineActive(annotations: Record<string, string> | undefined): boolean {
  const v = (annotations?.quarantineHealthEvent ?? '').trim()
  return v !== '' && v !== '[]' && annotations?.quarantineHealthEventDryRun !== 'True'
}
