import { beforeEach, expect, it, vi } from 'vitest'
import { QueryClient, useInfiniteQuery, useQuery } from '@tanstack/react-query'
import { ApiError, fetchJSON } from './client'
import { useKagentSessionSummary, useKagentWorkspace } from './kagent'
const state = vi.hoisted(() => ({ workspace: 'supported', context: 'one', base: '/api' }))
vi.mock('@tanstack/react-query', async (original) => ({ ...(await original<typeof import('@tanstack/react-query')>()), useQuery: vi.fn(() => ({})), useInfiniteQuery: vi.fn(() => ({})) }))
vi.mock('./config', () => ({ getApiBase: () => state.base }))
vi.mock('./client', async (original) => ({
  ...(await original<typeof import('./client')>()),
  fetchJSON: vi.fn(),
  useClusterInfo: () => ({ data: { context: state.context } }),
  useRadarFeature: (feature: string) => ({
    support: feature === 'kagentWorkspace' ? state.workspace : 'unsupported',
    gatedKey: [],
    guard: (fn: () => unknown) => fn(),
  }),
}))
beforeEach(() => {
  vi.clearAllMocks()
  state.workspace = 'supported'
  state.context = 'one'
  state.base = '/api'
})
it.each(['unsupported', 'unknown'])('gates configuration and runtime on the workspace capability while it is %s', (support) => {
  state.workspace = support
  useKagentWorkspace([])
  expect(vi.mocked(useQuery).mock.calls.at(-1)![0].enabled).toBe(false)
  useKagentSessionSummary([])
  expect(vi.mocked(useInfiniteQuery).mock.calls.at(-1)![0].enabled).toBe(false)
})
it('keeps retrying pending discovery and keeps the ordinary error budget', () => {
  useKagentWorkspace([])
  const options = vi.mocked(useQuery).mock.calls.at(-1)![0]
  const retry = options.retry as (count: number, error: unknown) => boolean
  const delay = options.retryDelay as (count: number, error: unknown) => number
  const pending = new ApiError('discovery is running', 503, { error_code: 'kind_sync_pending' })
  expect(retry(10, pending)).toBe(true)
  expect(delay(10, pending)).toBe(2000)
  expect(retry(1, new ApiError('unavailable', 503))).toBe(false)
})
it('separates namespaces, contexts and API hosts and carries cancellation', async () => {
  useKagentWorkspace(['b', 'a'])
  const first = vi.mocked(useQuery).mock.calls.at(-1)![0]
  await (first.queryFn as (context: { signal: AbortSignal }) => Promise<unknown>)({ signal: new AbortController().signal })
  expect(fetchJSON).toHaveBeenCalledWith('/kagent/workspace?namespaces=a%2Cb', expect.any(AbortSignal))
  state.context = 'two'
  useKagentWorkspace(['a', 'b'])
  expect(vi.mocked(useQuery).mock.calls.at(-1)![0].queryKey).not.toEqual(first.queryKey)
  state.base = '/other'
  useKagentWorkspace(['a', 'b'])
  expect(vi.mocked(useQuery).mock.calls.at(-1)![0].queryKey).not.toEqual(first.queryKey)
  expect(first.placeholderData).toBeUndefined()
})
it('pages the fleet summary instead of treating its first 1000 Agents as the fleet', () => {
  useKagentSessionSummary([])
  const options = vi.mocked(useInfiniteQuery).mock.calls.at(-1)![0]
  const next = options.getNextPageParam as (lastPage: { offset: number; rows: unknown[]; total: number }) => number | undefined
  expect(next({ offset: 0, rows: Array(1000), total: 1001 })).toBe(1000)
  expect(next({ offset: 1000, rows: [1], total: 1001 })).toBeUndefined()
  expect(next({ offset: 0, rows: [], total: 1001 })).toBeUndefined()
})

it('invalidates session summaries with the saved Substrate connection, only for that API host', async () => {
  const client = new QueryClient()
  useKagentSessionSummary([])
  const first = vi.mocked(useInfiniteQuery).mock.calls.at(-1)![0].queryKey
  state.base = '/other'
  useKagentSessionSummary([])
  const other = vi.mocked(useInfiniteQuery).mock.calls.at(-1)![0].queryKey
  client.setQueryData(first, { rows: [] })
  client.setQueryData(other, { rows: [] })
  await client.invalidateQueries({ queryKey: ['substrate', '/api'] })
  expect(client.getQueryState(first)?.isInvalidated).toBe(true)
  expect(client.getQueryState(other)?.isInvalidated).toBe(false)
  client.clear()
})
it('enables both workspace endpoints when Radar advertises kagentWorkspace', () => {
  useKagentWorkspace([])
  useKagentSessionSummary([])
  expect(vi.mocked(useQuery).mock.calls.at(-1)![0].enabled).toBe(true)
  expect(vi.mocked(useInfiniteQuery).mock.calls.at(-1)![0].enabled).toBe(true)
})
