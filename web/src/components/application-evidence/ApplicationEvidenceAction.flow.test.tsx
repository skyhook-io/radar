// @vitest-environment jsdom
import { act } from 'react'
import { createRoot } from 'react-dom/client'
import { QueryClient, QueryClientProvider } from '@tanstack/react-query'
import { afterEach, beforeEach, expect, it, vi } from 'vitest'
import { guardRadarFeature, radarFeatureSupport } from '../../api/radarFeatures'
import { ApiError } from '../../api/client'
import { ApplicationEvidenceAction, ApplicationEvidenceObservation } from './ApplicationEvidenceAction'
import { copyText } from '@skyhook-io/k8s-ui/utils/clipboard'

vi.mock('@skyhook-io/k8s-ui/utils/clipboard', () => ({ copyText: vi.fn().mockResolvedValue(true) }))

const state = vi.hoisted(() => ({ fetch: vi.fn(), supported: true, ApiError: class extends Error { constructor(message: string, readonly status: number) { super(message) } } }))
vi.mock('../../api/client', () => ({
  ApiError: state.ApiError,
  fetchJSON: (...args: unknown[]) => state.fetch(...args),
  useClusterInfo: () => ({ data: { context: 'test-cluster' } }),
  useCapabilities: () => ({ data: { deployment: { mode: 'local' }, features: state.supported ? { applicationEvidence: true } : {} } }),
  useRadarFeature: () => {
    const support = radarFeatureSupport('applicationEvidence', { features: state.supported ? { applicationEvidence: true } : {} }, 'v1.16.0')
    return { support, gatedKey: [], guard: <T,>(request: () => Promise<T>) => guardRadarFeature('applicationEvidence', support, {}, request) }
  },
}))
const candidates = { enabled: true, context: 'test-cluster', subjectUID: 'subject-uid', candidates: [{ application: 'vault', target: { namespace: 'demo', pod: 'vault-0', uid: 'pod-uid', container: 'vault' }, expectedEvidence: ['sealed'], coverage: 'One selected Pod.' }] }
let root: ReturnType<typeof createRoot>
let host: HTMLDivElement
let client: QueryClient
beforeEach(() => {
  state.fetch.mockReset(); state.supported = true
  ;(globalThis as Record<string, unknown>).IS_REACT_ACT_ENVIRONMENT = true
  window.matchMedia = vi.fn().mockReturnValue({ matches: false, addEventListener: vi.fn(), removeEventListener: vi.fn() })
  host = document.createElement('div'); document.body.append(host); root = createRoot(host)
  client = new QueryClient({ defaultOptions: { queries: { retry: false, retryDelay: 0 } } })
})
afterEach(() => { act(() => root.unmount()); client.clear(); host.remove() })
it('keeps limitations expandable and in copied observations, with guidance for omitted Pods', async () => {
  const limitations = ['One selected Pod only.', 'Identity checks do not attest endpoint contents.']
  const observation = { adapter: 'vault', target: candidates.candidates[0].target, observedAt: '2026-10-13T00:00:00Z', source: 'selected_pod_endpoint', outcome: 'observed', httpStatus: 501, facts: { vault: { initialized: false, sealed: true, standby: true, removedFromCluster: false } }, limitations }
  state.fetch.mockResolvedValueOnce({ ...candidates, coverageLimited: true }).mockResolvedValueOnce(observation)
  await act(async () => root.render(<QueryClientProvider client={client}><ApplicationEvidenceAction kind="Service" namespace="demo" name="vault" uid="subject-uid" /></QueryClientProvider>))
  await vi.waitFor(() => expect(host.textContent).toContain('Collect Vault evidence'))
  act(() => host.querySelector('button')!.click())
  expect(document.body.textContent).toContain('To inspect another endpoint, open that Pod directly.')
  await act(async () => [...document.querySelectorAll('button')].find(item => item.textContent === 'Collect evidence')!.click())
  const toggle = [...document.querySelectorAll('button')].find(item => item.textContent === 'Collection limits')!
  expect(toggle.getAttribute('aria-expanded')).toBe('false')
  expect(document.body.textContent).toContain('Endpoint status: HTTP 501')
  expect(document.body.textContent).toContain('This Pod at collection time; other replicas were not checked.')
  act(() => toggle.click())
  expect(toggle.getAttribute('aria-expanded')).toBe('true')
  expect(document.getElementById(toggle.getAttribute('aria-controls')!)!.textContent).toContain(limitations[1])
  await act(async () => [...document.querySelectorAll('button')].find(item => item.textContent === 'Copy observation')!.click())
  expect(JSON.parse(vi.mocked(copyText).mock.calls.at(-1)![0])).toEqual({ context: 'test-cluster', ...observation })
})
it('does not request endpoints from a Radar without the collection flag', async () => {
  state.supported = false
  await act(async () => root.render(<QueryClientProvider client={client}><ApplicationEvidenceAction kind="Deployment" group="apps" namespace="demo" name="vault" uid="subject-uid" /></QueryClientProvider>))
  expect(state.fetch).not.toHaveBeenCalled()
  expect(host.textContent).toBe('')
})
it('collects only on explicit click and discards a cancelled response on reopen', async () => {
  let finish: (value: unknown) => void = () => {}
  const delayed = new Promise(resolve => { finish = resolve })
  state.fetch.mockImplementation((path: string) => path.startsWith('/application-evidence/candidates') ? Promise.resolve(candidates) : delayed)
  await act(async () => root.render(<QueryClientProvider client={client}><ApplicationEvidenceAction kind="Deployment" group="apps" namespace="demo" name="vault" uid="subject-uid" /></QueryClientProvider>))
  await vi.waitFor(() => expect(host.textContent).toContain('Collect Vault evidence'))
  act(() => host.querySelector('button')!.click())
  expect(state.fetch).toHaveBeenCalledTimes(1)
  await act(async () => [...document.querySelectorAll('button')].find(item => item.textContent === 'Collect evidence')!.click())
  const [path, request] = state.fetch.mock.calls[1]
  expect(path).toBe('/application-evidence/collect')
  expect(JSON.parse(request.body)).toEqual({ application: 'vault', namespace: 'demo', pod: 'vault-0', uid: 'pod-uid', context: 'test-cluster', confirmNetworkAccess: true })
  act(() => [...document.querySelectorAll('button')].find(item => item.textContent === 'Cancel')!.click())
  expect(request.signal.aborted).toBe(true)
  act(() => host.querySelector('button')!.click())
  await act(async () => finish({ adapter: 'vault', target: candidates.candidates[0].target, observedAt: '2026-10-13T00:00:00Z', source: 'selected_pod_endpoint', outcome: 'observed', facts: { vault: { initialized: true, sealed: false, standby: false } }, limitations: [] }))
  expect(document.body.textContent).not.toContain('Endpoint observations')
  expect(state.fetch).toHaveBeenCalledTimes(2)
})

it('recovers from one transient cache failure without collecting an endpoint', async () => {
  state.fetch.mockRejectedValueOnce(new ApiError('not connected', 503)).mockResolvedValue(candidates)
  await act(async () => root.render(<QueryClientProvider client={client}><ApplicationEvidenceAction kind="Deployment" group="apps" namespace="demo" name="vault" uid="subject-uid" /></QueryClientProvider>))
  await vi.waitFor(() => expect(host.textContent).toContain('Collect Vault evidence'), { timeout: 2500 })
  expect(state.fetch).toHaveBeenCalledTimes(2)
  expect(state.fetch.mock.calls.every(([path]) => path.startsWith('/application-evidence/candidates'))).toBe(true)
})

it('keeps an open observation and validated targets after a permission retry fails', async () => {
  state.fetch.mockResolvedValueOnce({ ...candidates, permissionCheckTimedOut: true })
  await act(async () => root.render(<QueryClientProvider client={client}><ApplicationEvidenceAction kind="Deployment" group="apps" namespace="demo" name="vault" uid="subject-uid" /></QueryClientProvider>))
  await vi.waitFor(() => expect(host.textContent).toContain('Collect Vault evidence'))
  act(() => [...host.querySelectorAll('button')].find(item => item.textContent === 'Collect Vault evidence')!.click())
  state.fetch.mockResolvedValueOnce({ adapter: 'vault', target: candidates.candidates[0].target, observedAt: '2026-10-13T00:00:00Z', source: 'selected_pod_endpoint', outcome: 'observed', facts: { vault: { initialized: false, sealed: true, standby: true } }, limitations: [] })
  await act(async () => [...document.querySelectorAll('button')].find(item => item.textContent === 'Collect evidence')!.click())
  expect(document.body.textContent).toContain('Endpoint observations')
  state.fetch.mockRejectedValue(new ApiError('permission check failed', 500))
  await act(async () => [...host.querySelectorAll('button')].find(item => item.textContent === 'Retry permission check')!.click())
  await vi.waitFor(() => expect(host.textContent).toContain('Could not refresh application evidence'))
  expect(document.body.textContent).toContain('Endpoint observations')
  expect(document.body.textContent).toContain('Copy observation')
  expect(host.textContent).toContain('Collect Vault evidence')
  state.fetch.mockResolvedValue(candidates)
  await act(async () => [...host.querySelectorAll('button')].find(item => item.textContent === 'Retry permission check')!.click())
  await vi.waitFor(() => expect(host.textContent).not.toContain('Could not refresh application evidence'))
  expect(document.body.textContent).toContain('Endpoint observations')
})

it.each(['target_changed', 'pod_not_running', 'container_not_running'])('preserves a %s refusal without offering its stale target after a failed refresh', async reason => {
  state.fetch.mockResolvedValueOnce(candidates)
  await act(async () => root.render(<QueryClientProvider client={client}><ApplicationEvidenceAction kind="Deployment" group="apps" namespace="demo" name="vault" uid="subject-uid" /></QueryClientProvider>))
  await vi.waitFor(() => expect(host.textContent).toContain('Collect Vault evidence'))
  act(() => host.querySelector('button')!.click())
  state.fetch.mockResolvedValueOnce({ adapter: 'vault', target: candidates.candidates[0].target, observedAt: '2026-10-13T00:00:00Z', source: 'selected_pod_endpoint', outcome: 'unavailable', reason, limitations: [] }).mockRejectedValue(new ApiError('refresh failed', 500))
  await act(async () => [...document.querySelectorAll('button')].find(item => item.textContent === 'Collect evidence')!.click())
  await vi.waitFor(() => expect(host.textContent).toContain('Could not refresh application evidence'))
  expect(document.body.textContent).toContain('Evidence unavailable')
  expect(document.body.textContent).toContain('Copy observation')
  expect(host.textContent).not.toContain('Collect Vault evidence')
  state.fetch.mockResolvedValue({ ...candidates, candidates: [{ ...candidates.candidates[0], target: { ...candidates.candidates[0].target, uid: 'replacement-uid' } }] })
  await act(async () => [...host.querySelectorAll('button')].find(item => item.textContent === 'Retry')!.click())
  await vi.waitFor(() => expect(host.textContent).toContain('Collect Vault evidence'))
  act(() => [...document.querySelectorAll('button')].find(item => item.textContent === 'Close')!.click())
  act(() => [...host.querySelectorAll('button')].find(item => item.textContent === 'Collect Vault evidence')!.click())
  state.fetch.mockResolvedValue({ adapter: 'vault', target: { ...candidates.candidates[0].target, uid: 'replacement-uid' }, observedAt: '2026-10-13T00:00:00Z', source: 'selected_pod_endpoint', outcome: 'observed', limitations: [] })
  await act(async () => [...document.querySelectorAll('button')].find(item => item.textContent === 'Collect evidence')!.click())
  const [, request] = state.fetch.mock.calls.at(-1)!
  expect(JSON.parse(request.body).uid).toBe('replacement-uid')
})

it('allows the same Pod UID after a container restart and a successful refresh', async () => {
  state.fetch.mockResolvedValueOnce(candidates)
  await act(async () => root.render(<QueryClientProvider client={client}><ApplicationEvidenceAction kind="Deployment" group="apps" namespace="demo" name="vault" uid="subject-uid" /></QueryClientProvider>))
  await vi.waitFor(() => expect(host.textContent).toContain('Collect Vault evidence'))
  act(() => host.querySelector('button')!.click())
  state.fetch.mockResolvedValueOnce({ adapter: 'vault', target: candidates.candidates[0].target, observedAt: '2026-10-13T00:00:00Z', source: 'selected_pod_endpoint', outcome: 'unavailable', reason: 'target_changed', limitations: [] }).mockResolvedValue(candidates)
  await act(async () => [...document.querySelectorAll('button')].find(item => item.textContent === 'Collect evidence')!.click())
  await vi.waitFor(() => expect(host.textContent).toContain('Collect Vault evidence'))
  expect(document.body.textContent).toContain('Evidence unavailable')
  act(() => [...document.querySelectorAll('button')].find(item => item.textContent === 'Close')!.click())
  act(() => host.querySelector('button')!.click())
  state.fetch.mockResolvedValue({ adapter: 'vault', target: candidates.candidates[0].target, observedAt: '2026-10-13T00:00:00Z', source: 'selected_pod_endpoint', outcome: 'observed', limitations: [] })
  await act(async () => [...document.querySelectorAll('button')].find(item => item.textContent === 'Collect evidence')!.click())
  expect(document.body.textContent).toContain('Endpoint observations')
  const [, request] = state.fetch.mock.calls.at(-1)!
  expect(JSON.parse(request.body).uid).toBe('pod-uid')
})
it('keeps an optional first-lookup failure quiet until the user has used the feature', async () => {
  state.fetch.mockRejectedValue(new ApiError('access denied', 403))
  await act(async () => root.render(<QueryClientProvider client={client}><ApplicationEvidenceAction kind="Deployment" group="apps" namespace="demo" name="vault" uid="subject-uid" /></QueryClientProvider>))
  await vi.waitFor(() => expect(state.fetch).toHaveBeenCalledTimes(1))
  expect(host.textContent).toBe('')
})

it('offers an explicit retry after permission evaluation fails without collecting', async () => {
  state.fetch.mockResolvedValueOnce({ ...candidates, candidates: [], permissionCheckFailed: true })
  await act(async () => root.render(<QueryClientProvider client={client}><ApplicationEvidenceAction kind="Deployment" group="apps" namespace="demo" name="vault" uid="subject-uid" /></QueryClientProvider>))
  await vi.waitFor(() => expect(host.textContent).toContain('Application evidence permissions could not be verified'))
  expect(host.textContent).not.toContain('Collect Vault evidence')
  state.fetch.mockResolvedValue(candidates)
  await act(async () => [...host.querySelectorAll('button')].find(item => item.textContent === 'Retry permission check')!.click())
  await vi.waitFor(() => expect(host.textContent).toContain('Collect Vault evidence'))
  expect(state.fetch.mock.calls.every(([path]) => path.startsWith('/application-evidence/candidates'))).toBe(true)
  expect(state.fetch.mock.calls.at(-1)![0]).toContain('retryPermissions=true')
})

it.each(['pod-uid', 'replacement-uid'])('allows deliberate reselection of %s inside the dialog while keeping the refusal', async nextUID => {
  state.fetch.mockResolvedValueOnce(candidates)
  await act(async () => root.render(<QueryClientProvider client={client}><ApplicationEvidenceAction kind="Deployment" group="apps" namespace="demo" name="vault" uid="subject-uid" /></QueryClientProvider>))
  await vi.waitFor(() => expect(host.textContent).toContain('Collect Vault evidence'))
  act(() => host.querySelector('button')!.click())
  const refreshed = { ...candidates, candidates: [{ ...candidates.candidates[0], target: { ...candidates.candidates[0].target, uid: nextUID } }] }
  state.fetch.mockResolvedValueOnce({ adapter: 'vault', target: candidates.candidates[0].target, observedAt: '2026-10-13T00:00:00Z', source: 'selected_pod_endpoint', outcome: 'unavailable', reason: 'target_changed', limitations: [] }).mockResolvedValueOnce(nextUID === 'replacement-uid' ? { ...candidates, candidates: [], permissionCheckFailed: true } : refreshed).mockResolvedValue(refreshed)
  await act(async () => [...document.querySelectorAll('button')].find(item => item.textContent === 'Collect evidence')!.click())
  if (nextUID === 'replacement-uid') {
    await vi.waitFor(() => expect(host.textContent).toContain('Application evidence permissions could not be verified'))
    await vi.waitFor(() => expect(document.body.textContent).toContain('A current Pod endpoint has not been verified'))
    await act(async () => [...document.querySelectorAll('button')].find(item => item.textContent === 'Refresh Pod choices')!.click())
    expect(state.fetch.mock.calls.at(-1)![0]).toContain('retryPermissions=true')
  }
  await vi.waitFor(() => expect(document.querySelector<HTMLButtonElement>('button[aria-label="Pod endpoint"]')?.disabled).toBe(false))
  expect(document.body.textContent).toContain('Evidence unavailable')
  expect(document.body.textContent).toContain('Copy observation')
  expect([...document.querySelectorAll<HTMLButtonElement>('button')].find(item => item.textContent === 'Collect again')!.disabled).toBe(true)
  act(() => document.querySelector<HTMLButtonElement>('button[aria-label="Pod endpoint"]')!.click())
  act(() => document.querySelector<HTMLButtonElement>('[role="option"]')!.click())
  expect(document.body.textContent).toContain('Evidence unavailable')
  expect(state.fetch.mock.calls.filter(([path]) => path === '/application-evidence/collect')).toHaveLength(1)
  state.fetch.mockResolvedValue({ adapter: 'vault', target: refreshed.candidates[0].target, observedAt: '2026-10-13T00:00:00Z', source: 'selected_pod_endpoint', outcome: 'observed', limitations: [] })
  await act(async () => [...document.querySelectorAll('button')].find(item => item.textContent === 'Collect again')!.click())
  expect(JSON.parse(state.fetch.mock.calls.at(-1)![1].body).uid).toBe(nextUID)
  expect(document.body.textContent).toContain('Endpoint observations')
})


it('keeps background refresh errors quiet for a resource with no eligible endpoints', async () => {
  state.fetch.mockResolvedValueOnce({ ...candidates, candidates: [] })
  await act(async () => root.render(<QueryClientProvider client={client}><ApplicationEvidenceAction kind="Deployment" group="apps" namespace="demo" name="vault" uid="subject-uid" /></QueryClientProvider>))
  await vi.waitFor(() => expect(client.getQueryCache().getAll()[0]?.state.status).toBe('success'))
  expect(host.textContent).toBe('')
  state.fetch.mockRejectedValue(new ApiError('temporary refresh failure', 500))
  await act(async () => { await client.invalidateQueries({ queryKey: ['application-evidence-candidates'] }) })
  expect(state.fetch).toHaveBeenCalledTimes(2)
  expect(host.textContent).toBe('')
})

it('copies exact RabbitMQ bytes and identity without an additional collection request', async () => {
  const target = { namespace: 'demo', pod: 'rabbitmq-0', uid: 'rabbit-uid', container: 'rabbitmq' }
  const observation = { adapter: 'rabbitmq', target, observedAt: '2026-11-03T10:00:00Z', source: 'selected_pod_endpoint', outcome: 'observed', facts: { rabbitmq: { diskAlarm: true, memoryAlarm: false, diskAvailableBytes: 15277850624, diskWatermarkBytes: 1000000000000, memoryUsedBytes: 134975488, memoryWatermarkBytes: 2412409651 } }, limitations: ['Only the selected Pod was checked.'] }
  state.fetch.mockResolvedValueOnce({ ...candidates, subjectUID: 'rabbit-uid', candidates: [{ application: 'rabbitmq', target, expectedEvidence: ['disk/memory alarms'], coverage: 'One selected Pod.' }] }).mockResolvedValueOnce(observation)
  await act(async () => root.render(<QueryClientProvider client={client}><ApplicationEvidenceAction kind="Pod" namespace="demo" name="rabbitmq-0" uid="rabbit-uid" /></QueryClientProvider>))
  await vi.waitFor(() => expect(host.textContent).toContain('Collect RabbitMQ evidence'))
  act(() => host.querySelector('button')!.click())
  expect(state.fetch).toHaveBeenCalledTimes(1)
  await act(async () => [...document.querySelectorAll('button')].find(item => item.textContent === 'Collect evidence')!.click())
  await act(async () => [...document.querySelectorAll('button')].find(item => item.textContent === 'Copy observation')!.click())
  expect(JSON.parse(vi.mocked(copyText).mock.calls.at(-1)![0])).toEqual({ context: 'test-cluster', ...observation })
  expect(state.fetch).toHaveBeenCalledTimes(2)
})

it('keeps NATS progress collapsed until requested without changing the four-column count table', () => {
  act(() => root.render(<ApplicationEvidenceObservation result={{ adapter: 'nats', target: { namespace: 'demo', pod: 'nats-0' }, observedAt: '2026-11-03T01:44:19Z', source: 'selected_pod_endpoint', outcome: 'observed', limitations: [], facts: { nats: { jetStreamEnabled: true, coverage: 'node_reported', returnedAccounts: 1, returnedStreams: 1, returnedConsumers: 1, truncated: false, consumers: [{ account: '$G', stream: 'events', name: 'worker', pending: 0, ackPending: 5, redelivered: 0, delivered: { consumerSequence: '5', streamSequence: '5' }, ackFloor: { consumerSequence: '0', streamSequence: '0' }, waitingPullRequests: 1 }] } } }} />))
  const toggle = [...host.querySelectorAll('button')].find(item => item.textContent === 'Consumer progress')!
  expect(toggle.getAttribute('aria-expanded')).toBe('false')
  expect(host.querySelectorAll('th')).toHaveLength(4)
  act(() => toggle.click())
  expect(toggle.getAttribute('aria-expanded')).toBe('true')
  const details = document.getElementById(toggle.getAttribute('aria-controls')!)!
  expect(details.textContent).toContain('Consumer seq 5 · Stream seq 5')
  expect(details.textContent).toContain('Ack floorConsumer seq 0 · Stream seq 0')
  expect(details.textContent).toContain('Waiting pull requests on this node1')
  act(() => toggle.click())
  expect(toggle.getAttribute('aria-expanded')).toBe('false')
})
