// @vitest-environment jsdom
import { act } from 'react'
import { createRoot } from 'react-dom/client'
import { renderToString } from 'react-dom/server'
import { afterEach, expect, it, vi } from 'vitest'
import { QueryClient, QueryClientProvider } from '@tanstack/react-query'
import type { NodeTerminalTabProps } from '@skyhook-io/k8s-ui'
import { observeConnectionStatus, resetConnectionBindingForTest } from '../../api/connectionBinding'
import { NodeTerminalTab } from './NodeTerminalTab'

const captured = vi.hoisted(() => ({ props: null as NodeTerminalTabProps | null }))
vi.mock('@skyhook-io/k8s-ui', () => ({
  NodeTerminalTab: (props: NodeTerminalTabProps) => { captured.props = props; return null },
}))
vi.mock('../../api/config', async (importOriginal) => ({
  ...await importOriginal<typeof import('../../api/config')>(),
  apiUrl: (path: string) => `/api${path}`,
  getWsUrl: (path: string) => path,
  getAuthHeaders: () => ({ Authorization: 'Bearer test' }),
  getCredentialsMode: () => 'include',
}))
afterEach(() => {
  vi.unstubAllGlobals()
  resetConnectionBindingForTest()
  document.body.replaceChildren()
})

;(globalThis as { IS_REACT_ACT_ENVIRONMENT?: boolean }).IS_REACT_ACT_ENVIRONMENT = true
const gpuNode = { resource: { metadata: { name: 'gpu-a' }, status: { capacity: { 'nvidia.com/gpu': '1' } } } }

async function renderTab() {
  const host = document.createElement('div')
  document.body.append(host)
  const root = createRoot(host)
  await act(async () => root.render(<QueryClientProvider client={new QueryClient()}><NodeTerminalTab nodeName="gpu-a" /></QueryClientProvider>))
  await act(() => new Promise(resolve => setTimeout(resolve, 10)))
  return { host, unmount: () => act(() => root.unmount()) }
}

it('hides the GPU commands while the debug shell cannot be created, and shows them again after a successful retry', async () => {
  const fetch = vi.fn(async (_url: string, init?: RequestInit) => {
    if (init?.method === 'POST') return fetch.mock.calls.filter(([, i]) => i?.method === 'POST').length === 1
      ? new Response(JSON.stringify({ error: 'forbidden' }), { status: 403 })
      : new Response(JSON.stringify({ namespace: 'default', podName: 'debug', uid: 'u', containerName: 'debug' }))
    return new Response(JSON.stringify(gpuNode))
  })
  vi.stubGlobal('fetch', fetch)
  const { host, unmount } = await renderTab()
  expect(host.textContent).toContain('NVIDIA GPU debug commands')
  await act(async () => { await expect(captured.props!.createNodeDebugPod('gpu-a')).rejects.toThrow('forbidden') })
  expect(host.textContent).not.toContain('NVIDIA GPU debug commands')
  await act(async () => { await captured.props!.createNodeDebugPod('gpu-a') })
  expect(host.textContent).toContain('NVIDIA GPU debug commands')
  unmount()
})

it('ignores a debug pod creation that a newer attempt replaced', async () => {
  let failFirst!: (r: Response) => void
  const fetch = vi.fn(async (_url: string, init?: RequestInit) => {
    if (init?.method !== 'POST') return new Response(JSON.stringify(gpuNode))
    if (fetch.mock.calls.filter(([, i]) => i?.method === 'POST').length === 1) return new Promise<Response>(resolve => { failFirst = resolve })
    return new Response(JSON.stringify({ namespace: 'default', podName: 'debug', uid: 'u', containerName: 'debug' }))
  })
  vi.stubGlobal('fetch', fetch)
  const { host, unmount } = await renderTab()
  const abandoned = captured.props!.createNodeDebugPod('gpu-a')
  await act(async () => { await captured.props!.createNodeDebugPod('gpu-a') })
  await act(async () => {
    failFirst(new Response(JSON.stringify({ error: 'forbidden' }), { status: 403 }))
    await expect(abandoned).rejects.toThrow('forbidden')
  })
  expect(host.textContent).toContain('NVIDIA GPU debug commands')
  unmount()
})

it('hides the GPU commands once the cluster the tab opened on is no longer current', async () => {
  vi.stubGlobal('fetch', vi.fn(async () => new Response(JSON.stringify(gpuNode))))
  observeConnectionStatus({ connectionId: 'opened' })
  const { host, unmount } = await renderTab()
  expect(host.textContent).toContain('NVIDIA GPU debug commands')
  await act(async () => observeConnectionStatus({ connectionId: 'switched' }))
  expect(host.textContent).not.toContain('NVIDIA GPU debug commands')
  unmount()
})

it('passes the created UID to exact-pod cleanup query parameters with keepalive', async () => {
  const pod = { namespace: 'default', podName: 'debug-a', uid: 'uid/a+b', containerName: 'debug' }
  const fetch = vi.fn().mockResolvedValueOnce(new Response(JSON.stringify(pod)))
    .mockResolvedValueOnce(new Response('{}'))
  vi.stubGlobal('fetch', fetch)
  renderToString(<QueryClientProvider client={new QueryClient()}><NodeTerminalTab nodeName="node/a" /></QueryClientProvider>)
  const props = captured.props!
  const result = await props.createNodeDebugPod('node/a')
  expect(result).toEqual(pod)
  await props.cleanupNodeDebugPod('node/a', result)
  const [url, options] = fetch.mock.calls[1]
  const parsed = new URL(url, 'http://localhost')
  expect(parsed.pathname).toBe('/api/nodes/node%2Fa/debug')
  expect(Object.fromEntries(parsed.searchParams)).toEqual({ namespace: 'default', podName: 'debug-a', uid: 'uid/a+b' })
  expect(options).toMatchObject({ method: 'DELETE', keepalive: true, credentials: 'include' })
  expect(new Headers(options.headers).get('Authorization')).toBe('Bearer test')
  expect(options).not.toHaveProperty('body')
})
