import { parseQuantity } from './format'

export interface PVCChange {
  label: string
  severity: 'error' | 'warning' | 'info' | 'neutral'
  note?: string
  /** The condition reporting this change's current failure. Any other error condition on the claim is left over from an earlier attempt. */
  failure?: any
}

// Issues applies the same rules for which error is current (pvcErrorIsCurrent in
// internal/k8s/detect.go). internal/k8s/testdata/pvc_changes.json holds the cases for both.

function activeCondition(pvc: any, type: string): any {
  const conditions = pvc?.status?.conditions
  return Array.isArray(conditions) ? conditions.find((c: any) => c?.type === type && c.status === 'True') : undefined
}

/** Where a claim's volume expansion stands, or undefined when none is under way. */
export function getPVCResize(pvc: any): PVCChange | undefined {
  const status = pvc?.status
  const capacity = status?.capacity?.storage
  if (status?.phase !== 'Bound' || !capacity) return undefined

  const controllerError = activeCondition(pvc, 'ControllerResizeError')
  const nodeError = activeCondition(pvc, 'NodeResizeError')
  const growing: PVCChange = { label: 'Growing the volume', severity: 'info' }
  const waitingForNode: PVCChange = { label: 'Waiting for the node', severity: 'info', note: 'Finishes once a running Pod uses this claim, usually within a minute or two. If no Pod uses it, start one.' }
  const nodeFailed: PVCChange = { label: 'Failed on the node', severity: 'error', note: `Pods still see ${capacity}.`, failure: nodeError }

  const stage = status.allocatedResourceStatuses?.storage
  switch (stage) {
    case 'ControllerResizeInProgress':
      // The driver refusing with most codes leaves the stage in progress, so only the condition tells.
      return controllerError
        ? { label: 'Failed', severity: 'error', note: `This may clear on its own. If the size is the problem, lower the request, but keep it above ${capacity}.`, failure: controllerError }
        : growing
    case 'ControllerResizeInfeasible':
      return { label: 'Rejected by the storage driver', severity: 'error', note: `Lower the request to a size the driver accepts, but keep it above ${capacity}.`, failure: controllerError }
    // A controller error can outlive the controller stage, so node stages ignore it.
    case 'NodeResizePending':
      return nodeError ? nodeFailed : waitingForNode
    case 'NodeResizeInProgress':
      return nodeError ? nodeFailed : { label: 'Finishing on the node', severity: 'info' }
    case 'NodeResizeInfeasible':
      return { ...nodeFailed, label: 'Rejected on the node' }
  }
  if (stage) {
    const failure = nodeError ?? controllerError
    return { label: String(stage), severity: failure ? 'error' : 'neutral', failure }
  }

  // Kubernetes before 1.32 reports no stage, only conditions.
  if (nodeError) return nodeFailed
  if (controllerError) return { label: 'Failed', severity: 'error', failure: controllerError }
  if (activeCondition(pvc, 'FileSystemResizePending')) return waitingForNode
  if (activeCondition(pvc, 'Resizing')) return growing

  const requestedBytes = parseQuantity(pvc.spec?.resources?.requests?.storage)
  const capacityBytes = parseQuantity(capacity)
  if (requestedBytes !== null && capacityBytes !== null && requestedBytes > capacityBytes) {
    return { label: 'Not started', severity: 'neutral', note: "No storage controller has picked this up yet. If that lasts more than a few minutes, the storage driver may not support resizing. The claim's events may say why." }
  }
  return undefined
}

/** Where a claim's move to another VolumeAttributesClass stands, or undefined when none is under way. */
export function getPVCClassChange(pvc: any): PVCChange | undefined {
  const status = pvc?.status
  if (status?.phase !== 'Bound') return undefined

  const requested = pvc.spec?.volumeAttributesClassName || undefined
  const current = status.currentVolumeAttributesClassName || undefined
  const state = status.modifyVolumeStatus?.status
  const target = status.modifyVolumeStatus?.targetVolumeAttributesClassName || undefined
  const error = activeCondition(pvc, 'ModifyVolumeError')

  if (state === 'InProgress') {
    const finishesFirst = target && target !== requested ? `Kubernetes finishes the change to ${target} first.` : undefined
    // InvalidArgument on this attempt would have made the state Infeasible, so here it is left over.
    if (!error || error.reason === 'InvalidArgument') return { label: 'Changing', severity: 'info', note: finishesFirst }
    return { label: 'Failed', severity: 'error', note: finishesFirst ?? "This may clear on its own. If it doesn't, choose another class.", failure: error }
  }
  if (state && state !== 'Pending' && state !== 'Infeasible') {
    return { label: String(state), severity: error ? 'error' : 'neutral', failure: error }
  }
  if (!requested) {
    if (!state) return undefined
    // Pending leaves the target of an earlier attempt in place, so only Infeasible names the right class.
    const removed = state === 'Infeasible' && target ? `The request for ${target} was removed.` : 'The request was removed.'
    return { label: 'Cancelled', severity: 'neutral', note: `${removed} Nothing is changing now, even if an old error is still listed.` }
  }
  if (requested === current) return undefined
  if (state === 'Pending') {
    return { label: "Can't start yet", severity: 'warning', note: `Usually this means no VolumeAttributesClass named ${requested} exists. Create it or fix the name.` }
  }
  if (state === 'Infeasible' && target === requested) {
    return { label: 'Rejected by the storage driver', severity: 'error', note: current ? `Choose another class, or go back to ${current}.` : 'Choose another class, or remove this one.', failure: error }
  }
  return { label: 'Not started', severity: 'neutral', note: 'No storage controller has picked this up yet. The storage driver may not support changing classes.' }
}
