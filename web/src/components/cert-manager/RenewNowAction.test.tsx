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

const LIMITS = 'ClusterIssuer le uses the ACME server acme.example.com. Public certificate authorities limit how often they issue for the same names.'
const SUMMARY = 'Ask cert-manager to issue a new certificate for Certificate shop/web-tls now. cert-manager replaces the certificate in Secret web-tls when the new one is issued.'

function certificate({ issuing, deleting, apiVersion = 'cert-manager.io/v1' }: { issuing?: string; deleting?: boolean; apiVersion?: string } = {}) {
  return {
    apiVersion,
    kind: 'Certificate',
    metadata: { namespace: 'shop', name: 'web-tls', uid: 'uid-1', ...(deleting ? { deletionTimestamp: '2026-12-01T00:00:00Z' } : {}) },
    spec: { secretName: 'web-tls' },
    status: { conditions: [{ type: 'Ready', status: 'True' }, ...(issuing ? [{ type: 'Issuing', status: issuing }] : [])] },
  }
}

describe('RenewNowAction', () => {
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
    setActions([RESOURCE_ACTION_IDS.certificateRenew])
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

  function stubFetch({ access = { access: 'allowed' } as any, warnings = [] as string[] } = {}) {
    vi.stubGlobal('fetch', vi.fn<typeof fetch>(async (input, init) => {
      const url = String(input)
      calls.push(url)
      if (url.endsWith('/access')) return Response.json(access)
      if (url.endsWith('/preview')) {
        const object = { apiVersion: 'cert-manager.io/v1', kind: 'Certificate', namespace: 'shop', name: 'web-tls', uid: 'uid-1' }
        return Response.json({
          actionId: RESOURCE_ACTION_IDS.certificateRenew, actionVersion: 1,
          target: { namespace: 'shop', name: 'web-tls', uid: 'uid-1', apiVersion: 'cert-manager.io/v1' },
          previewedAs: { user: 'alice' }, summary: SUMMARY,
          changes: [{ object, changeType: 'update', deltas: [{ path: '/status/conditions', before: 'no Issuing condition', after: 'Issuing=True' }] }],
          facts: {},
          warnings: warnings.map((message) => ({ code: 'issuer_rate_limits', severity: 'warn', message })),
          fromPreview: { digest: `v1:sha256:${'a'.repeat(64)}`, actionVersion: 1, apiVersion: 'cert-manager.io/v1', preconditions: [{}] },
        })
      }
      const { executionId } = JSON.parse(String(init?.body))
      return Response.json({ executionId, outcome: 'applied', executedAs: { user: 'alice' }, effects: [] })
    }))
  }

  const render = (data: any, group = 'cert-manager.io') => act(async () => {
    const slots = resourceDetailSlots({ kind: 'Certificate', group, namespace: 'shop', name: 'web-tls' })
    root.render(<QueryClientProvider client={client}>{slots.renderHeaderActions?.({ resource: data, context: 'drawer' })}</QueryClientProvider>)
  })
  const button = () => host.querySelector<HTMLButtonElement>('button')
  const dialog = () => document.querySelector('[role="dialog"]')

  it('always asks first, then says requested and never renewed', async () => {
    stubFetch({ warnings: [LIMITS] })
    await render(certificate())
    await vi.waitFor(() => expect(button()?.textContent).toBe('Renew now'))
    await act(async () => button()!.click())
    await vi.waitFor(() => expect(dialog()?.textContent).toContain('no Issuing condition → Issuing=True'))
    for (const text of ['Renew Certificate web-tls', SUMMARY, LIMITS]) expect(dialog()?.textContent).toContain(text)
    expect(calls.some((url) => url.endsWith('/execute'))).toBe(false)
    expect(document.body.textContent).not.toMatch(/renewed/i)

    const confirm = [...dialog()!.querySelectorAll('button')].find((b) => b.textContent?.includes('Request renewal'))!
    expect(confirm.disabled).toBe(false)
    await act(async () => confirm.click())
    await vi.waitFor(() => expect(showApiSuccess).toHaveBeenCalledWith('Renewal requested'))
    expect(calls).toEqual(['access', 'preview', 'execute'].map((stage) => `/api/resource-actions/cert-manager.io/Certificate/renew/${stage}`))
  })

  it('is disabled with the reason while cert-manager issues, and back after a failure', async () => {
    stubFetch()
    await render(certificate({ issuing: 'True' }))
    await vi.waitFor(() => expect(button()?.disabled).toBe(true))
    expect(button()?.getAttribute('aria-label')).toBe("Can't renew now: cert-manager is already issuing a certificate. Renewing does nothing until that attempt ends.")
    await render(certificate({ issuing: 'False' }))
    expect(button()?.disabled).toBe(false)
  })

  it('offers nothing to someone who may not update the status', async () => {
    stubFetch({ access: { access: 'denied', reasonCode: 'user_denied' } })
    await render(certificate({ issuing: 'True' }))
    await vi.waitFor(() => expect(calls).toHaveLength(1))
    await act(async () => {})
    expect(button()).toBeNull()
  })

  it('is disabled with the reason when Radar itself is not allowed', async () => {
    stubFetch({ access: { access: 'denied', reasonCode: 'radar_ceiling' } })
    await render(certificate())
    await vi.waitFor(() => expect(button()?.disabled).toBe(true))
    expect(button()?.getAttribute('aria-label')).toMatch(/^Can't renew now: ./)
  })

  it('offers nothing where Radar does not advertise it, on deletion, or for a Knative Certificate', async () => {
    stubFetch()
    setActions([])
    await render(certificate())
    expect(button()).toBeNull()
    setActions([RESOURCE_ACTION_IDS.certificateRenew])
    await render(certificate({ deleting: true }))
    expect(button()).toBeNull()
    await render(certificate({ apiVersion: 'networking.internal.knative.dev/v1alpha1' }), 'networking.internal.knative.dev')
    expect(button()).toBeNull()
    expect(calls).toEqual([])
  })
})
