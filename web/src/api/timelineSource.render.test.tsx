// @vitest-environment jsdom
import { act, useEffect } from 'react'
import { createRoot, type Root } from 'react-dom/client'
import { QueryClient, QueryClientProvider } from '@tanstack/react-query'
import { afterEach, beforeEach, expect, it, vi } from 'vitest'

vi.mock('./client', async (importOriginal) => {
  const actual = await importOriginal<typeof import('./client')>()
  return { ...actual, apiFetch: vi.fn() }
})

import { apiFetch } from './client'
import { useRecentChangesRing } from './timelineSource'

Object.assign(globalThis, { IS_REACT_ACT_ENVIRONMENT: true })

const mockApiFetch = vi.mocked(apiFetch)

function ndjsonResponse(lines: object[]): Response {
  const bytes = new TextEncoder().encode(lines.map((l) => JSON.stringify(l)).join('\n') + '\n')
  let sent = false
  return {
    ok: true,
    body: {
      getReader() {
        return {
          read() {
            if (!sent) {
              sent = true
              return Promise.resolve({ done: false, value: bytes })
            }
            return Promise.resolve({ done: true, value: undefined })
          },
        }
      },
    },
  } as unknown as Response
}

let root: Root
let container: HTMLDivElement
let client: QueryClient

beforeEach(() => {
  mockApiFetch.mockReset()
  container = document.createElement('div')
  document.body.appendChild(container)
  root = createRoot(container)
  client = new QueryClient({ defaultOptions: { queries: { retry: false } } })
})

afterEach(() => {
  act(() => root.unmount())
  client.clear()
  container.remove()
})

it('does not re-render callers that ignore isFetching across empty delta polls', async () => {
  mockApiFetch
    .mockResolvedValueOnce(
      ndjsonResponse([
        {
          id: 'e1',
          timestamp: new Date().toISOString(),
          kind: 'Deployment',
          namespace: 'default',
          name: 'api',
          eventType: 'update',
          source: 'informer',
        },
        { type: 'end', cursor: '100', truncated: false },
      ]),
    )
    .mockResolvedValueOnce(ndjsonResponse([{ type: 'end', cursor: '100', truncated: false }]))

  const quietRenders = vi.fn()
  function QuietConsumer() {
    const { data, truncated, isError } = useRecentChangesRing({
      namespaces: [],
      timeRange: '24h',
      includeK8sEvents: false,
      includeManaged: false,
    })
    useEffect(() => {
      quietRenders({ count: data?.length ?? null, truncated: !!truncated, isError })
    })
    return null
  }

  await act(async () => {
    root.render(
      <QueryClientProvider client={client}>
        <QuietConsumer />
      </QueryClientProvider>,
    )
  })
  await vi.waitFor(async () => {
    await act(async () => { await new Promise((r) => setTimeout(r, 10)) })
    expect(quietRenders).toHaveBeenLastCalledWith({ count: 1, truncated: false, isError: false })
  })
  const rendersAfterLoad = quietRenders.mock.calls.length

  await act(async () => {
    await client.refetchQueries({ queryKey: ['timeline-ring'] })
    await new Promise((r) => setTimeout(r, 20))
  })

  expect(mockApiFetch).toHaveBeenCalledTimes(2)
  expect(quietRenders).toHaveBeenCalledTimes(rendersAfterLoad)
})

it('still notifies callers that read isFetching during refetches', async () => {
  let resolveSecond!: (res: Response) => void
  mockApiFetch
    .mockResolvedValueOnce(ndjsonResponse([{ type: 'end', cursor: '100', truncated: false }]))
    .mockImplementationOnce(() => new Promise<Response>((resolve) => { resolveSecond = resolve }))

  const fetchingStates: boolean[] = []
  function FetchingConsumer() {
    const { isFetching } = useRecentChangesRing({
      namespaces: [],
      timeRange: '24h',
      includeK8sEvents: false,
      includeManaged: false,
    })
    useEffect(() => {
      fetchingStates.push(isFetching)
    })
    return null
  }

  await act(async () => {
    root.render(
      <QueryClientProvider client={client}>
        <FetchingConsumer />
      </QueryClientProvider>,
    )
  })
  await vi.waitFor(async () => {
    await act(async () => { await new Promise((r) => setTimeout(r, 10)) })
    expect(mockApiFetch).toHaveBeenCalledTimes(1)
    expect(fetchingStates.at(-1)).toBe(false)
  })

  fetchingStates.length = 0
  let refetchPromise!: Promise<void>
  await act(async () => {
    refetchPromise = client.refetchQueries({ queryKey: ['timeline-ring'] })
    await new Promise((r) => setTimeout(r, 10))
  })
  expect(fetchingStates).toContain(true)

  await act(async () => {
    resolveSecond(ndjsonResponse([{ type: 'end', cursor: '100', truncated: false }]))
    await refetchPromise
    await new Promise((r) => setTimeout(r, 10))
  })
  expect(fetchingStates.at(-1)).toBe(false)
})
