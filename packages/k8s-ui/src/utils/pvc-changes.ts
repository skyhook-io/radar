import { parseQuantity } from './format'

export interface PVCChange {
  label: string
  severity: 'error' | 'warning' | 'info' | 'neutral'
  note?: string
  /** The condition reporting this change's current failure. Any other error condition on the claim is left over from an earlier attempt. */
  failure?: any
}

// After these gRPC codes the driver may still be applying the change; after any other code it has stopped.
const UNCONFIRMED_CODES = new Set(['Canceled', 'DeadlineExceeded', 'Unavailable', 'ResourceExhausted', 'Aborted'])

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
  const canLower = `You can lower the request, but it must stay above ${capacity}.`
  const growing: PVCChange = { label: 'Growing the volume', severity: 'info' }
  const waitingForNode: PVCChange = { label: 'Waiting for the node', severity: 'info', note: 'The node finishes the resize while a Pod uses this claim. That can take a minute or two.' }
  const nodeFailed: PVCChange = { label: 'Failed on the node, retrying', severity: 'error', note: "Pods don't see the new size yet.", failure: nodeError }

  const stage = status.allocatedResourceStatuses?.storage
  switch (stage) {
    case 'ControllerResizeInProgress':
      // The driver refusing with most codes leaves the stage in progress, so only the condition tells.
      return controllerError
        ? { label: 'Failed, retrying', severity: 'error', note: canLower, failure: controllerError }
        : growing
    case 'ControllerResizeInfeasible':
      return { label: 'Rejected by the storage driver', severity: 'error', note: `Kubernetes tries again only every few minutes. ${canLower}`, failure: controllerError }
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
  if (activeCondition(pvc, 'FileSystemResizePending')) return waitingForNode
  if (controllerError) return { label: 'Failed, retrying', severity: 'error', failure: controllerError }
  if (activeCondition(pvc, 'Resizing')) return growing

  const requestedBytes = parseQuantity(pvc.spec?.resources?.requests?.storage)
  const capacityBytes = parseQuantity(capacity)
  if (requestedBytes !== null && capacityBytes !== null && requestedBytes > capacityBytes) {
    return { label: 'Not started', severity: 'neutral', note: "Nothing has reported starting this resize. The claim's events may say why." }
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
    if (UNCONFIRMED_CODES.has(error.reason)) {
      return {
        label: 'Not confirmed, retrying',
        severity: 'warning',
        note: ["The storage driver hasn't confirmed the change.", finishesFirst].filter(Boolean).join(' '),
        failure: error,
      }
    }
    // After a refusal Kubernetes drops the old target, unless no class is requested to replace it.
    return { label: 'Failed, retrying', severity: 'error', note: requested ? undefined : finishesFirst, failure: error }
  }
  if (state && state !== 'Pending' && state !== 'Infeasible') {
    return { label: String(state), severity: error ? 'error' : 'neutral', failure: error }
  }
  if (!requested) {
    if (!state) return undefined
    // Pending leaves the target of an earlier attempt in place, so only Infeasible names the right class.
    return { label: 'Cancelled', severity: 'neutral', note: state === 'Infeasible' && target ? `The request for ${target} was removed.` : 'The request was removed.' }
  }
  if (requested === current) return undefined
  if (state === 'Pending') {
    return { label: 'Waiting', severity: 'warning', note: `Kubernetes can't start yet, usually because no VolumeAttributesClass named ${requested} exists.` }
  }
  if (state === 'Infeasible' && target === requested) {
    return { label: 'Rejected by the storage driver', severity: 'error', note: 'Choose another class to continue.', failure: error }
  }
  return { label: 'Not started', severity: 'neutral', note: 'Nothing has reported starting this change. The storage driver may not support changing classes.' }
}
