// @vitest-environment jsdom
import { act } from 'react'
import { createRoot } from 'react-dom/client'
import { QueryClient, QueryClientProvider } from '@tanstack/react-query'
import { afterEach, expect, it, vi } from 'vitest'
import { debugContainerStoppedKey } from '../../api/podDebug'
import { PodDebugSession } from './PodDebugSession'

;(globalThis as { IS_REACT_ACT_ENVIRONMENT?: boolean }).IS_REACT_ACT_ENVIRONMENT = true
const session = { apiBase: '/api', podUID: 'reviewed', image: 'mirror.example/tools' }
const opts = { namespace: 'demo', podName: 'api', containerName: 'debug-fixture', session }
const key = ['pod-debug-startup', '/api', undefined, 'reviewed', 'debug-fixture']
const client = new QueryClient()
let root: ReturnType<typeof createRoot>
async function mount() {
  const host = document.createElement('div')
  document.body.append(host)
  root = createRoot(host)
  await act(async () => {
    root.render(<QueryClientProvider client={client}><PodDebugSession {...opts}>{() => <b>attached</b>}</PodDebugSession></QueryClientProvider>)
  })
}
afterEach(() => {
  act(() => root.unmount())
  document.body.replaceChildren()
  client.clear()
  vi.unstubAllGlobals()
})
function reply(state: object, uid = 'reviewed') {
  return new Response(JSON.stringify({ resource: {
    metadata: { uid }, status: { phase: 'Running', ephemeralContainerStatuses: [{ name: 'debug-fixture', state }] },
  } }))
}
async function until(phrase: string) {
  await act(async () => { await vi.waitFor(() => expect(client.getQueryState(key)?.fetchStatus).toBe('idle')) })
  await vi.waitFor(() => expect(document.body.textContent).toContain(phrase))
}
it('keeps watching a pull backoff and opens only the accepted container once it runs', async () => {
  const fetch = vi.fn().mockResolvedValueOnce(reply({ waiting: { reason: 'ImagePullBackOff', message: 'registry unavailable' } }))
    .mockResolvedValueOnce(reply({ running: {} }))
  vi.stubGlobal('fetch', fetch)
  await mount()
  await until('ImagePullBackOff')
  expect(document.body.textContent).toContain('registry unavailable')
  expect(document.body.textContent).not.toContain('attached')
  await act(async () => { await client.invalidateQueries({ queryKey: key }) })
  await until('attached')
  expect(fetch.mock.calls.every(([, init]) => !init.method || init.method === 'GET')).toBe(true)
})
it.each([
  [() => reply({ waiting: { reason: 'InvalidImageName' } }), 'Start a new debug session with a valid image reference'],
  [() => reply({ waiting: { reason: 'CreateContainerConfigError', message: 'image runs as root' } }), 'another image or permission profile'],
  [() => reply({ terminated: { exitCode: 17, reason: 'Error' } }), 'exited with code 17'],
  [() => reply({ running: {} }, 'replacement'), 'original Pod was replaced'],
  [() => new Response(JSON.stringify({ error: 'pods is forbidden' }), { status: 403 }), 'Access denied'],
])('keeps a terminal detached when startup cannot succeed (%#)', async (response, message) => {
  vi.stubGlobal('fetch', vi.fn().mockResolvedValueOnce(response()))
  await mount()
  await until(message)
  expect(document.body.textContent).not.toContain('attached')
})

it('keeps a running debug terminal mounted when its connection is replaced, so the terminal can say why it ended', async () => {
  const { observeConnectionStatus, resetConnectionBindingForTest } = await import('../../api/connectionBinding')
  resetConnectionBindingForTest()
  observeConnectionStatus({ connectionId: 'c-1' })
  vi.stubGlobal('fetch', vi.fn().mockResolvedValue(reply({ running: {} })))
  const bound = { ...session, connectionId: 'c-1' }
  const host = document.createElement('div')
  document.body.append(host)
  root = createRoot(host)
  const render = () => root.render(<QueryClientProvider client={client}><PodDebugSession {...opts} session={bound}>{() => <b>attached</b>}</PodDebugSession></QueryClientProvider>)
  await act(async () => render())
  await vi.waitFor(() => expect(document.body.textContent).toContain('attached'))
  await act(async () => observeConnectionStatus({ connectionId: 'c-2' }))
  expect(document.body.textContent).toContain('attached')
  expect(document.body.textContent).not.toContain('The cluster connection changed')
  resetConnectionBindingForTest()
})

it('says the connection changed for a debug session that never reached its terminal', async () => {
  const { observeConnectionStatus, resetConnectionBindingForTest } = await import('../../api/connectionBinding')
  resetConnectionBindingForTest()
  observeConnectionStatus({ connectionId: 'c-2' })
  vi.stubGlobal('fetch', vi.fn().mockResolvedValue(reply({ running: {} })))
  const host = document.createElement('div')
  document.body.append(host)
  root = createRoot(host)
  await act(async () => root.render(<QueryClientProvider client={client}><PodDebugSession {...opts} session={{ ...session, connectionId: 'c-1' }}>{() => <b>attached</b>}</PodDebugSession></QueryClientProvider>))
  expect(document.body.textContent).toContain('The cluster connection changed')
  expect(document.body.textContent).not.toContain('attached')
  resetConnectionBindingForTest()
})

it('replaces a running debug terminal that recorded no connection once one is adopted', async () => {
  const { observeConnectionStatus, resetConnectionBindingForTest } = await import('../../api/connectionBinding')
  resetConnectionBindingForTest()
  vi.stubGlobal('fetch', vi.fn().mockResolvedValue(reply({ running: {} })))
  await mount()
  await vi.waitFor(() => expect(document.body.textContent).toContain('attached'))
  await act(async () => observeConnectionStatus({ connectionId: 'c-1' }))
  expect(document.body.textContent).toContain('The cluster connection changed')
  resetConnectionBindingForTest()
})

it('keeps a running bound debug terminal mounted when the API base changes', async () => {
  const { observeConnectionStatus, resetConnectionBindingForTest } = await import('../../api/connectionBinding')
  const config = await import('../../api/config')
  const original = config.getApiBase()
  resetConnectionBindingForTest()
  observeConnectionStatus({ connectionId: 'c-1' })
  vi.stubGlobal('fetch', vi.fn().mockResolvedValue(reply({ running: {} })))
  const host = document.createElement('div')
  document.body.append(host)
  root = createRoot(host)
  const render = () => root.render(<QueryClientProvider client={client}><PodDebugSession {...opts} session={{ ...session, apiBase: original, connectionId: 'c-1' }}>{() => <b>attached</b>}</PodDebugSession></QueryClientProvider>)
  try {
    await act(async () => render())
    await vi.waitFor(() => expect(document.body.textContent).toContain('attached'))
    config.setApiBase('/clusters/other/api')
    await act(async () => render())
    expect(document.body.textContent).toContain('attached')
  } finally {
    config.setApiBase(original)
    resetConnectionBindingForTest()
  }
})

it('tells an open terminal once Radar stopped its container', async () => {
  vi.stubGlobal('fetch', vi.fn(async () => reply({ running: {} })))
  const host = document.createElement('div')
  document.body.append(host)
  root = createRoot(host)
  await act(async () => root.render(<QueryClientProvider client={client}><PodDebugSession {...opts}>{stopped => <b>{stopped ? 'stopped' : 'attached'}</b>}</PodDebugSession></QueryClientProvider>))
  await until('attached')
  await act(async () => { client.setQueryData(debugContainerStoppedKey('reviewed', 'another'), true) })
  expect(document.body.textContent).toContain('attached')
  await act(async () => { client.setQueryData(debugContainerStoppedKey('reviewed', 'debug-fixture'), true) })
  await vi.waitFor(() => expect(document.body.textContent).toContain('stopped'))
})
