// @vitest-environment jsdom
import { act } from 'react'
import { QueryClient, QueryClientProvider } from '@tanstack/react-query'
import { createRoot, type Root } from 'react-dom/client'
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'
import { RESOURCE_ACTION_IDS } from '@skyhook-io/k8s-ui'
import { getApiBase, setApiBase } from '../../api/config'
import { observeConnectionStatus, resetConnectionBindingForTest } from '../../api/connectionBinding'
import { resourceDetailSlots } from '../../integrations/resourceHosts'
import { showApiSuccess } from '../ui/Toast'

vi.mock('../ui/Toast', async (importOriginal) => {
  const actual = await importOriginal<typeof import('../ui/Toast')>()
  return { ...actual, showApiSuccess: vi.fn(), showApiError: vi.fn(), showApiNotice: vi.fn() }
})

;(globalThis as { IS_REACT_ACT_ENVIRONMENT?: boolean }).IS_REACT_ACT_ENVIRONMENT = true

const SYNC_IDS = [RESOURCE_ACTION_IDS.externalSecretSync, RESOURCE_ACTION_IDS.pushSecretSync]
const WARNING = 'Generator Password/gen runs again on every sync and usually returns a new value, which replaces the current one.'

function object(kind: 'ExternalSecret' | 'PushSecret', overrides: any = {}) {
  return {
    apiVersion: kind === 'PushSecret' ? 'external-secrets.io/v1alpha1' : 'external-secrets.io/v1',
    kind,
    metadata: { namespace: 'shop', name: 'db', uid: 'uid-1', ...overrides.metadata },
    spec: { refreshInterval: '1h', ...overrides.spec },
    status: { conditions: [{ type: 'Ready', status: 'True', reason: kind === 'PushSecret' ? 'Synced' : 'SecretSynced' }] },
  }
}

describe('SyncNowAction', () => {
  let host: HTMLDivElement
  let root: Root
  let client: QueryClient
  let calls: string[]
  let originalApiBase: string

  beforeEach(() => {
    originalApiBase = getApiBase()
    setApiBase('/api')
    calls = []
    resetConnectionBindingForTest()
    observeConnectionStatus({ connectionId: 'conn-1' })
    host = document.createElement('div')
    document.body.appendChild(host)
    root = createRoot(host)
    client = new QueryClient({ defaultOptions: { queries: { retry: false }, mutations: { retry: false } } })
    client.setQueryData(['version-check', getApiBase()], {})
    setActions(SYNC_IDS)
  })

  afterEach(async () => {
    await act(async () => root.unmount())
    host.remove()
    document.body.replaceChildren()
    client.clear()
    setApiBase(originalApiBase)
    resetConnectionBindingForTest()
    vi.unstubAllGlobals()
    vi.clearAllMocks()
  })

  function setActions(actions: string[]) {
    client.setQueryData(['capabilities'], { features: { resourceActions: true }, reviewedActions: { contractVersion: 1, actions } })
  }

  function stubFetch(kind: 'ExternalSecret' | 'PushSecret', { access = { access: 'allowed' } as any, warnings = [] as string[] } = {}) {
    const actionId = `external-secrets.io/${kind}/sync`
    const target = { namespace: 'shop', name: 'db', uid: 'uid-1', apiVersion: object(kind).apiVersion }
    vi.stubGlobal('fetch', vi.fn<typeof fetch>(async (input, init) => {
      const url = String(input)
      calls.push(url)
      if (url.endsWith('/access')) return Response.json(access)
      if (url.endsWith('/preview')) {
        return Response.json({
          actionId, actionVersion: 1, target, previewedAs: { user: 'alice' },
          summary: kind === 'PushSecret' ? 'Push Secret shop/db to SecretStore aws now. Entries that already exist there are overwritten, unless the provider refuses entries the operator didn\'t create.' : 'Request a sync of ExternalSecret shop/db',
          changes: [], facts: {},
          warnings: warnings.map((message) => ({ code: 'generates_new_value', severity: 'warn', message })),
          fromPreview: { digest: `v1:sha256:${'a'.repeat(64)}`, actionVersion: 1, apiVersion: target.apiVersion, preconditions: [{}] },
        })
      }
      const { executionId } = JSON.parse(String(init?.body))
      return Response.json({ executionId, outcome: 'applied', executedAs: { user: 'alice' }, effects: [] })
    }))
  }

  const render = (data: any) => act(async () => {
    const slots = resourceDetailSlots({ kind: data.kind, group: 'external-secrets.io', namespace: 'shop', name: 'db' })
    root.render(<QueryClientProvider client={client}>{slots.renderHeaderActions?.({ resource: data, context: 'drawer' })}</QueryClientProvider>)
  })
  const button = () => host.querySelector<HTMLButtonElement>('button')
  const dialog = () => document.querySelector('[role="dialog"]')
  const click = async () => {
    await vi.waitFor(() => expect(button()).not.toBeNull())
    await act(async () => button()!.click())
  }

  it('requests an ExternalSecret sync on one click, without a dialog', async () => {
    stubFetch('ExternalSecret')
    await render(object('ExternalSecret'))
    await click()
    await vi.waitFor(() => expect(showApiSuccess).toHaveBeenCalledWith('Sync requested'))
    expect(calls).toEqual(['access', 'preview', 'execute'].map((stage) => `/api/resource-actions/external-secrets.io/ExternalSecret/sync/${stage}`))
    expect(dialog()).toBeNull()
  })

  it('asks first when a generator would replace the value', async () => {
    stubFetch('ExternalSecret', { warnings: [WARNING] })
    await render(object('ExternalSecret'))
    await click()
    await vi.waitFor(() => expect(dialog()?.textContent).toContain(WARNING))
    expect(calls.some((url) => url.endsWith('/execute'))).toBe(false)
  })

  it('always asks before a push', async () => {
    stubFetch('PushSecret')
    await render(object('PushSecret'))
    await click()
    await vi.waitFor(() => expect(dialog()?.textContent).toContain('Entries that already exist there are overwritten, unless the provider refuses entries the operator didn\'t create.'))
    expect(dialog()?.textContent).toContain('Sync PushSecret db')
    expect(calls.some((url) => url.endsWith('/execute'))).toBe(false)
  })

  it('offers nothing to someone who may not patch the object', async () => {
    stubFetch('ExternalSecret', { access: { access: 'denied', reasonCode: 'user_denied' } })
    await render(object('ExternalSecret', { spec: { refreshPolicy: 'CreatedOnce' } }))
    await vi.waitFor(() => expect(calls).toHaveLength(1))
    await act(async () => {})
    expect(button()).toBeNull()
  })

  it('offers nothing on an older Radar or for an object being deleted', async () => {
    stubFetch('ExternalSecret')
    setActions([])
    await render(object('ExternalSecret'))
    expect(button()).toBeNull()
    setActions(SYNC_IDS)
    await render(object('ExternalSecret', { metadata: { deletionTimestamp: '2026-12-01T00:00:00Z' } }))
    expect(button()).toBeNull()
    expect(calls).toEqual([])
  })

  it('is disabled with the reason when Radar itself is not allowed', async () => {
    stubFetch('ExternalSecret', { access: { access: 'denied', reasonCode: 'radar_ceiling' } })
    await render(object('ExternalSecret'))
    await vi.waitFor(() => expect(button()?.disabled).toBe(true))
    expect(button()?.getAttribute('aria-label')).toMatch(/^Can't sync now: ./)
  })

  it('is disabled with the reason when the operator would ignore the request', async () => {
    stubFetch('ExternalSecret')
    await render(object('ExternalSecret', { spec: { refreshPolicy: 'CreatedOnce' } }))
    await vi.waitFor(() => expect(button()?.disabled).toBe(true))
    expect(button()?.getAttribute('aria-label')).toContain('refreshPolicy is CreatedOnce')
  })

  it.each([
    ['ExternalSecret', 'ClusterExternalSecret shared manages this object and removes the request at once. The sync usually still runs, but Last Sync may not change.'],
    ['PushSecret', 'ClusterPushSecret shared manages this object and removes the request at once, so the operator may push twice.'],
  ] as const)('stays available on a cluster-managed %s, and says what differs', async (kind, hint) => {
    stubFetch(kind)
    await render(object(kind, { metadata: { ownerReferences: [{ apiVersion: 'external-secrets.io/v1', kind: `Cluster${kind}`, name: 'shared', controller: true }] } }))
    await vi.waitFor(() => expect(button()?.disabled).toBe(false))
    await act(async () => { button()!.dispatchEvent(new MouseEvent('mouseover', { bubbles: true, relatedTarget: document.body })) })
    await vi.waitFor(() => expect(document.querySelector('[role="tooltip"]')?.textContent).toBe(hint))
  })

  it('says nothing about an owner of the same kind from another API group', async () => {
    stubFetch('PushSecret')
    await render(object('PushSecret', { metadata: { ownerReferences: [{ apiVersion: 'example.com/v1', kind: 'ClusterPushSecret', name: 'shared', controller: true }] } }))
    await vi.waitFor(() => expect(button()?.disabled).toBe(false))
    await act(async () => { button()!.dispatchEvent(new MouseEvent('mouseover', { bubbles: true, relatedTarget: document.body })) })
    await expect(vi.waitFor(() => expect(document.querySelector('[role="tooltip"]')).not.toBeNull())).rejects.toThrow()
  })

  it('keeps a PushSecret with interval 0 available, because it still answers requests', async () => {
    stubFetch('PushSecret')
    await render(object('PushSecret', { spec: { refreshInterval: '0s' } }))
    await vi.waitFor(() => expect(button()?.disabled).toBe(false))
  })
})
