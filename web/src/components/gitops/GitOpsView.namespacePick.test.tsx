// @vitest-environment jsdom
import { act } from 'react'
import { createRoot } from 'react-dom/client'
import { MemoryRouter, useLocation } from 'react-router-dom'
import { QueryClient, QueryClientProvider } from '@tanstack/react-query'
import { afterEach, expect, it, vi } from 'vitest'
import { GitOpsView } from './GitOpsView'

// App reads a URL without ?namespaces= as "All namespaces" and saves that as
// the user's pick, so every navigation inside GitOps has to carry it.

vi.mock('../../api/client', async (importOriginal) => ({
  ...(await importOriginal<typeof import('../../api/client')>()),
  fetchResourceList: (kind: string) => Promise.resolve({
    items: kind === 'helmreleases'
      ? [{ apiVersion: 'helm.toolkit.fluxcd.io/v2', kind: 'HelmRelease', metadata: { name: 'podinfo', namespace: 'podinfo' }, spec: {}, status: {} }]
      : [],
    coverage: { status: 'complete' },
  }),
  useResource: () => ({ isLoading: true, error: null, data: undefined }),
  useGitOpsTree: () => ({ isLoading: true, error: null, data: undefined }),
  useGitOpsInsights: () => ({ isLoading: false, error: null, data: undefined }),
}))
vi.mock('../../api/apiResources', async (importOriginal) => ({
  ...(await importOriginal<typeof import('../../api/apiResources')>()),
  useAPIResources: () => ({ data: [{ name: 'helmreleases', group: 'helm.toolkit.fluxcd.io' }], isLoading: false }),
}))
vi.mock('../ui/Toast', () => ({ useToast: () => ({ showError: vi.fn(), showSuccess: vi.fn(), showToast: vi.fn() }) }))
vi.mock('../../context/ConnectionContext', () => ({ useConnection: () => ({ connection: { state: 'connected' } }) }))
vi.mock('../../context/RadarUpgradeHost', () => ({ useRadarUpgradeHost: () => ({}) }))
vi.mock('../useContextSwitchFlow', () => ({ useContextSwitchFlow: () => ({ confirmDialog: null, requestSwitch: vi.fn() }) }))
vi.mock('./useDestinationCluster', () => ({ useDestinationCluster: () => ({}) }))
vi.mock('../../hooks/useKeyboardShortcuts', () => ({ useRegisterShortcut: () => {} }))
vi.mock('../../hooks/usePreviousIntegrationSettings', () => ({ usePreviousIntegrationSettings: () => ({}), previousSettingsNote: () => undefined }))
vi.stubGlobal('IS_REACT_ACT_ENVIRONMENT', true)

afterEach(() => { document.body.innerHTML = '' })

const location = vi.fn<(url: string) => void>()
function Location() {
  const { pathname, search } = useLocation()
  location(pathname + search)
  return null
}

async function mount(entry: string) {
  vi.stubGlobal('fetch', vi.fn(() => new Promise<Response>(() => {})))
  const client = new QueryClient({ defaultOptions: { queries: { retry: false } } })
  const host = document.createElement('div')
  document.body.append(host)
  const root = createRoot(host)
  await act(async () => root.render(
    <MemoryRouter initialEntries={[entry]}>
      <QueryClientProvider client={client}>
        <GitOpsView namespaces={['podinfo']} onOpenResource={() => {}} />
        <Location />
      </QueryClientProvider>
    </MemoryRouter>,
  ))
  await act(async () => { await new Promise((resolve) => setTimeout(resolve, 0)) })
  return { host, unmount: async () => { await act(async () => root.unmount()); client.clear() } }
}

function clickText(host: HTMLElement, selector: string, text: string) {
  const el = [...host.querySelectorAll<HTMLElement>(selector)].find((node) => node.textContent?.trim() === text)
  if (!el) throw new Error(`no ${selector} with text ${text}`)
  return act(async () => el.click())
}

it('keeps the namespace pick when a row is opened', async () => {
  const view = await mount('/gitops?namespaces=podinfo')
  await clickText(view.host, 'tbody tr td *', 'podinfo')
  expect(location).toHaveBeenLastCalledWith('/gitops/detail/helmreleases/podinfo/podinfo?apiGroup=helm.toolkit.fluxcd.io&namespaces=podinfo')
  await view.unmount()
})

it('keeps the namespace pick on the way back through the breadcrumb', async () => {
  const view = await mount('/gitops/detail/helmreleases/podinfo/podinfo?apiGroup=helm.toolkit.fluxcd.io&namespaces=podinfo')
  await clickText(view.host, 'button', 'GitOps')
  expect(location).toHaveBeenLastCalledWith('/gitops?namespaces=podinfo')
  await view.unmount()
})
