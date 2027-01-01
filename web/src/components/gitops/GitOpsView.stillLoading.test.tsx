// @vitest-environment jsdom
import { act } from 'react'
import { createRoot } from 'react-dom/client'
import { MemoryRouter } from 'react-router-dom'
import { QueryClient, QueryClientProvider } from '@tanstack/react-query'
import { afterEach, beforeEach, expect, it, vi } from 'vitest'
import { ApiError } from '../../api/client'
import { GitOpsView } from './GitOpsView'

// Applications can take seconds to load while Flux is ready at once. Nothing
// else tells the table they arrived.

const complete = { status: 'complete', scope: { type: 'all_namespaces' }, read: { type: 'all_namespaces' }, gaps: [] }
const kustomization = { apiVersion: 'kustomize.toolkit.fluxcd.io/v1', kind: 'Kustomization', metadata: { name: 'flux-row', namespace: 'flux-system', uid: 'k' }, spec: {}, status: {} }
const application = { apiVersion: 'argoproj.io/v1alpha1', kind: 'Application', metadata: { name: 'argo-row', namespace: 'argocd', uid: 'a' }, spec: { destination: {} }, status: {} }

const applications = vi.hoisted(() => vi.fn())
const discovery = vi.hoisted(() => ({ current: [] as { name: string; group: string }[] }))
vi.mock('../../api/client', async (importOriginal) => ({
  ...(await importOriginal<typeof import('../../api/client')>()),
  fetchResourceList: async (kind: string) => {
    if (kind === 'applications') return applications()
    return { items: kind === 'kustomizations' ? [kustomization] : [], coverage: complete }
  },
}))
vi.mock('../../api/apiResources', async (importOriginal) => ({
  ...(await importOriginal<typeof import('../../api/apiResources')>()),
  useAPIResources: () => ({ data: discovery.current, isLoading: false }),
}))
vi.mock('../ui/Toast', () => ({ useToast: () => ({ showError: vi.fn(), showSuccess: vi.fn(), showToast: vi.fn() }) }))
vi.mock('../../context/ConnectionContext', () => ({ useConnection: () => ({ connection: { state: 'connected' } }) }))
vi.mock('../../context/RadarUpgradeHost', () => ({ useRadarUpgradeHost: () => ({}) }))
vi.mock('../useContextSwitchFlow', () => ({ useContextSwitchFlow: () => ({ confirmDialog: null, requestSwitch: vi.fn() }) }))
vi.mock('../../hooks/useKeyboardShortcuts', () => ({ useRegisterShortcut: () => {} }))
vi.mock('../../hooks/usePreviousIntegrationSettings', () => ({ usePreviousIntegrationSettings: () => ({}), previousSettingsNote: () => undefined }))
vi.stubGlobal('IS_REACT_ACT_ENVIRONMENT', true)

const argo = { name: 'applications', group: 'argoproj.io' }
const flux = { name: 'kustomizations', group: 'kustomize.toolkit.fluxcd.io' }
const pendingError = () => Promise.reject(new ApiError('still loading', 503, { error_code: 'kind_sync_pending' }))
const pendingGap = () => Promise.resolve({ items: [], coverage: { ...complete, status: 'partial', gaps: [{ code: 'kind_sync_pending' }] } })

beforeEach(() => { vi.useFakeTimers() })
afterEach(() => { vi.useRealTimers(); document.body.innerHTML = ''; applications.mockReset() })

it.each([
  ['beside a loaded kind', [argo, flux], pendingError],
  ['in some namespaces', [argo, flux], pendingGap],
  ['as the only kind', [argo], pendingError],
])('asks again for Applications still loading %s, then returns to the slow poll', async (_, kinds, pending) => {
  discovery.current = kinds
  applications.mockImplementationOnce(pending)
  applications.mockResolvedValue({ items: [application], coverage: complete })
  vi.stubGlobal('fetch', vi.fn(() => new Promise<Response>(() => {})))
  const client = new QueryClient({ defaultOptions: { queries: { retry: false } } })
  const host = document.createElement('div')
  document.body.append(host)
  const root = createRoot(host)
  await act(async () => root.render(
    <MemoryRouter initialEntries={['/gitops']}>
      <QueryClientProvider client={client}><GitOpsView namespaces={[]} onOpenResource={() => {}} /></QueryClientProvider>
    </MemoryRouter>,
  ))
  const wait = (ms: number) => act(async () => { await vi.advanceTimersByTimeAsync(ms) })
  await wait(100)
  expect(applications).toHaveBeenCalledTimes(1)
  expect(host.textContent).not.toContain('argo-row')
  await wait(5_100)
  expect(host.textContent).toContain('argo-row')
  expect(applications).toHaveBeenCalledTimes(2)
  await wait(60_000)
  expect(applications).toHaveBeenCalledTimes(2)
  await act(async () => root.unmount())
  client.clear()
})
