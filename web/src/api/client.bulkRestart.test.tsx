// @vitest-environment jsdom
import { act } from 'react'
import { createRoot } from 'react-dom/client'
import { QueryClient, QueryClientProvider } from '@tanstack/react-query'
import { afterEach, beforeEach, expect, it, vi } from 'vitest'
import { useBulkRerunJobs, useBulkRestartPods } from './client'

let logged: string[]
beforeEach(() => {
  vi.stubGlobal('IS_REACT_ACT_ENVIRONMENT', true)
  logged = []
  for (const level of ['log', 'warn', 'error'] as const) {
    vi.spyOn(console, level).mockImplementation((...args) => { logged.push(args.map(String).join(' ')) })
  }
})
afterEach(() => {
  vi.unstubAllGlobals()
  vi.restoreAllMocks()
})

const json = (body: unknown, status = 200) => new Response(JSON.stringify(body), { status })

async function run(kind: 'pods' | 'jobs', answers: Record<string, () => Response>, jobRerun = true) {
  const writes: Array<{ url: string; method?: string; body?: unknown }> = []
  vi.stubGlobal('fetch', vi.fn(async (input: RequestInfo | URL, init?: RequestInit) => {
    const url = String(input)
    if (!init?.method || init.method === 'GET') return json({ features: { jobRerun } })
    writes.push({ url: url.replace(/^.*\/api/, ''), method: init.method, body: init.body ? JSON.parse(String(init.body)) : undefined })
    const name = Object.keys(answers).find(key => url.includes(`/${key}`))!
    return answers[name]()
  }))
  const client = new QueryClient({ defaultOptions: { mutations: { retry: false }, queries: { retry: false } } })
  client.setQueryData(['capabilities'], { features: { jobRerun } })
  let mutate: () => Promise<{ failedItems: Array<{ name: string }> }>
  function Probe() {
    const pods = useBulkRestartPods()
    const jobs = useBulkRerunJobs()
    const items = Object.keys(answers).map(name => ({ namespace: 'shop', name, uid: `${name}-uid` }))
    mutate = () => (kind === 'pods' ? pods : jobs).mutateAsync({ items })
    return null
  }
  const root = createRoot(document.createElement('div'))
  await act(async () => { root.render(<QueryClientProvider client={client}><Probe /></QueryClientProvider>) })
  let failure: unknown
  let refused: string[] = []
  await act(async () => { try { refused = (await mutate()).failedItems.map(item => item.name) } catch (error) { failure = error } })
  act(() => root.unmount())
  client.clear()
  return { writes, failure, refused, text: logged.join('\n') }
}

it('restarts Pods by deleting exactly the ones chosen', async () => {
  const { writes, failure, text } = await run('pods', { 'web-1': () => json({}), 'web-2': () => json({}) })
  expect(failure).toBeUndefined()
  expect(writes.map(w => `${w.method} ${w.url}`)).toEqual([
    'DELETE /resources/pods/shop/web-1?uid=web-1-uid',
    'DELETE /resources/pods/shop/web-2?uid=web-2-uid',
  ])
  expect(text).toContain('Restarting 2 Pods')
})

it('re-runs exactly the Jobs chosen', async () => {
  const { writes, text } = await run('jobs', { migrate: () => json({ jobName: 'migrate-rerun-x' }) })
  expect(writes).toEqual([{ method: 'POST', url: '/jobs/shop/migrate/rerun', body: { uid: 'migrate-uid' } }])
  expect(text).toContain('Re-running 1 Job')
})

it.each(['pods', 'jobs'] as const)('%s: a partial failure counts only what was accepted and names the rest', async kind => {
  const { failure, refused, text } = await run(kind, {
    good: () => json({}),
    denied: () => json({ error: 'forbidden for you' }, 403),
    lost: () => json({ error: 'timed out' }, 504),
  })
  expect(failure).toBeUndefined()
  expect(refused).toEqual(['denied'])
  expect(text).toMatch(/Re(started|-ran) 1 of 3 (Pods|Jobs), 1 not confirmed/)
  expect(text).toContain('Not confirmed, check the list before trying again:\nshop/lost (timed out)\nRefused:\nshop/denied: forbidden for you')
})

it.each(['pods', 'jobs'] as const)('%s: counts a request Radar never sent to the cluster as refused', async kind => {
  const { failure } = await run(kind, { idle: () => json({ error: 'Nothing was changed', error_code: 'cluster_unavailable' }, 503) })
  expect(String(failure)).toContain('shop/idle: Nothing was changed')
})

it.each(['pods', 'jobs'] as const)('%s: fails when every one is refused', async kind => {
  const { failure } = await run(kind, { denied: () => json({ error: 'forbidden for you' }, 403) })
  expect(String(failure)).toContain('shop/denied: forbidden for you')
})

it('sends nothing to a Radar without the re-run endpoint', async () => {
  const { writes, failure } = await run('jobs', { migrate: () => json({}) }, false)
  expect(writes).toEqual([])
  expect(failure).toBeInstanceOf(Error)
})
