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
  const base = { id: '0', revision: sha0, git: { repoURL: 'https://github.com/acme/repo', renderable: true } }
  const target = { id: '2', revision: sha2, git: { repoURL: 'https://github.com/acme/repo', renderable: true } }

  it('prompts to connect Argo CD when disconnected without firing sync-diff', async () => {
    const onOpenSettings = vi.fn()
    hooks.useArgoStatus.mockReturnValue({ isPending: false, isError: false, data: { configured: false, connected: false } })
    await act(async () => {
      root.render(<ArgoHistoryDiffLoader appNamespace="argocd" appName="shop" base={base} target={target} onOpenSettings={onOpenSettings} />)
    })
    expect(hooks.useArgoSyncDiff).not.toHaveBeenCalled()
    expect(el.textContent).toContain('connect the Argo CD API in Settings')
    const btn = el.querySelector('button')!
    await act(async () => { btn.click() })
    expect(onOpenSettings).toHaveBeenCalledTimes(1)
  })

  it('prompts to check settings when Argo CD is configured but unavailable', async () => {
    hooks.useArgoStatus.mockReturnValue({ isPending: false, isError: false, data: { configured: true, connected: false, reason: 'token rejected' } })
    await act(async () => {
      root.render(<ArgoHistoryDiffLoader appNamespace="argocd" appName="shop" base={base} target={target} />)
    })
    expect(hooks.useArgoSyncDiff).not.toHaveBeenCalled()
    expect(el.textContent).toContain('Check Argo CD in Settings')
    expect(el.textContent).toContain('token rejected')
  })

  it('passes previousSyncID to useArgoSyncDiff and renders RenderedChanges with revision labels when connected', async () => {
    hooks.useArgoStatus.mockReturnValue({ isPending: false, isError: false, data: { configured: true, connected: true } })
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
      root.render(<ArgoHistoryDiffLoader appNamespace="argocd" appName="shop" renderKey="uid-1:fp" base={base} target={target} />)
    })
    expect(hooks.useArgoSyncDiff).toHaveBeenCalledWith('argocd', 'shop', '2', sha0, sha2, '0', 'uid-1:fp')
    expect(el.querySelector('[aria-label="Rendered changes"]')).not.toBeNull()
    expect(el.textContent).toContain('spec.replicas')
    expect(el.textContent).toContain('Revision #0 (0000000):')
    expect(el.textContent).toContain('Revision #2 (2222222):')
  })

  it('surfaces backend error cleanly and offers Retry', async () => {
    const refetch = vi.fn()
    hooks.useArgoStatus.mockReturnValue({ isPending: false, isError: false, data: { configured: true, connected: true } })
    hooks.useArgoSyncDiff.mockReturnValue({
      isError: true,
      isFetching: false,
      error: new Error('These revisions cannot be rendered with their recorded source settings on this cluster.'),
      refetch,
    })
    await act(async () => {
      root.render(<ArgoHistoryDiffLoader appNamespace="argocd" appName="shop" base={base} target={target} />)
    })
    expect(el.textContent).toContain('Rendered changes unavailable.')
    expect(el.textContent).toContain('recorded source settings')
    const retryBtn = el.querySelector('button')!
    expect(retryBtn.textContent).toBe('Retry')
    await act(async () => { retryBtn.click() })
    expect(refetch).toHaveBeenCalledTimes(1)
  })

  it('omits Retry on deterministic 400/422 errors but keeps Retry on fixable 403/502 errors', async () => {
    hooks.useArgoStatus.mockReturnValue({ isPending: false, isError: false, data: { configured: true, connected: true } })
    const badRequest = Object.assign(new Error('Invalid revision pair.'), { status: 422 })
    hooks.useArgoSyncDiff.mockReturnValue({
      isError: true,
      isFetching: false,
      error: badRequest,
      refetch: vi.fn(),
    })
    await act(async () => {
      root.render(<ArgoHistoryDiffLoader appNamespace="argocd" appName="shop" base={base} target={target} />)
    })
    expect(el.textContent).toContain('Invalid revision pair.')
    expect(el.querySelector('button')).toBeNull()

    const forbidden = Object.assign(new Error('Access denied.'), { status: 403 })
    hooks.useArgoSyncDiff.mockReturnValue({
      isError: true,
      isFetching: false,
      error: forbidden,
      refetch: vi.fn(),
    })
    await act(async () => {
      root.render(<ArgoHistoryDiffLoader appNamespace="argocd" appName="shop" base={base} target={target} />)
    })
    expect(el.textContent).toContain('Access denied.')
    expect(el.querySelector('button')?.textContent).toBe('Retry')
  })
})
