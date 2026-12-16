// @vitest-environment jsdom
import { act } from 'react'
import { createRoot } from 'react-dom/client'
import { MemoryRouter } from 'react-router-dom'
import { QueryClient, QueryClientProvider } from '@tanstack/react-query'
import { afterEach, expect, it, vi } from 'vitest'
import type { ResourceReadCoverage } from '@skyhook-io/k8s-ui/types/resource-coverage'
import { GitOpsView } from './GitOpsView'

// A person who can read only team-a: Radar read all of it and found nothing.
const coverage = vi.hoisted(() => ({ current: undefined as ResourceReadCoverage | undefined }))
const lists = vi.hoisted(() => vi.fn())
vi.mock('../../api/client', async (importOriginal) => ({
  ...(await importOriginal<typeof import('../../api/client')>()),
  fetchResourceList: (kind: string) => {
    lists(kind)
    return Promise.resolve({ items: [], coverage: coverage.current })
  },
}))
vi.mock('../../api/apiResources', async (importOriginal) => ({
  ...(await importOriginal<typeof import('../../api/apiResources')>()),
  useAPIResources: () => ({
    data: [
      { name: 'kustomizations', group: 'kustomize.toolkit.fluxcd.io' },
      { name: 'gitrepositories', group: 'source.toolkit.fluxcd.io' },
    ],
    isLoading: false,
  }),
}))
vi.mock('../ui/Toast', () => ({ useToast: () => ({ showError: vi.fn(), showSuccess: vi.fn(), showToast: vi.fn() }) }))
vi.mock('../../context/ConnectionContext', () => ({ useConnection: () => ({ connection: { state: 'connected' } }) }))
vi.mock('../../context/RadarUpgradeHost', () => ({ useRadarUpgradeHost: () => ({}) }))
vi.mock('../useContextSwitchFlow', () => ({ useContextSwitchFlow: () => ({ confirmDialog: null, requestSwitch: vi.fn() }) }))
vi.mock('../../hooks/useKeyboardShortcuts', () => ({ useRegisterShortcut: () => {} }))
vi.mock('../../hooks/usePreviousIntegrationSettings', () => ({ usePreviousIntegrationSettings: () => ({}), previousSettingsNote: () => undefined }))
vi.stubGlobal('IS_REACT_ACT_ENVIRONMENT', true)

afterEach(() => {
  document.body.innerHTML = ''
  lists.mockClear()
})

async function renderGitOps() {
  vi.stubGlobal('fetch', vi.fn((input: RequestInfo | URL) => String(input).includes('/resource-counts')
    ? Promise.resolve(Response.json({ counts: {} }))
    : new Promise<Response>(() => {})))
  const client = new QueryClient({ defaultOptions: { queries: { retry: false } } })
  const host = document.createElement('div')
  document.body.append(host)
  const root = createRoot(host)
  await act(async () => root.render(
    <MemoryRouter initialEntries={['/gitops']}>
      <QueryClientProvider client={client}><GitOpsView namespaces={[]} onOpenResource={() => {}} /></QueryClientProvider>
    </MemoryRouter>,
  ))
  return { host, cleanup: async () => { await act(async () => root.unmount()); client.clear() } }
}

const settle = (ms: number) => act(async () => { await new Promise((resolve) => setTimeout(resolve, ms)) })

it('says nothing was found in the namespaces the person can read, without retrying', async () => {
  coverage.current = {
    status: 'complete',
    scope: { type: 'all_namespaces', namespaces: { names: ['team-a'], count: 1 } },
    narrowedBy: ['user_access'],
    read: { type: 'all_namespaces', namespaces: { names: ['team-a'], count: 1 } },
    gaps: [],
  }
  const { host, cleanup } = await renderGitOps()
  // Longer than one cold-cache retry delay.
  await settle(2300)
  expect(host.textContent).toContain('No GitOps resources in your namespaces')
  expect(host.textContent).toContain('No Argo CD or Flux resources in the namespaces you can read.')
  expect(lists.mock.calls.filter(([kind]) => kind === 'kustomizations')).toHaveLength(1)
  await cleanup()
})

it('keeps the cluster-wide empty state when access did not narrow the read', async () => {
  coverage.current = {
    status: 'complete',
    scope: { type: 'all_namespaces' },
    read: { type: 'all_namespaces' },
    gaps: [],
  }
  const { host, cleanup } = await renderGitOps()
  await settle(50)
  expect(host.textContent).not.toContain('namespaces you can read')
  await cleanup()
})
