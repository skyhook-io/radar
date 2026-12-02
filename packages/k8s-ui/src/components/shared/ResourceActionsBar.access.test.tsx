// @vitest-environment jsdom
import { act } from 'react'
import { createRoot } from 'react-dom/client'
import { describe, expect, it, vi } from 'vitest'
import { ResourceActionsBar } from './ResourceActionsBar'
import type { AccessReason, DeleteAccess } from '../../types'

;(globalThis as { IS_REACT_ACT_ENVIRONMENT?: boolean }).IS_REACT_ACT_ENVIRONMENT = true

function mount(props: { kind?: string; namespace?: string; deleteAccess?: DeleteAccess; capabilityReasons?: Record<string, AccessReason> }) {
  const container = document.createElement('div')
  document.body.appendChild(container)
  const root = createRoot(container)
  const kind = props.kind ?? 'deployments'
  const data = kind === 'namespaces'
    ? { apiVersion: 'v1', kind: 'Namespace', metadata: { name: 'shop' } }
    : { apiVersion: 'apps/v1', kind: 'Deployment', metadata: { name: 'web', namespace: 'shop', uid: 'u1' }, spec: {} }
  act(() => {
    root.render(
      <ResourceActionsBar
        resource={{ kind, name: kind === 'namespaces' ? 'shop' : 'web', namespace: props.namespace ?? (kind === 'namespaces' ? '' : 'shop') }}
        data={data}
        onDelete={vi.fn()}
        onRestart={vi.fn()}
        deleteAccess={props.deleteAccess}
        capabilityReasons={props.capabilityReasons}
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
})
