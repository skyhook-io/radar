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

// Mirror of NVSentinelQuarantineActive in pkg/health/node_faults.go: NVSentinel
// holds the node in quarantine (by cordon, taint or both). An empty or "[]"
// value is no quarantine, and a dry run neither cordons nor drains.
export function nvsentinelQuarantineActive(annotations: Record<string, string> | undefined): boolean {
  const v = (annotations?.quarantineHealthEvent ?? '').trim()
  return v !== '' && v !== '[]' && annotations?.quarantineHealthEventDryRun !== 'True'
}

// Whether NVSentinel's node-drainer currently owns evacuation for this node.
// When dgxc.nvidia.com/nvsentinel-state is drain-failed (terminal) or
// drain-stopped (halted by a rule set), NVSentinel is no longer draining the
// node and its runbook expects manual draining.
export function nvsentinelDrainOwned(
  annotations: Record<string, string> | undefined,
  labels?: Record<string, string>,
): boolean {
  if (!nvsentinelQuarantineActive(annotations)) return false
  const state = (labels?.['dgxc.nvidia.com/nvsentinel-state'] ?? '').trim()
  return state !== 'drain-failed' && state !== 'drain-stopped'
}
