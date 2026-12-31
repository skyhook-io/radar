// @vitest-environment jsdom
import { act } from 'react'
import { createRoot } from 'react-dom/client'
import { MemoryRouter, useLocation } from 'react-router-dom'
import { QueryClient, QueryClientProvider } from '@tanstack/react-query'
import { afterEach, beforeEach, expect, it, vi } from 'vitest'
import { GitOpsView } from './GitOpsView'

const lists = vi.hoisted(() => vi.fn())
const state = vi.hoisted(() => ({ support: 'supported' }))
vi.mock('../../api/client', async (importOriginal) => {
  const actual = await importOriginal<typeof import('../../api/client')>()
  return {
    ...actual,
    useRadarFeature: (feature: Parameters<typeof actual.useRadarFeature>[0]) => {
      const real = actual.useRadarFeature(feature)
      return feature === 'resourceSetGitOps' ? { ...real, support: state.support } : real
    },
    fetchResourceList: (kind: string, options: unknown) => {
      lists(kind, options)
      return Promise.resolve({ items: [], coverage: { status: 'complete' } })
    },
  }
})
vi.mock('../../api/apiResources', async (importOriginal) => ({
  ...(await importOriginal<typeof import('../../api/apiResources')>()),
  useAPIResources: () => ({ data: [{ name: 'resourcesets', group: 'fluxcd.controlplane.io' }], isLoading: false }),
}))
vi.mock('../ui/Toast', () => ({ useToast: () => ({ showError: vi.fn(), showSuccess: vi.fn(), showToast: vi.fn() }) }))
vi.mock('../../context/ConnectionContext', () => ({ useConnection: () => ({ connection: { state: 'connected' } }) }))
vi.mock('../../context/RadarUpgradeHost', () => ({ useRadarUpgradeHost: () => ({}) }))
vi.mock('../useContextSwitchFlow', () => ({ useContextSwitchFlow: () => ({ confirmDialog: null, requestSwitch: vi.fn() }) }))
vi.mock('../../hooks/useKeyboardShortcuts', () => ({ useRegisterShortcut: () => {} }))
vi.mock('../../hooks/usePreviousIntegrationSettings', () => ({ usePreviousIntegrationSettings: () => ({}), previousSettingsNote: () => undefined }))

function Where() {
  const location = useLocation()
  return <output>{location.pathname + location.search}</output>
}
const path = () => document.querySelector('output')?.textContent

let unmount = () => {}
async function open(url: string) {
  const client = new QueryClient({ defaultOptions: { queries: { retry: false } } })
  const host = document.createElement('div')
  document.body.append(host)
  const root = createRoot(host)
  unmount = () => { root.unmount(); client.clear() }
  await act(async () => root.render(
    <MemoryRouter initialEntries={[url]}>
      <QueryClientProvider client={client}><Where /><GitOpsView namespaces={[]} onOpenResource={() => {}} /></QueryClientProvider>
    </MemoryRouter>,
  ))
  await act(async () => { await new Promise((resolve) => setTimeout(resolve, 0)) })
}

beforeEach(() => {
  vi.stubGlobal('IS_REACT_ACT_ENVIRONMENT', true)
  vi.stubGlobal('fetch', vi.fn(() => new Promise<Response>(() => {})))
})
afterEach(async () => {
  await act(async () => unmount())
  lists.mockClear()
  document.body.innerHTML = ''
})

it.each([['supported', 1], ['unsupported', 0], ['unknown', 0]] as const)('on a Radar whose support is %s, asks for ResourceSet rows %i time(s)', async (support, times) => {
  state.support = support
  await open('/gitops')
  expect(lists.mock.calls.filter(([kind]) => kind === 'resourcesets')).toHaveLength(times)
  if (times) expect(lists).toHaveBeenCalledWith('resourcesets', expect.objectContaining({ group: 'fluxcd.controlplane.io', summary: true }))
})

const detail = '/gitops/detail/resourcesets/team%2Da/tenants?namespaces=shop'

it('keeps the GitOps page on a Radar that serves it', async () => {
  state.support = 'supported'
  await open(detail)
  expect(path()).toBe(detail)
})

it('reads nothing until it knows whether the Radar serves the page', async () => {
  state.support = 'unknown'
  await open(detail)
  expect(path()).toBe(detail)
  expect(vi.mocked(fetch).mock.calls.map(([url]) => String(url)).filter((url) => url.includes('/gitops/'))).toEqual([])
})

it("opens the ResourceSet's own page on an older Radar", async () => {
  state.support = 'unsupported'
  await open(detail)
  expect(path()).toMatch(/^\/workload\/resourcesets\/team-a\/tenants\?/)
  expect(path()).toContain('apiGroup=fluxcd.controlplane.io')
  expect(path()).toContain('namespaces=shop')
})
