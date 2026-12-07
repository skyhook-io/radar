// @vitest-environment jsdom
import { act } from 'react'
import { createRoot, type Root } from 'react-dom/client'
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'
import type { WorkloadRevision } from '../../types/core'
import type { ResourceActionClientAdapter, ResourceActionID } from '../../types/resource-actions'
import { createTargetReplacedError } from '../../utils/resource-actions'
import { ResourceActionsBar, RevisionHistoryDialog } from './ResourceActionsBar'

;(globalThis as { IS_REACT_ACT_ENVIRONMENT?: boolean }).IS_REACT_ACT_ENVIRONMENT = true

const REVISIONS: WorkloadRevision[] = [
  { number: 2, createdAt: '2026-11-29T10:00:00Z', image: 'app:v2', isCurrent: true, replicas: 2 },
  { number: 1, createdAt: '2026-11-28T10:00:00Z', image: 'app:v1', isCurrent: false, replicas: 0 },
]

function makeAdapter(
  uid: string,
  apiVersion: string,
  options?: { supportsAction?: (actionId: ResourceActionID) => boolean },
): ResourceActionClientAdapter {
  return {
    support: 'supported',
    supportsAction: options?.supportsAction ?? (() => true),
    getOutcomeError: () => null,
    preview: vi.fn(async ({ actionId, target }) => ({
      actionId,
      actionVersion: 1,
      target: { namespace: target.namespace, name: target.name, uid, apiVersion },
      summary: '',
      changes: [],
      facts: {},
      warnings: [],
      fromPreview: {
        digest: `v1:sha256:${actionId}:1`,
        actionVersion: 1,
        apiVersion,
        preconditions: [{ uid }],
      },
    })),
    execute: vi.fn(async () => ({ status: 'completed' as const })),
  }
}

describe('RevisionHistoryDialog reviewed rollback', () => {
  const roots: Root[] = []

  beforeEach(() => {
    if (typeof globalThis.ResizeObserver === 'undefined') {
      vi.stubGlobal('ResizeObserver', class { observe() {} unobserve() {} disconnect() {} })
    }
  })

  afterEach(() => {
    act(() => roots.splice(0).forEach((root) => root.unmount()))
    document.body.innerHTML = ''
    vi.unstubAllGlobals()
    vi.restoreAllMocks()
    ;(globalThis as { IS_REACT_ACT_ENVIRONMENT?: boolean }).IS_REACT_ACT_ENVIRONMENT = true
  })

  function mount(node: React.ReactNode) {
    const host = document.createElement('div')
    document.body.appendChild(host)
    const root = createRoot(host)
    roots.push(root)
    act(() => root.render(node))
    return (next: React.ReactNode) => act(() => root.render(next))
  }

  function findButton(label: string) {
    return [...document.querySelectorAll('button')].filter((b) => b.textContent?.trim() === label).at(-1)
  }

  async function clickButton(label: string) {
    const btn = findButton(label)
    if (!btn) throw new Error(`Button "${label}" not found`)
    await act(async () => {
      btn.click()
    })
  }

  it.each([
    { kind: 'statefulsets', group: 'apps', apiVersion: 'apps/v1', namespace: 'default', name: 'postgres', displayKind: 'StatefulSet' },
    { kind: 'StatefulSet', group: 'apps', apiVersion: 'apps/v1', namespace: 'default', name: 'postgres', displayKind: 'StatefulSet' },
    { kind: 'daemonsets', group: 'apps', apiVersion: 'apps/v1', namespace: 'kube-system', name: 'fluentd', displayKind: 'DaemonSet' },
    { kind: 'DaemonSet', group: 'apps', apiVersion: 'apps/v1', namespace: 'kube-system', name: 'fluentd', displayKind: 'DaemonSet' },
    { kind: 'deployments', group: 'apps', apiVersion: 'apps/v1', namespace: 'default', name: 'web', displayKind: 'Deployment' },
    { kind: 'Deployment', group: 'apps', apiVersion: 'apps/v1', namespace: 'default', name: 'web', displayKind: 'Deployment' },
  ])('names $displayKind in subject and fallback effect when kind="$kind"', async ({ kind, group, apiVersion, namespace, name, displayKind }) => {
    const adapter = makeAdapter(`uid-${name}`, apiVersion)
    mount(
      <RevisionHistoryDialog
        kind={kind}
        group={group}
        apiVersion={apiVersion}
        uid={`uid-${name}`}
        namespace={namespace}
        name={name}
        open
        onClose={vi.fn()}
        revisions={REVISIONS}
        onRollback={vi.fn()}
        resourceActionAdapter={adapter}
      />,
    )

    await clickButton('Rollback')

    await vi.waitFor(() => {
      const dialogs = [...document.querySelectorAll('[role="dialog"]')]
      expect(dialogs).toHaveLength(1)
      const confirmText = dialogs[0].textContent ?? ''
      expect(confirmText).toContain(`${displayKind} ${namespace}/${name}`)
      expect(confirmText).toContain(`Rolls back ${displayKind} ${namespace}/${name} to revision #1.`)
      expect(findButton('Rollback')!.disabled).toBe(false)
      if (displayKind !== 'Deployment') {
        expect(confirmText).not.toContain('Deployment')
      }
    })
  })

  it.each([
    { kind: 'statefulsets', dataKind: 'StatefulSet', group: 'apps', apiVersion: 'apps/v1', namespace: 'default', name: 'postgres', actionId: 'apps/StatefulSet/rollback' },
    { kind: 'daemonsets', dataKind: 'DaemonSet', group: 'apps', apiVersion: 'apps/v1', namespace: 'kube-system', name: 'fluentd', actionId: 'apps/DaemonSet/rollback' },
    { kind: 'deployments', dataKind: 'Deployment', group: 'apps', apiVersion: 'apps/v1', namespace: 'default', name: 'web', actionId: 'apps/Deployment/rollback' },
  ])('runs reviewed rollback for $dataKind when opened from ResourceActionsBar', async ({ kind, dataKind, group, apiVersion, namespace, name, actionId }) => {
    const adapter = makeAdapter(`uid-${name}`, apiVersion)
    const legacyRollback = vi.fn()
    mount(
      <ResourceActionsBar
        resource={{ kind, group, namespace, name }}
        data={{ apiVersion, kind: dataKind, metadata: { name, namespace, uid: `uid-${name}` }, spec: { template: {} } }}
        revisions={REVISIONS}
        onRollback={legacyRollback}
        resourceActionAdapter={adapter}
      />,
    )

    await clickButton('Rollback')
    await clickButton('Rollback')

    await vi.waitFor(() => {
      const dialogs = [...document.querySelectorAll('[role="dialog"]')]
      expect(dialogs).toHaveLength(1)
      const confirmText = dialogs[0].textContent ?? ''
      expect(confirmText).toContain(`${dataKind} ${namespace}/${name}`)
      expect(confirmText).toContain(`Rolls back ${dataKind} ${namespace}/${name} to revision #1.`)
      expect(findButton('Rollback')!.disabled).toBe(false)
      if (dataKind !== 'Deployment') {
        expect(confirmText).not.toContain('Deployment')
      }
    })
    expect(findButton('Confirm')).toBeUndefined()

    await clickButton('Rollback')

    await vi.waitFor(() => {
      expect(adapter.execute).toHaveBeenCalledWith(expect.objectContaining({
        actionId,
        kind,
        target: { namespace, name },
        uid: `uid-${name}`,
        parameters: { revision: 1 },
      }))
      expect(document.querySelectorAll('[role="dialog"]')).toHaveLength(0)
    })
    expect(legacyRollback).not.toHaveBeenCalled()
  })

  it('names the selected resource kind when data.kind still reflects another workload kind', async () => {
    const adapter = makeAdapter('uid-web', 'apps/v1')
    mount(
      <ResourceActionsBar
        resource={{ kind: 'deployments', group: 'apps', namespace: 'default', name: 'web' }}
        data={{ apiVersion: 'apps/v1', kind: 'StatefulSet', metadata: { name: 'web', namespace: 'default', uid: 'uid-web' }, spec: { template: {} } }}
        revisions={REVISIONS}
        onRollback={vi.fn()}
        resourceActionAdapter={adapter}
      />,
    )

    await clickButton('Rollback')
    await clickButton('Rollback')

    await vi.waitFor(() => {
      const dialogs = [...document.querySelectorAll('[role="dialog"]')]
      expect(dialogs).toHaveLength(1)
      const confirmText = dialogs[0].textContent ?? ''
      expect(confirmText).toContain('Deployment default/web')
      expect(confirmText).toContain('Rolls back Deployment default/web to revision #1.')
      expect(confirmText).not.toContain('StatefulSet')
      expect(findButton('Rollback')!.disabled).toBe(false)
    })
  })

  it('keeps Argo Rollout rollbacks on the legacy inline confirm path even when the adapter is supported', async () => {
    const adapter = makeAdapter('uid-checkout', 'argoproj.io/v1alpha1')
    const legacyRollback = vi.fn()
    mount(
      <ResourceActionsBar
        resource={{ kind: 'rollouts', group: 'argoproj.io', namespace: 'prod', name: 'checkout' }}
        data={{
          apiVersion: 'argoproj.io/v1alpha1',
          kind: 'Rollout',
          metadata: { name: 'checkout', namespace: 'prod', uid: 'uid-checkout' },
          spec: { template: {} },
        }}
        revisions={REVISIONS}
        onRollback={legacyRollback}
        resourceActionAdapter={adapter}
      />,
    )

    await clickButton('Rollback')
    await clickButton('Rollback')

    expect(document.querySelectorAll('[role="dialog"]')).toHaveLength(1)
    expect(findButton('Confirm')).toBeDefined()
    expect(adapter.preview).not.toHaveBeenCalled()

    await clickButton('Confirm')
    expect(legacyRollback).toHaveBeenCalledWith(
      { kind: 'rollouts', namespace: 'prod', name: 'checkout', revision: 1 },
      expect.any(Object),
    )
    expect(adapter.execute).not.toHaveBeenCalled()
  })

  it.each([
    { kind: 'statefulsets', dataKind: 'StatefulSet', group: 'apps', apiVersion: 'apps/v1', name: 'postgres' },
    { kind: 'daemonsets', dataKind: 'DaemonSet', group: 'apps', apiVersion: 'apps/v1', name: 'fluentd' },
  ])('falls back to legacy inline confirm when the cluster does not advertise $dataKind rollback', async ({ kind, dataKind, group, apiVersion, name }) => {
    const adapter = makeAdapter(`uid-${name}`, apiVersion, {
      supportsAction: (id) => id === 'apps/Deployment/rollback',
    })
    const legacyRollback = vi.fn()
    mount(
      <ResourceActionsBar
        resource={{ kind, group, namespace: 'prod', name }}
        data={{ apiVersion, kind: dataKind, metadata: { name, namespace: 'prod', uid: `uid-${name}` }, spec: { template: {} } }}
        revisions={REVISIONS}
        onRollback={legacyRollback}
        resourceActionAdapter={adapter}
      />,
    )

    await clickButton('Rollback')
    await clickButton('Rollback')

    expect(document.querySelectorAll('[role="dialog"]')).toHaveLength(1)
    expect(findButton('Confirm')).toBeDefined()
    expect(adapter.preview).not.toHaveBeenCalled()

    await clickButton('Confirm')
    expect(legacyRollback).toHaveBeenCalledWith(
      { kind, namespace: 'prod', name, revision: 1 },
      expect.any(Object),
    )
    expect(adapter.execute).not.toHaveBeenCalled()
  })

  it('clears inline rollback confirmation when switching workloads while ResourceActionsBar stays mounted', async () => {
    const adapter = makeAdapter('uid-a', 'apps/v1', {
      supportsAction: (id) => id === 'apps/Deployment/rollback',
    })
    const legacyRollback = vi.fn()
    const renderBar = (name: string, uid: string) => (
      <ResourceActionsBar
        resource={{ kind: 'statefulsets', group: 'apps', namespace: 'prod', name }}
        data={{ apiVersion: 'apps/v1', kind: 'StatefulSet', metadata: { name, namespace: 'prod', uid }, spec: { template: {} } }}
        revisions={REVISIONS}
        onRollback={legacyRollback}
        resourceActionAdapter={adapter}
      />
    )

    const rerender = mount(renderBar('postgres-a', 'uid-a'))

    await clickButton('Rollback')
    await clickButton('Rollback')
    expect(findButton('Confirm')).toBeDefined()

    rerender(renderBar('postgres-b', 'uid-b'))

    expect(document.querySelector('[role="dialog"]')?.textContent).toContain('Revisions · postgres-b')
    expect(findButton('Confirm')).toBeUndefined()
    expect(legacyRollback).not.toHaveBeenCalled()
  })

  it('clears inline rollback confirmation when the same workload is recreated with a new UID', async () => {
    const adapter = makeAdapter('uid-a', 'apps/v1', {
      supportsAction: (id) => id === 'apps/Deployment/rollback',
    })
    const legacyRollback = vi.fn()
    const renderBar = (uid: string) => (
      <ResourceActionsBar
        resource={{ kind: 'statefulsets', group: 'apps', namespace: 'prod', name: 'postgres' }}
        data={{ apiVersion: 'apps/v1', kind: 'StatefulSet', metadata: { name: 'postgres', namespace: 'prod', uid }, spec: { template: {} } }}
        revisions={REVISIONS}
        onRollback={legacyRollback}
        resourceActionAdapter={adapter}
      />
    )

    const rerender = mount(renderBar('uid-a'))

    await clickButton('Rollback')
    await clickButton('Rollback')
    expect(findButton('Confirm')).toBeDefined()

    rerender(renderBar('uid-b'))

    expect(findButton('Confirm')).toBeUndefined()
    expect(legacyRollback).not.toHaveBeenCalled()
  })

  it('retains reviewed target_replaced guidance across a same-locator UID refetch', async () => {
    const adapter: ResourceActionClientAdapter = {
      ...makeAdapter('uid-1', 'apps/v1'),
      execute: vi.fn(async () => {
        throw createTargetReplacedError()
      }),
    }
    const renderBar = (uid: string) => (
      <ResourceActionsBar
        resource={{ kind: 'deployments', group: 'apps', namespace: 'prod', name: 'web' }}
        data={{ apiVersion: 'apps/v1', kind: 'Deployment', metadata: { name: 'web', namespace: 'prod', uid }, spec: { template: {} } }}
        revisions={REVISIONS}
        onRollback={vi.fn()}
        resourceActionAdapter={adapter}
      />
    )

    const rerender = mount(renderBar('uid-1'))

    await clickButton('Rollback')
    await clickButton('Rollback')
    await vi.waitFor(() => expect(findButton('Rollback')!.disabled).toBe(false))

    await clickButton('Rollback')
    await vi.waitFor(() => {
      const dialogs = [...document.querySelectorAll('[role="dialog"]')]
      expect(dialogs).toHaveLength(1)
      expect(dialogs[0].textContent).toContain('Reselection required')
    })

    rerender(renderBar('uid-2'))

    const dialogs = [...document.querySelectorAll('[role="dialog"]')]
    expect(dialogs).toHaveLength(1)
    expect(dialogs[0].textContent).toContain('Reselection required')
  })

  it('keeps a single modal dialog in step 2, wires aria-labelledby, and returns focus, diff state and scroll on Back', async () => {
    const adapter = makeAdapter('uid-web', 'apps/v1')
    const onClose = vi.fn()
    const revisionsWithTemplates: WorkloadRevision[] = [
      { number: 3, createdAt: '2026-11-30T10:00:00Z', image: 'app:v3', isCurrent: true, replicas: 2, template: 'image: app:v3\n' },
      { number: 2, createdAt: '2026-11-29T10:00:00Z', image: 'app:v2', isCurrent: false, replicas: 0, template: 'image: app:v2\n' },
      { number: 1, createdAt: '2026-11-28T10:00:00Z', image: 'app:v1', isCurrent: false, replicas: 0, template: 'image: app:v1\n' },
    ]

    mount(
      <RevisionHistoryDialog
        kind="deployments"
        group="apps"
        apiVersion="apps/v1"
        uid="uid-web"
        namespace="prod"
        name="web"
        open
        onClose={onClose}
        revisions={revisionsWithTemplates}
        onRollback={vi.fn()}
        resourceActionAdapter={adapter}
      />,
    )

    const diffButtons = [...document.querySelectorAll('button')].filter((b) => b.textContent?.trim() === 'Diff')
    expect(diffButtons).toHaveLength(2)
    await act(async () => {
      diffButtons[1].click()
    })
    expect(document.body.textContent).toContain('#3 vs #1')
    expect(document.body.textContent).toContain('Revision #1')
    await clickButton('Show full spec')
    expect(findButton('Show changes only')).toBeDefined()

    const scrollContainer = document.querySelector<HTMLDivElement>('[role="dialog"] .overflow-y-auto')!
    scrollContainer.scrollTop = 96

    const rollbackButtons = [...document.querySelectorAll('button')].filter((b) => b.textContent?.trim() === 'Rollback')
    expect(rollbackButtons).toHaveLength(2)
    await act(async () => {
      rollbackButtons[1].click()
    })

    await vi.waitFor(() => {
      expect(findButton('Back to revisions')).toBeDefined()
      expect(findButton('Rollback')!.disabled).toBe(false)
    })

    const dialogs = [...document.querySelectorAll('[role="dialog"]')]
    const modals = [...document.querySelectorAll('[aria-modal="true"]')]
    expect(dialogs).toHaveLength(1)
    expect(modals).toHaveLength(1)

    const step2Dialog = dialogs[0]
    const step2Heading = document.getElementById(step2Dialog.getAttribute('aria-labelledby')!)!
    expect(step2Heading.textContent).toBe('Roll back web to revision #1?')
    expect(document.activeElement).toBe(step2Heading)

    await clickButton('Back to revisions')

    expect(onClose).not.toHaveBeenCalled()
    expect(document.querySelectorAll('[role="dialog"]')).toHaveLength(1)
    const step1Dialog = document.querySelector('[role="dialog"]')!
    const step1Heading = step1Dialog.querySelector('h3')!
    expect(step1Heading.textContent).toBe('Revisions · web')
    expect(step1Dialog.getAttribute('aria-labelledby')).toBe(step1Heading.id)
    expect(step1Dialog.textContent).toContain('#3 vs #1')
    expect(step1Dialog.textContent).toContain('Revision #1')
    expect(findButton('Show changes only')).toBeDefined()

    const restoredScroll = step1Dialog.querySelector<HTMLDivElement>('.overflow-y-auto')!
    expect(restoredScroll.scrollTop).toBe(96)

    const restoredRollbackButtons = [...step1Dialog.querySelectorAll('button')].filter((b) => b.textContent?.trim() === 'Rollback')
    expect(restoredRollbackButtons).toHaveLength(2)
    expect(document.activeElement).toBe(restoredRollbackButtons[1])
  })

  it('closes the whole dialog on Escape, Cancel, X, or backdrop click in step 2', async () => {
    for (const trigger of ['escape', 'cancel', 'close-x', 'backdrop'] as const) {
      const adapter = makeAdapter('uid-web', 'apps/v1')
      const onClose = vi.fn()
      mount(
        <RevisionHistoryDialog
          kind="deployments"
          group="apps"
          apiVersion="apps/v1"
          uid="uid-web"
          namespace="prod"
          name="web"
          open
          onClose={onClose}
          revisions={REVISIONS}
          onRollback={vi.fn()}
          resourceActionAdapter={adapter}
        />,
      )

      await clickButton('Rollback')
      await vi.waitFor(() => {
        expect(findButton('Back to revisions')).toBeDefined()
        expect(findButton('Rollback')!.disabled).toBe(false)
      })

      const dialog = document.querySelector<HTMLElement>('[role="dialog"]')!
      if (trigger === 'escape') {
        await act(async () => {
          dialog.dispatchEvent(new KeyboardEvent('keydown', { key: 'Escape', bubbles: true, cancelable: true }))
        })
      } else if (trigger === 'cancel') {
        await clickButton('Cancel')
      } else if (trigger === 'close-x') {
        await act(async () => {
          dialog.querySelector<HTMLButtonElement>('button[aria-label="Close"]')!.click()
        })
      } else {
        const backdrop = dialog.parentElement!.firstElementChild as HTMLElement
        await act(async () => {
          backdrop.click()
        })
      }

      expect(onClose).toHaveBeenCalledOnce()
      act(() => roots.splice(0).forEach((root) => root.unmount()))
      document.body.innerHTML = ''
    }
  })

  it('blocks Back, Cancel, X, Escape, and backdrop while rollback is executing', async () => {
    let resolveExecute!: (value: { status: 'completed' }) => void
    const adapter: ResourceActionClientAdapter = {
      ...makeAdapter('uid-web', 'apps/v1'),
      execute: vi.fn(
        () => new Promise<{ status: 'completed' }>((resolve) => {
          resolveExecute = resolve
        }),
      ),
    }
    const onClose = vi.fn()

    mount(
      <RevisionHistoryDialog
        kind="deployments"
        group="apps"
        apiVersion="apps/v1"
        uid="uid-web"
        namespace="prod"
        name="web"
        open
        onClose={onClose}
        revisions={REVISIONS}
        onRollback={vi.fn()}
        resourceActionAdapter={adapter}
      />,
    )

    await clickButton('Rollback')
    await vi.waitFor(() => expect(findButton('Rollback')!.disabled).toBe(false))

    await clickButton('Rollback')
    await vi.waitFor(() => expect(findButton('Rolling back...')).toBeDefined())

    const dialog = document.querySelector<HTMLElement>('[role="dialog"]')!
    const backBtn = findButton('Back to revisions')!
    const cancelBtn = findButton('Cancel')!
    const closeX = dialog.querySelector<HTMLButtonElement>('button[aria-label="Close"]')!
    const backdrop = dialog.parentElement!.firstElementChild as HTMLElement

    expect(backBtn.disabled).toBe(true)
    expect(cancelBtn.disabled).toBe(true)
    expect(closeX.disabled).toBe(true)

    await act(async () => {
      backBtn.click()
      cancelBtn.click()
      closeX.click()
      backdrop.click()
      dialog.dispatchEvent(new KeyboardEvent('keydown', { key: 'Escape', bubbles: true, cancelable: true }))
    })

    expect(onClose).not.toHaveBeenCalled()
    expect(document.querySelectorAll('[role="dialog"]')).toHaveLength(1)
    expect(findButton('Back to revisions')).toBeDefined()

    await act(async () => {
      resolveExecute({ status: 'completed' })
    })
    await vi.waitFor(() => expect(onClose).toHaveBeenCalledOnce())
  })
})
