// @vitest-environment jsdom
import { act } from 'react'
import { createRoot } from 'react-dom/client'
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'

const hooks = vi.hoisted(() => ({
  useArgoStatus: vi.fn(),
  useArgoSyncDiff: vi.fn(),
}))

vi.mock('../../api/client', () => hooks)

import { ArgoHistoryDiffLoader } from './ArgoHistoryDiffLoader'

describe('ArgoHistoryDiffLoader', () => {
  let el: HTMLDivElement
  let root: ReturnType<typeof createRoot>

  beforeEach(() => {
    el = document.createElement('div')
    document.body.appendChild(el)
    root = createRoot(el)
    hooks.useArgoStatus.mockReset()
    hooks.useArgoSyncDiff.mockReset()
  })

  afterEach(async () => {
    await act(async () => root.unmount())
    el.remove()
  })

  const sha0 = '0'.repeat(40)
  const sha2 = '2'.repeat(40)
  const base = { id: '0', revision: sha0 }
  const target = { id: '2', revision: sha2 }

  it('prompts to connect Argo CD when disconnected without firing sync-diff', async () => {
    const onOpenSettings = vi.fn()
    hooks.useArgoStatus.mockReturnValue({ isPending: false, isError: false, data: { connected: false } })
    await act(async () => {
      root.render(<ArgoHistoryDiffLoader appNamespace="argocd" appName="shop" base={base} target={target} onOpenSettings={onOpenSettings} />)
    })
    expect(hooks.useArgoSyncDiff).not.toHaveBeenCalled()
    expect(el.textContent).toContain('connect the Argo CD API in Settings')
    const btn = el.querySelector('button')!
    await act(async () => { btn.click() })
    expect(onOpenSettings).toHaveBeenCalledTimes(1)
  })

  it('passes previousSyncID to useArgoSyncDiff and renders RenderedChanges when connected', async () => {
    hooks.useArgoStatus.mockReturnValue({ isPending: false, isError: false, data: { connected: true } })
    hooks.useArgoSyncDiff.mockReturnValue({
      isError: false,
      isFetching: false,
      data: {
        changes: [{
          group: 'apps', kind: 'Deployment', namespace: 'prod', name: 'web', operation: 'modified',
          fields: [{ path: ['spec', 'replicas'], before: 2, after: 4 }],
        }],
      },
    })
    await act(async () => {
      root.render(<ArgoHistoryDiffLoader appNamespace="argocd" appName="shop" base={base} target={target} />)
    })
    expect(hooks.useArgoSyncDiff).toHaveBeenCalledWith('argocd', 'shop', '2', sha0, sha2, '0')
    expect(el.textContent).toContain('Rendered changes')
    expect(el.textContent).toContain('spec.replicas')
  })

  it('surfaces backend error cleanly', async () => {
    hooks.useArgoStatus.mockReturnValue({ isPending: false, isError: false, data: { connected: true } })
    hooks.useArgoSyncDiff.mockReturnValue({
      isError: true,
      isFetching: false,
      error: new Error('These revisions cannot be rendered with their recorded source settings on this cluster.'),
    })
    await act(async () => {
      root.render(<ArgoHistoryDiffLoader appNamespace="argocd" appName="shop" base={base} target={target} />)
    })
    expect(el.textContent).toContain('Rendered changes unavailable.')
    expect(el.textContent).toContain('recorded source settings')
  })
})
