// @vitest-environment jsdom
import { act } from 'react'
import { createRoot, type Root } from 'react-dom/client'
import { afterEach, describe, expect, it, vi } from 'vitest'
import { HelmReleaseDrawer } from './HelmReleaseDrawer'

const state = vi.hoisted(() => ({
  error: null as unknown,
  support: 'supported' as 'supported' | 'unsupported',
  detailEnabled: [] as (boolean | undefined)[],
  caps: { namespaceProtected: false, workloadWritesPending: false },
}))

vi.mock('../../api/client', async (importOriginal) => ({
  ...(await importOriginal<typeof import('../../api/client')>()),
  useHelmRelease: (_namespace: string, _name: string, options?: { enabled?: boolean }) => {
    state.detailEnabled.push(options?.enabled)
    return { data: undefined, error: state.error, isLoading: false, refetch: vi.fn() }
  },
  useRadarFeature: () => ({ support: state.support }),
}))
vi.mock('../../contexts/CapabilitiesContext', async (importOriginal) => ({
  ...(await importOriginal<typeof import('../../contexts/CapabilitiesContext')>()),
  useNamespacedCapabilities: () => state.caps,
}))
vi.mock('./HelmDrawerFrame', () => ({ HelmDrawerFrame: ({ children }: { children: unknown }) => children }))
vi.mock('./ObservedHelmReleaseDrawer', () => ({
  ObservedHelmReleaseDrawer: ({ notCollected, protection }: { notCollected?: boolean; protection?: string }) => ['observed drawer', notCollected && 'not collected', protection].filter(Boolean).join(', '),
}))

;(globalThis as { IS_REACT_ACT_ENVIRONMENT?: boolean }).IS_REACT_ACT_ENVIRONMENT = true

// The routing is what's under test, so the full drawer's own data hooks are out
// of the way: it throws a recognisable marker as soon as it renders.
vi.mock('react-router-dom', async (importOriginal) => ({
  ...(await importOriginal<typeof import('react-router-dom')>()),
  useNavigate: () => {
    throw new Error('full drawer')
  },
}))

let root: Root | undefined

function render(release: Parameters<typeof HelmReleaseDrawer>[0]['release']): string {
  const container = document.createElement('div')
  root = createRoot(container, { onCaughtError: () => {}, onUncaughtError: () => {} })
  try {
    act(() => root!.render(<HelmReleaseDrawer release={release} onClose={() => {}} />))
  } catch (err) {
    return (err as Error).message
  }
  return container.textContent ?? ''
}

afterEach(() => {
  act(() => root?.unmount())
  root = undefined
  state.error = null
  state.support = 'supported'
  state.detailEnabled = []
  state.caps = { namespaceProtected: false, workloadWritesPending: false }
})

const denied = async () => {
  const { ApiError } = await vi.importActual<typeof import('../../api/client')>('../../api/client')
  return { ApiError, read: new ApiError('no', 403, { error_code: 'release_read_denied' }), other: new ApiError('no', 403) }
}

// The body Radar sends for a release read made as itself with
// --secret-access=none, as fetchJSON turns it into an error.
const notCollected = async () => {
  const { ApiError } = await vi.importActual<typeof import('../../api/client')>('../../api/client')
  const body = {
    error: "failed to get release: Radar doesn't collect Secrets on this cluster: a cluster admin turned off its access to Secrets (rbac.secretAccess: none)",
    error_code: 'radar_kind_not_collected',
  }
  return { policy: new ApiError(body.error, 503, body), outage: new ApiError('cluster unreachable', 503, { error: 'cluster unreachable' }) }
}

describe('HelmReleaseDrawer', () => {
  it('opens an observed row without asking for the release', () => {
    expect(render({ namespace: 'apps', name: 'api', observed: true })).toBe('observed drawer')
    expect(state.detailEnabled.every((enabled) => enabled === false)).toBe(true)
  })

  it('follows a shared link to the observed view when the read is the caller’s denial', async () => {
    state.error = (await denied()).read
    expect(render({ namespace: 'apps', name: 'api' })).toBe('observed drawer')
  })

  it('leaves any other 403 to the full drawer, which reports it', async () => {
    state.error = (await denied()).other
    expect(render({ namespace: 'apps', name: 'api' })).toBe('full drawer')
  })

  it('opens a shared link into the protected namespace with that reason', async () => {
    state.error = (await denied()).other
    state.caps = { namespaceProtected: true, workloadWritesPending: false }
    expect(render({ namespace: 'radar', name: 'radar' })).toBe('observed drawer, protected')
  })

  it('holds the reason on an observed row until the namespace answers', () => {
    state.caps = { namespaceProtected: false, workloadWritesPending: true }
    expect(render({ namespace: 'radar', name: 'radar', observed: true })).toBe('observed drawer, checking')
  })

  it('stays with the full drawer on a Radar without the inventory', async () => {
    state.error = (await denied()).read
    state.support = 'unsupported'
    expect(render({ namespace: 'apps', name: 'api' })).toBe('full drawer')
  })

  it('follows a shared link to the observed view, marked not collected, when Radar does not collect Secrets', async () => {
    state.error = (await notCollected()).policy
    expect(render({ namespace: 'apps', name: 'api' })).toBe('observed drawer, not collected')
  })

  it('opens a row from a list Radar did not collect as not collected, without asking for the release', () => {
    expect(render({ namespace: 'apps', name: 'api', observed: true, storageNotCollected: true })).toBe('observed drawer, not collected')
    expect(state.detailEnabled.every((enabled) => enabled === false)).toBe(true)
  })

  it('keeps a denied caller on the denied view', async () => {
    state.error = (await denied()).read
    expect(render({ namespace: 'apps', name: 'api' })).not.toContain('not collected')
  })

  it('leaves any other 503 to the full drawer, which reports it', async () => {
    state.error = (await notCollected()).outage
    expect(render({ namespace: 'apps', name: 'api' })).toBe('full drawer')
  })

  it('shows the full drawer to someone who can read the release', () => {
    expect(render({ namespace: 'apps', name: 'api' })).toBe('full drawer')
  })
})
