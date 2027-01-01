// @vitest-environment jsdom
import { act } from 'react'
import { createRoot } from 'react-dom/client'
import { QueryClient, QueryClientProvider } from '@tanstack/react-query'
import { afterEach, beforeEach, expect, it, vi } from 'vitest'
import { useNodeFaults } from './client'
import { setApiBase } from './config'

function Probe({ node }: { node?: string }) {
  const faults = useNodeFaults(node)
  return <span>{faults.map(f => f.reason).join(',') || 'none'}</span>
}

const cleanups: (() => void)[] = []

beforeEach(() => {
  vi.stubGlobal('IS_REACT_ACT_ENVIRONMENT', true)
  setApiBase('/api')
})

afterEach(() => {
  cleanups.splice(0).forEach(fn => fn())
  vi.unstubAllGlobals()
})

const json = (body: unknown, status = 200) => new Response(JSON.stringify(body), { status, headers: { 'Content-Type': 'application/json' } })

async function renderWith(issues: (path: string) => Response, opts: { node?: string; resourceIssues?: boolean } = {}) {
  const node = 'node' in opts ? opts.node : 'gpu-node-1'
  const resourceIssues = opts.resourceIssues ?? true
  const requests: string[] = []
  vi.stubGlobal('fetch', vi.fn(async (input: string) => {
    const path = new URL(input, 'http://localhost').pathname
    requests.push(path)
    if (path.endsWith('/capabilities')) return json({ version: 'v1.20.0', features: { resourceIssues } })
    if (path.includes('/issues/resource/') && !resourceIssues) return new Response('404 page not found\n', { status: 404, headers: { 'Content-Type': 'text/plain' } })
    return issues(path)
  }))
  const client = new QueryClient({ defaultOptions: { queries: { retry: false, retryDelay: 0 } } })
  const host = document.createElement('div')
  document.body.append(host)
  const root = createRoot(host)
  cleanups.push(() => { act(() => root.unmount()); client.clear(); host.remove() })
  await act(async () => { root.render(<QueryClientProvider client={client}><Probe node={node} /></QueryClientProvider>) })
  return { host, client, issueRequests: () => requests.filter(p => p.includes('/issues/resource/')) }
}

it('keeps only the node fault Issues of the Pod\'s node', async () => {
  const h = await renderWith(() => json([
    { id: '1', category: 'node_fault', reason: 'GpuMemWatch', severity: 'critical' },
    { id: '2', category: 'node_not_ready', reason: 'NotReady', severity: 'critical' },
  ]))
  await vi.waitFor(() => expect(h.host.textContent).toBe('GpuMemWatch'))
  expect(h.issueRequests()).toEqual(['/api/issues/resource/nodes/_/gpu-node-1'])
})

it('is empty when the node has no fault', async () => {
  const h = await renderWith(() => json([]))
  await vi.waitFor(() => expect(h.issueRequests()).toHaveLength(1))
  expect(h.host.textContent).toBe('none')
})

it('is empty, not an error, when the caller cannot read the Node', async () => {
  const h = await renderWith(() => json({ error: 'forbidden' }, 403))
  await vi.waitFor(() => expect(h.issueRequests()).toHaveLength(1))
  await act(async () => { await Promise.resolve() })
  expect(h.host.textContent).toBe('none')
})

it('drops faults it had shown once the read is refused, even if a later read fails another way', async () => {
  let status = 200
  const h = await renderWith(() => status === 200 ? json([{ id: '1', category: 'node_fault', reason: 'GpuMemWatch', severity: 'critical' }]) : json({ error: 'failed' }, status))
  await vi.waitFor(() => expect(h.host.textContent).toBe('GpuMemWatch'))
  for (const next of [403, 503]) {
    status = next
    await act(async () => { await h.client.refetchQueries({ queryKey: ['issues', 'resource'] }) })
    await vi.waitFor(() => expect(h.client.getQueryCache().findAll({ queryKey: ['issues', 'resource'] })[0]?.state.error).toMatchObject({ status: next }), { timeout: 5000 })
    await act(async () => { await new Promise(r => setTimeout(r, 20)) })
    expect(h.host.textContent).toBe('none')
  }
}, 15000)

it('is empty against a Radar without the per-resource issues read', async () => {
  const h = await renderWith(() => json([]), { resourceIssues: false })
  await act(async () => { await new Promise(r => setTimeout(r, 20)) })
  expect(h.host.textContent).toBe('none')
})

it('reads nothing for an unscheduled Pod', async () => {
  const h = await renderWith(() => json([]), { node: undefined })
  await act(async () => { await new Promise(r => setTimeout(r, 20)) })
  expect(h.issueRequests()).toHaveLength(0)
  expect(h.host.textContent).toBe('none')
})
