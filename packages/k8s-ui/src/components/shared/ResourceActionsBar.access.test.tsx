// @vitest-environment jsdom
import { act } from 'react'
import { createRoot } from 'react-dom/client'
import { describe, expect, it, vi } from 'vitest'
import { ResourceActionsBar } from './ResourceActionsBar'
import type { AccessReason, DeleteAccess } from '../../types'

;(globalThis as { IS_REACT_ACT_ENVIRONMENT?: boolean }).IS_REACT_ACT_ENVIRONMENT = true

function mount(props: { kind?: string; namespace?: string; deleteAccess?: DeleteAccess; capabilityReasons?: Record<string, AccessReason>; extra?: Record<string, unknown>; data?: unknown }) {
  const container = document.createElement('div')
  document.body.appendChild(container)
  const root = createRoot(container)
  const kind = props.kind ?? 'deployments'
  const data = props.data ?? (kind === 'namespaces'
    ? { apiVersion: 'v1', kind: 'Namespace', metadata: { name: 'shop' } }
    : { apiVersion: 'apps/v1', kind: 'Deployment', metadata: { name: 'web', namespace: 'shop', uid: 'u1' }, spec: {} })
  act(() => {
    root.render(
      <ResourceActionsBar
        resource={{ kind, name: kind === 'namespaces' ? 'shop' : 'web', namespace: props.namespace ?? (kind === 'namespaces' ? '' : 'shop') }}
        data={data}
        onDelete={vi.fn()}
        onRestart={vi.fn()}
        deleteAccess={props.deleteAccess}
        capabilityReasons={props.capabilityReasons}
        {...props.extra}
      />,
    )
  })
  const cleanup = () => { act(() => root.unmount()); container.remove() }
  return { container, cleanup }
}

function deleteButton(container: HTMLElement) {
  return container.querySelector<HTMLButtonElement>('button[aria-label^="Delete"], button[aria-label^="Can\'t delete"]')!
}

describe('Delete gating', () => {
  it('stays enabled without an answer (older Radar)', () => {
    const { container, cleanup } = mount({})
    expect(deleteButton(container).disabled).toBe(false)
    cleanup()
  })

  it('stays enabled when the check could not decide', () => {
    const { container, cleanup } = mount({ deleteAccess: { delete: { allowed: null, reasonCode: 'check_failed' } } })
    expect(deleteButton(container).disabled).toBe(false)
    cleanup()
  })

  it('is disabled with the Radar reason for a namespace the ceiling refuses', () => {
    const { container, cleanup } = mount({ kind: 'namespaces', deleteAccess: { delete: { allowed: false, reasonCode: 'radar_ceiling' } } })
    const button = deleteButton(container)
    expect(button.disabled).toBe(true)
    expect(button.getAttribute('aria-label')).toBe("Can't delete: Not enabled for Radar on this cluster")
    cleanup()
  })

  it('is disabled for the user\'s own denial', () => {
    const { container, cleanup } = mount({ deleteAccess: { delete: { allowed: false } } })
    expect(deleteButton(container).getAttribute('aria-label')).toBe("Can't delete: You don't have permission")
    cleanup()
  })
})

describe('Force delete gating', () => {
  const denyPatch: DeleteAccess = { delete: { allowed: true }, forceDelete: { allowed: false, reasonCode: 'radar_ceiling' } }
  function forceCheckbox(finalizers?: string[]) {
    const data = { apiVersion: 'batch/v1', kind: 'Job', metadata: { name: 'web', namespace: 'shop', uid: 'u1', finalizers }, spec: {} }
    const { container, cleanup } = mount({ kind: 'jobs', deleteAccess: denyPatch, data })
    act(() => deleteButton(container).click())
    const label = Array.from(document.querySelectorAll('label')).find(l => l.textContent?.includes('Force delete'))!
    return { checkbox: label.querySelector('input')!, cleanup }
  }

  it('follows delete when the object has no finalizers to patch away', () => {
    const { checkbox, cleanup } = forceCheckbox()
    expect(checkbox.disabled).toBe(false)
    cleanup()
  })

  it('needs the force-delete answer when finalizers must be patched away', () => {
    const { checkbox, cleanup } = forceCheckbox(['example.com/cleanup'])
    expect(checkbox.disabled).toBe(true)
    cleanup()
  })
})

describe('Restart gating', () => {
  const restart = (c: HTMLElement) => [...c.querySelectorAll('button')].find(b => b.textContent?.includes('Restart'))!

  it('is disabled when the ceiling refuses the workload write', () => {
    const { container, cleanup } = mount({ capabilityReasons: { 'workloadWrites.deployments': 'radar_ceiling' } })
    expect(restart(container).disabled).toBe(true)
    cleanup()
  })

  it('keeps today\'s behaviour for the user\'s own denial', () => {
    const { container, cleanup } = mount({ capabilityReasons: { 'workloadWrites.deployments': 'user_denied' } })
    expect(restart(container).disabled).toBe(false)
    cleanup()
  })

  it('takes a per-action reason when the namespace allows the workload itself', () => {
    const data = { apiVersion: 'argoproj.io/v1alpha1', kind: 'Rollout', metadata: { name: 'web', namespace: 'shop', uid: 'u1' }, spec: {} }
    const { container, cleanup } = mount({ kind: 'rollouts', data, extra: { workloadActionAccess: { restart: { allowed: false, reason: 'radar_ceiling' } } } })
    expect(restart(container).disabled).toBe(true)
    expect(restart(container).getAttribute('aria-label')).toBe("Can't restart: Not enabled for Radar on this cluster")
    cleanup()
  })
})

describe('A Rollout whose actions write its workloadRef', () => {
  const button = (c: HTMLElement, text: string) => [...c.querySelectorAll('button')].find(b => b.textContent?.trim() === text)!
  const rollout = { apiVersion: 'argoproj.io/v1alpha1', kind: 'Rollout', metadata: { name: 'web', namespace: 'shop', uid: 'u1' }, spec: { workloadRef: { apiVersion: 'apps/v1', kind: 'Deployment', name: 'web' } } }
  const actions = { onLoadImages: vi.fn(), onSetImages: vi.fn(), onRollback: vi.fn(), revisions: [{ revision: 1 }, { revision: 2 }] }
  const rolloutsExcluded = { 'workloadWrites.rollouts': 'radar_ceiling' } as Record<string, AccessReason>

  it.each(['Set image', 'Rollback'])('enables %s the endpoint allows despite the Rollout ceiling denial', (label) => {
    const { container, cleanup } = mount({
      kind: 'rollouts',
      data: rollout,
      capabilityReasons: rolloutsExcluded,
      extra: { ...actions, workloadActionAccess: { setImage: { allowed: true }, rollback: { allowed: true }, restart: { allowed: false, reason: 'radar_ceiling' } } },
    })
    expect(button(container, label).disabled).toBe(false)
    expect(button(container, 'Restart').disabled).toBe(true)
    cleanup()
  })

  it.each([
    ['Set image', "Can't set image: Not enabled for Radar on this cluster"],
    ['Rollback', "Can't roll back: Not enabled for Radar on this cluster"],
  ])('disables %s the endpoint refuses even when the Rollout itself is allowed', (label, aria) => {
    const { container, cleanup } = mount({
      kind: 'rollouts',
      data: rollout,
      extra: { ...actions, workloadActionAccess: { setImage: { allowed: false, reason: 'radar_ceiling' }, rollback: { allowed: false, reason: 'radar_ceiling' } } },
    })
    expect(button(container, label).disabled).toBe(true)
    expect(button(container, label).getAttribute('aria-label')).toBe(aria)
    cleanup()
  })

  it('falls back to the Rollout ceiling denial without a verdict', () => {
    const { container, cleanup } = mount({ kind: 'rollouts', data: rollout, capabilityReasons: rolloutsExcluded, extra: actions })
    expect(button(container, 'Set image').disabled).toBe(true)
    cleanup()
  })
})

describe('Workload actions the ceiling refuses', () => {
  const button = (c: HTMLElement, text: string) => [...c.querySelectorAll('button')].find(b => b.textContent?.trim() === text)!
  const ceiling = { 'workloadWrites.deployments': 'radar_ceiling' } as Record<string, AccessReason>
  const deploymentActions = {
    onLoadImages: vi.fn(),
    onSetImages: vi.fn(),
    onPauseDeployment: vi.fn(),
    onResumeDeployment: vi.fn(),
    onRollback: vi.fn(),
    revisions: [{ revision: 1 }, { revision: 2 }],
  }

  it.each([
    ['Restart', "Can't restart: Not enabled for Radar on this cluster"],
    ['Set image', "Can't set image: Not enabled for Radar on this cluster"],
    ['Pause rollout', "Can't pause rollout: Not enabled for Radar on this cluster"],
    ['Rollback', "Can't roll back: Not enabled for Radar on this cluster"],
  ])('disables %s with the reason', (label, aria) => {
    const { container, cleanup } = mount({ capabilityReasons: ceiling, extra: deploymentActions })
    const b = button(container, label)
    expect(b.disabled).toBe(true)
    expect(b.getAttribute('aria-label')).toBe(aria)
    cleanup()
  })

  it.each(['Set image', 'Pause rollout', 'Rollback'])('leaves %s enabled for the user\'s own denial', (label) => {
    const { container, cleanup } = mount({ capabilityReasons: { 'workloadWrites.deployments': 'user_denied' }, extra: deploymentActions })
    expect(button(container, label).disabled).toBe(false)
    cleanup()
  })

  it('disables CronJob Trigger and Suspend with their own reasons', () => {
    const cronJob = { apiVersion: 'batch/v1', kind: 'CronJob', metadata: { name: 'nightly', namespace: 'shop' }, spec: { schedule: '@daily' } }
    const { container, cleanup } = mount({
      kind: 'cronjobs',
      data: cronJob,
      capabilityReasons: { 'workloadWrites.createJobs': 'radar_ceiling' },
      extra: { onTriggerCronJob: vi.fn(), onSuspendCronJob: vi.fn(), onResumeCronJob: vi.fn() },
    })
    expect(button(container, 'Trigger').disabled).toBe(true)
    expect(button(container, 'Trigger').getAttribute('aria-label')).toBe("Can't trigger: Not enabled for Radar on this cluster")
    expect(button(container, 'Suspend').disabled).toBe(false)
    cleanup()
  })

  it('disables WorkflowTemplate Submit with the reason', () => {
    const template = { apiVersion: 'argoproj.io/v1alpha1', kind: 'WorkflowTemplate', metadata: { name: 'build', namespace: 'shop' }, spec: {} }
    const { container, cleanup } = mount({
      kind: 'workflowtemplates',
      data: template,
      capabilityReasons: { 'workloadWrites.createWorkflows': 'radar_ceiling' },
      extra: { onSubmitWorkflowTemplate: vi.fn() },
    })
    expect(button(container, 'Submit…').disabled).toBe(true)
    expect(button(container, 'Submit…').getAttribute('aria-label')).toBe("Can't submit: Not enabled for Radar on this cluster")
    cleanup()
  })
})

describe('Node debug shell', () => {
  const node = { apiVersion: 'v1', kind: 'Node', metadata: { name: 'n1' }, spec: {} }
  const shell = (container: HTMLElement) => [...container.querySelectorAll('button')].find(b => b.textContent?.includes('Debug Shell'))
  const mountNode = (extra: Record<string, unknown>) => mount({ kind: 'nodes', namespace: '', data: node, extra: { onOpenNodeTerminal: vi.fn(), ...extra } })

  it('follows exec when Radar sends no node-debug answer (older Radar or legacy mode)', () => {
    const shown = mountNode({ canExec: true })
    expect(shell(shown.container)).toBeTruthy()
    shown.cleanup()
    const hidden = mountNode({ canExec: false })
    expect(shell(hidden.container)).toBeUndefined()
    hidden.cleanup()
  })

  it('follows the node-debug answer over exec', () => {
    const granted = mountNode({ canExec: false, canOpenNodeTerminal: true })
    expect(shell(granted.container)).toBeTruthy()
    granted.cleanup()
    const refused = mountNode({ canExec: true, canOpenNodeTerminal: false })
    expect(shell(refused.container)).toBeUndefined()
    refused.cleanup()
  })
})

describe('Node scheduling actions', () => {
  const labels = (container: HTMLElement) => [...container.querySelectorAll('button')].map((b) => b.textContent).filter((t) => t === 'Cordon' || t === 'Drain')
  const mountNode = (metadata: object) =>
    mount({
      kind: 'nodes',
      namespace: '',
      data: { apiVersion: 'v1', kind: 'Node', metadata: { name: 'web', ...metadata }, spec: {}, status: { conditions: [{ type: 'Ready', status: 'True' }] } },
      extra: { canNodeWrite: true, onCordonNode: vi.fn(), onUncordonNode: vi.fn(), onDrainNode: vi.fn() },
    })

  it('stay on a node waiting for HyperPod to replace it, and leave once it is deleted', () => {
    const hyperPod = { labels: { 'sagemaker.amazonaws.com/node-health-status': 'UnschedulablePendingReplacement' } }
    const pending = mountNode(hyperPod)
    expect(labels(pending.container)).toEqual(['Cordon', 'Drain'])
    pending.cleanup()
    const deleted = mountNode({ ...hyperPod, deletionTimestamp: '2026-10-10T12:00:00Z' })
    expect(labels(deleted.container)).toEqual([])
    deleted.cleanup()
  })

  it.each([
    ['conditions is an object', { spec: {}, status: { conditions: { Ready: 'True' } } }],
    ['taints is not a list', { spec: { taints: { key: 'a' } }, status: {} }],
  ])('leaves a custom resource alone when its %s', (_, body) => {
    const custom = mount({
      kind: 'widgets',
      data: { apiVersion: 'example.com/v1', kind: 'Widget', metadata: { name: 'web', namespace: 'shop' }, ...body },
      extra: { canNodeWrite: true, onCordonNode: vi.fn(), onDrainNode: vi.fn() },
    })
    expect(deleteButton(custom.container)).toBeTruthy()
    expect(labels(custom.container)).toEqual([])
    custom.cleanup()
  })
})
