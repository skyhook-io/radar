import { describe, expect, it } from 'vitest'
import { readFileSync } from 'node:fs'
import { fileURLToPath } from 'node:url'
import { getPVCClassChange, getPVCResize } from './pvc-changes'

const shared = JSON.parse(readFileSync(fileURLToPath(new URL('../../../../internal/k8s/testdata/pvc_changes.json', import.meta.url)), 'utf8'))

const on = (type: string, extra: Record<string, unknown> = {}) => ({ type, status: 'True', message: `${type} message`, ...extra })

function claim({ requested = '3Gi', capacity = '2Gi', stage, conditions, phase = 'Bound', ...status }: any = {}) {
  return {
    spec: { resources: { requests: { storage: requested } } },
    status: {
      phase,
      capacity: capacity ? { storage: capacity } : undefined,
      allocatedResourceStatuses: stage ? { storage: stage } : undefined,
      conditions,
      ...status,
    },
  }
}

describe('getPVCResize', () => {
  const controllerError = on('ControllerResizeError')
  const nodeError = on('NodeResizeError')
  const laterControllerError = on('ControllerResizeError', { lastTransitionTime: '2026-12-01T10:05:00Z' })

  it.each([
    ['controller working', { stage: 'ControllerResizeInProgress', conditions: [on('Resizing')] }, 'Growing the volume', 'info', undefined],
    ['controller working, conditions only', { conditions: [on('Resizing')] }, 'Growing the volume', 'info', undefined],
    ['controller failed and retrying', { stage: 'ControllerResizeInProgress', conditions: [on('Resizing'), controllerError] }, 'Failed', 'error', controllerError],
    ['controller failed, conditions only', { conditions: [on('Resizing'), controllerError] }, 'Failed', 'error', controllerError],
    ['driver rejected the size', { stage: 'ControllerResizeInfeasible', conditions: [controllerError] }, 'Rejected by the storage driver', 'error', controllerError],
    ['waiting for the node', { stage: 'NodeResizePending', conditions: [on('FileSystemResizePending')] }, 'Waiting for the node', 'info', undefined],
    ['waiting for the node, conditions only', { conditions: [on('FileSystemResizePending')] }, 'Waiting for the node', 'info', undefined],
    ['node working', { stage: 'NodeResizeInProgress' }, 'Finishing on the node', 'info', undefined],
    ['node failed and retrying', { stage: 'NodeResizeInProgress', conditions: [nodeError] }, 'Failed on the node', 'error', nodeError],
    ['node failed, retry not picked up yet', { stage: 'NodeResizePending', conditions: [nodeError] }, 'Failed on the node', 'error', nodeError],
    ['node failed, conditions only', { conditions: [nodeError] }, 'Failed on the node', 'error', nodeError],
    ['node rejected the size', { stage: 'NodeResizeInfeasible', conditions: [nodeError] }, 'Rejected on the node', 'error', nodeError],
    ['another node rejected a size the claim already has', { requested: '2Gi', stage: 'NodeResizeInfeasible', allocatedResources: { storage: '2Gi' }, conditions: [nodeError] }, 'Rejected on the node', 'error', nodeError],
    ['driver refused again after the node rejected the size', { stage: 'NodeResizeInfeasible', conditions: [on('FileSystemResizePending', { lastTransitionTime: '2026-12-01T10:00:00Z' }), nodeError, laterControllerError] }, 'Failed', 'error', laterControllerError],
    ['nothing reported', {}, 'Not started', 'neutral', undefined],
    ['a new request after a finished resize left its stage', { requested: '4Gi', stage: 'NodeResizePending', allocatedResources: { storage: '2Gi' } }, 'Not started', 'neutral', undefined],
    ['unknown stage', { stage: 'SomethingNew' }, 'SomethingNew', 'neutral', undefined],
    ['unknown stage with an error', { stage: 'SomethingNew', conditions: [controllerError] }, 'SomethingNew', 'error', controllerError],
  ])('%s', (_, input, label, severity, failure) => {
    const change = getPVCResize(claim(input))
    expect(change).toMatchObject({ label, severity })
    expect(change?.failure).toBe(failure)
  })

  it.each(['NodeResizePending', 'NodeResizeInProgress'])('treats a controller error as left over once the stage is %s', (stage) => {
    const change = getPVCResize(claim({ stage, conditions: [controllerError] }))
    expect(change?.severity).toBe('info')
    expect(change?.failure).toBeUndefined()
  })

  it('points to events while growing, because a driver that times out leaves nothing on the claim', () => {
    expect(getPVCResize(claim({ stage: 'ControllerResizeInProgress', conditions: [on('Resizing')] }))?.note).toContain('events')
  })

  it('says a failed resize is retried', () => {
    for (const stage of ['ControllerResizeInProgress', undefined]) {
      expect(getPVCResize(claim({ stage, conditions: [controllerError] }))?.note).toContain('Kubernetes keeps retrying')
    }
  })

  it('says how far the request can be lowered only when the controller stage failed', () => {
    expect(getPVCResize(claim({ stage: 'ControllerResizeInProgress', conditions: [controllerError] }))?.note).toContain('keep it above 2Gi')
    expect(getPVCResize(claim({ stage: 'ControllerResizeInfeasible', conditions: [controllerError] }))?.note).toContain('keep it above 2Gi')
    expect(getPVCResize(claim({ stage: 'NodeResizeInfeasible', conditions: [nodeError] }))?.note).not.toContain('keep it above')
  })

  it.each([
    ['same size in other units', { requested: '1024Mi', capacity: '1Gi' }],
    ['request below what was allocated', { requested: '15Gi', capacity: '20Gi', allocatedResources: { storage: '20Gi' } }],
    ['a stage left after the resize finished', { requested: '2Gi', stage: 'NodeResizePending', allocatedResources: { storage: '2Gi' } }],
    ['a controller stage left after the resize finished', { requested: '2Gi', stage: 'ControllerResizeInProgress', allocatedResources: { storage: '2Gi' } }],
    ['a stage and an old error left after the resize finished', { requested: '2Gi', stage: 'NodeResizePending', allocatedResources: { storage: '2Gi' }, conditions: [controllerError] }],
    ['no capacity yet', { capacity: null }],
    ['not bound', { phase: 'Pending', stage: 'ControllerResizeInProgress' }],
    ['unreadable request', { requested: 'lots' }],
    ['conditions that are not a list', { requested: '2Gi', conditions: { type: 'Resizing' } }],
    ['an error that is no longer true', { requested: '2Gi', conditions: [{ ...controllerError, status: 'False' }] }],
  ])('reports nothing for %s', (_, input) => {
    expect(getPVCResize(claim(input))).toBeUndefined()
  })
})

describe('getPVCClassChange', () => {
  const withClass = ({ requested, current, state, target, error, phase = 'Bound' }: any) => ({
    spec: { volumeAttributesClassName: requested },
    status: {
      phase,
      currentVolumeAttributesClassName: current,
      modifyVolumeStatus: state ? { status: state, targetVolumeAttributesClassName: target } : undefined,
      conditions: error ? [on('ModifyVolumeError', { reason: error === true ? undefined : error })] : undefined,
    },
  })

  it.each([
    ['class not found', { requested: 'gold', state: 'Pending' }, "Can't start yet", 'warning', 'no VolumeAttributesClass named gold exists'],
    ['class not found after another attempt', { requested: 'gold', state: 'Pending', target: 'bad', error: 'InvalidArgument' }, "Can't start yet", 'warning', 'named gold'],
    ['running', { requested: 'gold', state: 'InProgress', target: 'gold' }, 'Changing', 'info', undefined],
    ['running towards an earlier request', { requested: 'gold', state: 'InProgress', target: 'silver' }, 'Changing', 'info', 'Still changing to silver'],
    ['running after a rejected class', { requested: 'gold', state: 'InProgress', target: 'gold', error: 'InvalidArgument' }, 'Changing', 'info', undefined],
    ['removed while running', { state: 'InProgress', target: 'silver' }, 'Changing', 'info', 'Still changing to silver'],
    ['failed towards an earlier request', { requested: 'gold', state: 'InProgress', target: 'silver', error: 'Unavailable' }, 'Change failed', 'error', 'earlier change to silver'],
    ['failed', { requested: 'gold', state: 'InProgress', target: 'gold', error: 'Internal' }, 'Change failed', 'error', 'The last recorded error is under Conditions.'],
    ['failed, no code reported', { requested: 'gold', state: 'InProgress', target: 'gold', error: true }, 'Change failed', 'error', 'Kubernetes keeps retrying'],
    ['failed after the class was removed', { state: 'InProgress', target: 'silver', error: 'Internal' }, 'Change failed', 'error', 'earlier change to silver'],
    ['rejected', { requested: 'bad', state: 'Infeasible', target: 'bad', error: 'InvalidArgument' }, 'Rejected by the storage driver', 'error', 'clear the class on this claim'],
    ['the class in use is rejected', { requested: 'gold', current: 'gold', state: 'Infeasible', target: 'gold', error: 'InvalidArgument' }, 'Rejected by the storage driver', 'error', 'Choose another class.'],
    ['rejected while another class is in use', { requested: 'bad', current: 'gold', state: 'Infeasible', target: 'bad', error: 'InvalidArgument' }, 'Rejected by the storage driver', 'error', 'go back to gold'],
    ['removed after a rejection', { state: 'Infeasible', target: 'bad', error: 'InvalidArgument' }, 'Change cancelled', 'neutral', 'is an old one'],
    ['removed while waiting, after a rejection', { state: 'Pending', target: 'bad', error: 'InvalidArgument' }, 'Change cancelled', 'neutral', 'is an old one'],
    ['another class chosen after a rejection', { requested: 'gold', state: 'Infeasible', target: 'bad', error: 'InvalidArgument' }, 'Not started', 'neutral', 'may not support'],
    ['nothing reported', { requested: 'gold', current: 'silver' }, 'Not started', 'neutral', 'may not support'],
    ['unknown state', { requested: 'gold', state: 'SomethingNew' }, 'SomethingNew', 'neutral', undefined],
  ])('%s', (_, input, label, severity, note) => {
    const change = getPVCClassChange(withClass(input))
    expect(change).toMatchObject({ label, severity })
    if (note) expect(change?.note).toContain(note)
    else expect(change?.note).toBeUndefined()
    expect(Boolean(change?.failure)).toBe(severity === 'error')
  })

  it.each([
    ['no class at all', {}],
    ['empty class names', { requested: '', current: '' }],
    ['the requested class is current', { requested: 'gold', current: 'gold' }],
    ['a request removed before anything failed', { state: 'Pending' }],
    ['a claim that is not bound', { requested: 'gold', phase: 'Pending' }],
  ])('reports nothing for %s', (_, input) => {
    expect(getPVCClassChange(withClass(input))).toBeUndefined()
  })
})

it.each(shared.cases as any[])('names the same current failure as Issues: $name', ({ claim: pvc, failing }) => {
  const failures = [getPVCResize(pvc), getPVCClassChange(pvc)].map((change) => change?.failure?.type).filter(Boolean)
  expect(failures).toEqual(failing ? [failing] : [])
})
