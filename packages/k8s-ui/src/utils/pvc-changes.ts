import { parseQuantity } from './format'
import { resourceQuantitiesEqual } from './pod-resize'

export interface PVCChange {
  label: string
  severity: 'error' | 'warning' | 'info' | 'neutral'
  note?: string
  /** The condition reporting this change's current failure. Any other error condition on the claim is left over from an earlier attempt. */
  failure?: any
}

export interface PVCResize extends PVCChange {
  /** The size being worked towards, when it is not the requested one. */
  target?: string
}

// Issues applies the same rules for which error is current (pvcErrorIsCurrent in
// internal/k8s/detect.go). internal/k8s/testdata/pvc_changes.json holds the cases for both.

const SEE_ERROR = 'The full error is under Conditions.'
const RETRYING = 'Kubernetes keeps retrying, so this may clear on its own once the cause is gone.'

function activeCondition(pvc: any, type: string): any {
  const conditions = pvc?.status?.conditions
  return Array.isArray(conditions) ? conditions.find((c: any) => c?.type === type && c.status === 'True') : undefined
}

/** Whether the first size is known to be larger than the second. */
function exceedsSize(size?: string, other?: string): boolean {
  const bytes = parseQuantity(size)
  const otherBytes = parseQuantity(other)
  return bytes !== null && otherBytes !== null && bytes > otherBytes
}

/** Where a claim's volume expansion stands, or undefined when none is under way. */
export function getPVCResize(pvc: any): PVCResize | undefined {
  const change = describeResize(pvc)
  const allocated = pvc?.status?.allocatedResources?.storage
  if (!change || !exceedsSize(allocated, pvc.status.capacity?.storage) || resourceQuantitiesEqual(allocated, pvc.spec?.resources?.requests?.storage)) return change
  return { ...change, target: allocated }
}

function describeResize(pvc: any): PVCChange | undefined {
  const status = pvc?.status
  const capacity = status?.capacity?.storage
  if (status?.phase !== 'Bound' || !capacity) return undefined

  const recordedStage: string | undefined = status.allocatedResourceStatuses?.storage
  const lastControllerError = activeCondition(pvc, 'ControllerResizeError')
  const lastNodeError = activeCondition(pvc, 'NodeResizeError')
  // After a node rejects a size, the driver is asked about it again and the stage
  // stays. FileSystemResizePending is renewed each time the driver accepts;
  // NodeResizeError keeps the time of its first failure, so it can't be compared.
  const refusedAgain = recordedStage === 'NodeResizeInfeasible' &&
    Date.parse(lastControllerError?.lastTransitionTime) > Date.parse(activeCondition(pvc, 'FileSystemResizePending')?.lastTransitionTime)
  // A controller error can outlive the controller stage.
  const controllerError = recordedStage?.startsWith('NodeResize') && !refusedAgain ? undefined : lastControllerError
  const nodeError = refusedAgain ? undefined : lastNodeError
  // A kubelet older than the API server finishes the resize but leaves its stage on the claim.
  const allocated = status.allocatedResources?.storage
  const finished = allocated && !exceedsSize(allocated, capacity) && !nodeError
  const stage = refusedAgain || finished ? undefined : recordedStage

  const sizeAdvice = `${SEE_ERROR} If it's about the size, lower the request, but keep it above ${capacity}.`
  const growing: PVCChange = { label: 'Growing the volume', severity: 'info', note: "If this lasts more than a few minutes, the claim's events may say why." }
  const waitingForNode: PVCChange = { label: 'Waiting for the node', severity: 'info', note: "Finishes once a running Pod uses this claim, usually within a minute or two. If it doesn't, start or restart the Pod." }
  const nodeFailed: PVCChange = { label: 'Failed on the node', severity: 'error', note: 'Pods may still see the old size. If this keeps failing, restart the Pod that uses this claim.', failure: nodeError }

  switch (stage) {
    case 'ControllerResizeInProgress':
      // The driver refusing with most codes leaves the stage in progress, so only the condition tells.
      return controllerError
        ? { label: 'Failed', severity: 'error', note: `${RETRYING} ${sizeAdvice}`, failure: controllerError }
        : growing
    case 'ControllerResizeInfeasible':
      return { label: 'Rejected by the storage driver', severity: 'error', note: sizeAdvice, failure: controllerError }
    case 'NodeResizePending':
      return nodeError ? nodeFailed : waitingForNode
    case 'NodeResizeInProgress':
      return nodeError ? nodeFailed : { label: 'Finishing on the node', severity: 'info' }
    case 'NodeResizeInfeasible':
      return { ...nodeFailed, label: 'Rejected on the node', note: `Pods may still see the old size. ${SEE_ERROR}` }
  }
  if (stage) {
    const failure = nodeError ?? controllerError
    return { label: stage, severity: failure ? 'error' : 'neutral', failure }
  }

  // Kubernetes before 1.32 reports no stage, only conditions.
  if (nodeError) return nodeFailed
  if (controllerError) return { label: 'Failed', severity: 'error', note: `${RETRYING} ${SEE_ERROR}`, failure: controllerError }
  if (activeCondition(pvc, 'FileSystemResizePending')) return waitingForNode
  if (activeCondition(pvc, 'Resizing')) return growing
  if (exceedsSize(pvc.spec?.resources?.requests?.storage, capacity)) {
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
    const earlier = target && target !== requested ? target : undefined
    // InvalidArgument on this attempt would have made the state Infeasible, so here it is left over.
    if (!error || error.reason === 'InvalidArgument') {
      return { label: 'Changing', severity: 'info', note: earlier && `Still changing to ${earlier}, requested earlier.` }
    }
    return {
      label: 'Change failed',
      severity: 'error',
      note: `${earlier ? `This is the earlier change to ${earlier}.` : RETRYING} The last recorded error is under Conditions.`,
      failure: error,
    }
  }
  if (state && state !== 'Pending' && state !== 'Infeasible') {
    return { label: String(state), severity: error ? 'error' : 'neutral', failure: error }
  }
  if (!requested) {
    if (!state || !error) return undefined
    return { label: 'Change cancelled', severity: 'neutral', note: 'The request was removed. The error under Conditions is an old one.' }
  }
  if (state === 'Infeasible' && target === requested) {
    const instead = !current ? ', or clear the class on this claim' : current !== requested ? `, or go back to ${current}` : ''
    return { label: 'Rejected by the storage driver', severity: 'error', note: `Choose another class${instead}.`, failure: error }
  }
  if (requested === current) return undefined
  if (state === 'Pending') {
    return { label: "Can't start yet", severity: 'warning', note: `Usually this means no VolumeAttributesClass named ${requested} exists. Create it or fix the name.` }
  }
  return { label: 'Not started', severity: 'neutral', note: 'No storage controller has picked this up yet. If that lasts more than a few minutes, the storage driver may not support changing classes.' }
}
